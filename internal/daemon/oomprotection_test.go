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
	if required, sized := got.Target(); !sized || required != -239 {
		t.Fatalf("target %d sized=%v, want -239 from linux-4x16", required, sized)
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

// A node whose configuration lets the kernel end a job first asks for no protection, and
// still refuses the value that would exempt a job from its own memory limit (ADR 0114).
func TestOOMProtectionAsksNothingOfANodeThatYieldsMemory(t *testing.T) {
	cfg := podmanNode()
	cfg.Executor.YieldMemory = true
	got := oomProtection("linux", cfg, "authority", host("200\n", ""))
	if required, sized := got.Target(); !sized || got.GuestOOMScoreAdj != 200 || required < got.GuestOOMScoreAdj {
		t.Fatalf("target %d sized=%v for a guest at %d", required, sized, got.GuestOOMScoreAdj)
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
	if required, sized := oomProtection("linux", podmanNode(), "authority", host("-239", "")).Target(); sized {
		t.Fatalf("an unread meminfo produced a target: %d", required)
	}
}

// The target follows the host as it is when status is read, not as it was
// when the daemon started: swap added later moves it (#550 round 2).
func TestOOMProtectionTargetFollowsTheCurrentMeminfo(t *testing.T) {
	meminfo := ubuntuVitaliiMeminfo
	read := func(path string) ([]byte, error) {
		if path == "/proc/meminfo" {
			if meminfo == "" {
				return nil, errors.New("denied")
			}
			return []byte(meminfo), nil
		}
		return []byte("-239\n"), nil
	}
	metric := oomProtection("linux", podmanNode(), "authority", read)
	if required, _ := metric.Target(); required != -239 {
		t.Fatalf("target %d, want -239", required)
	}
	// 8 GiB more swap: 77250 MiB in all needs less.
	meminfo = "MemTotal:       62327344 kB\nSwapTotal:      16777212 kB\n"
	if required, sized := metric.Target(); !sized || required != -214 {
		t.Fatalf("after adding swap the target is %d sized=%v, want -214", required, sized)
	}
	meminfo = ""
	if required, sized := metric.Target(); sized {
		t.Fatalf("an unread meminfo kept a target: %d", required)
	}
}

func uidString() string { return strconv.Itoa(os.Getuid()) }
