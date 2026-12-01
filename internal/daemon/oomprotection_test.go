package daemon

import (
	"errors"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
)

func podmanNode() config.Config {
	cfg := config.Default()
	cfg.Executor.Backend = config.ExecutorPodman
	return cfg
}

func readsAdj(value string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if path != "/proc/self/oom_score_adj" {
			return nil, errors.New("unexpected path " + path)
		}
		return []byte(value), nil
	}
}

// TestOOMProtectionAppliesOnlyToALinuxContainerNode: a Mac's Tart guests and a
// Linux node with no backend run nothing the Linux host OOM killer could take
// mid-job, so the row is not applicable there (ADR 0104).
func TestOOMProtectionAppliesOnlyToALinuxContainerNode(t *testing.T) {
	if got := oomProtection("darwin", podmanNode(), readsAdj("200\n")); got.RunsContainerGuests {
		t.Fatalf("macOS reported container guests: %#v", got)
	}
	if got := oomProtection("linux", config.Default(), readsAdj("200\n")); got.RunsContainerGuests {
		t.Fatalf("an observe-only Linux node reported container guests: %#v", got)
	}
	got := oomProtection("linux", podmanNode(), readsAdj("-416\n"))
	if !got.RunsContainerGuests || !got.Measured || got.GuestOOMScoreAdj != -416 {
		t.Fatalf("a podman node read %#v", got)
	}
}

// An adjustment the daemon cannot read or parse is unmeasured, never 0.
func TestOOMProtectionNeverInventsAnAdjustment(t *testing.T) {
	failing := func(string) ([]byte, error) { return nil, errors.New("denied") }
	for name, read := range map[string]func(string) ([]byte, error){
		"unreadable": failing, "garbled": readsAdj("x"), "out of range": readsAdj("-1001"),
	} {
		if got := oomProtection("linux", podmanNode(), read); got.Measured || !got.RunsContainerGuests {
			t.Fatalf("%s adjustment read as %#v", name, got)
		}
	}
}
