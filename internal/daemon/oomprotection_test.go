package daemon

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
)

const ubuntuVitaliiMeminfo = "MemTotal:       62327344 kB\nSwapTotal:       8388604 kB\n"

// podmanNode is ubuntu-vitalii's profile set: the largest is linux-4x16.
func podmanNode() config.Config {
	cfg := config.Default()
	cfg.Executor.Backend = config.ExecutorPodman
	cfg.Linux.Profiles = []config.Profile{
		{ID: "linux-2x4", CPU: 2, MemoryMiB: 4096},
		{ID: "linux-4x16", CPU: 4, MemoryMiB: 16384},
		{ID: "linux-4x8", CPU: 4, MemoryMiB: 8192},
	}
	return cfg
}

func host(adj, meminfo string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		switch path {
		case "/proc/self/oom_score_adj":
			return []byte(adj), nil
		case "/proc/meminfo":
			if meminfo == "" {
				return nil, errors.New("denied")
			}
			return []byte(meminfo), nil
		}
		return nil, errors.New("unexpected path " + path)
	}
}

func TestOOMProtectionAppliesOnlyToALinuxContainerNode(t *testing.T) {
	if got := oomProtection("darwin", podmanNode(), "authority", host("200\n", ubuntuVitaliiMeminfo)); got.RunsContainerGuests {
		t.Fatalf("macOS reported container guests: %#v", got)
	}
	if got := oomProtection("linux", config.Default(), "observe", host("200\n", ubuntuVitaliiMeminfo)); got.RunsContainerGuests {
		t.Fatalf("an observe-only Linux node reported container guests: %#v", got)
	}
}

// The target comes from the largest profile and the host's RAM plus swap, never
// from the free envelope a busy node publishes (ADR 0104), and the command the
// doctor prints is the exact one to run for this daemon's unit.
func TestOOMProtectionSizesTheTargetFromTheLargestProfile(t *testing.T) {
	got := oomProtection("linux", podmanNode(), "authority", host("-100\n", ubuntuVitaliiMeminfo))
	if !got.RunsContainerGuests || !got.Measured || got.GuestOOMScoreAdj != -100 {
		t.Fatalf("a podman node read %#v", got)
	}
	if !got.Sized || got.RequiredOOMScoreAdj != -239 {
		t.Fatalf("target %d sized=%v, want -239 from linux-4x16", got.RequiredOOMScoreAdj, got.Sized)
	}
	if !strings.HasSuffix(got.Command, "oom-protection.sh --unit tart-runner-fleet-authority.service "+
		uidString()+" 16384") {
		t.Fatalf("command %q", got.Command)
	}
	observe := oomProtection("linux", podmanNode(), "observe", host("-100\n", ubuntuVitaliiMeminfo))
	if !strings.Contains(observe.Command, "--unit tart-runner-fleet.service ") {
		t.Fatalf("observe command %q", observe.Command)
	}
}

// An adjustment or a target the daemon cannot read is unknown, never 0.
func TestOOMProtectionNeverInventsAValue(t *testing.T) {
	for name, read := range map[string]func(string) ([]byte, error){
		"unreadable":   func(string) ([]byte, error) { return nil, errors.New("denied") },
		"garbled":      host("x", ubuntuVitaliiMeminfo),
		"out of range": host("-1001", ubuntuVitaliiMeminfo),
	} {
		if got := oomProtection("linux", podmanNode(), "authority", read); got.Measured || !got.RunsContainerGuests {
			t.Fatalf("%s adjustment read as %#v", name, got)
		}
	}
	if got := oomProtection("linux", podmanNode(), "authority", host("-239", "")); got.Sized {
		t.Fatalf("an unread meminfo produced a target: %#v", got)
	}
}

func uidString() string { return strconv.Itoa(os.Getuid()) }
