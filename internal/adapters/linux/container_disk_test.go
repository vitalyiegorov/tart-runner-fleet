package linux

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
)

// Issue #616: podman keeps images and containers in its own directory, which can
// be on another disk than `/`.
const (
	containerDisk = "/srv/containers"
	rootRoomy     = "83886080 1000 900 /\n"
	rootFull      = "5242880 1000 900 /\n"
	rootNoLimit   = "83886080 0 0 /\n"
	storeRoomy    = "419430400 0 0 /srv/ci disk\n"
	storeFull     = "5242879 0 0 /srv/ci disk\n"
	storeNoInodes = "419430400 100 1 /srv/ci disk\n"
	storeMount    = "/srv/ci disk"
)

// disks answers like df: the header, and one row for each path it was given.
type disks struct {
	rows map[string]string
	err  error
}

func (d *disks) Run(_ context.Context, args ...string) ([]byte, error) {
	output := dfHeader
	for _, path := range args[2:] {
		output += d.rows[path]
	}
	return []byte(output), d.err
}

func twoDisks(root, store string) *disks {
	return &disks{rows: map[string]string{"/": root, containerDisk: store}}
}

func containerProbe(disk *disks, storage func(context.Context) (string, error)) *Probe {
	probe := newProbe(fixture(), disk, fixedClock(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)))
	probe.Storage = storage
	return probe
}

func at(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return path, nil }
}

func TestTheTighterOfTwoDisksDecides(t *testing.T) {
	for name, test := range map[string]struct {
		root, store  string
		reason       string
		freeGB       int64
		freeInodes   int64
		bytes, files string
	}{
		"the container disk is full":              {rootRoomy, storeFull, "disk reserve", 4, 900, storeMount, "/"},
		"the system disk is full":                 {rootFull, storeRoomy, "disk reserve", 5, 900, "/", "/"},
		"both are full to the same gibibyte":      {"5242881 1000 900 /\n", "5242880 0 0 /srv/ci disk\n", "disk reserve", 5, 900, storeMount, "/"},
		"the container disk is out of inodes":     {rootRoomy, storeNoInodes, "inode reserve", 80, 1, "/", storeMount},
		"only the container disk has inode limit": {rootNoLimit, storeNoInodes, "inode reserve", 80, 1, "/", storeMount},
		"both have room":                          {rootRoomy, storeRoomy, "capacity available", 80, 900, "/", "/"},
		"both are one disk":                       {rootRoomy, rootRoomy, "capacity available", 80, 900, "/", "/"},
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := containerProbe(twoDisks(test.root, test.store), at(containerDisk)).Snapshot(context.Background())
			guards := executor.Guardrails{MinFreeDiskGB: 20, MinFreeInodePercent: 5}
			if got := guards.Evaluate(snapshot, executor.AdmissionRequest{}); got.Reason != test.reason {
				t.Errorf("admission = %#v, want %q", got, test.reason)
			}
			if snapshot.FreeDiskGB != test.freeGB || snapshot.FreeInodes != test.freeInodes {
				t.Errorf("free = %d GB, %d inodes", snapshot.FreeDiskGB, snapshot.FreeInodes)
			}
			if snapshot.DiskMount != test.bytes || snapshot.InodeMount != test.files {
				t.Errorf("measured %q for bytes and %q for inodes", snapshot.DiskMount, snapshot.InodeMount)
			}
		})
	}
}

// An unread disk is never one with room.
func TestAStorageThatCannotBeReadIsUnavailable(t *testing.T) {
	broken := errors.New("podman info: exit status 125")
	calls := 0
	disk := twoDisks(rootRoomy, storeRoomy)
	probe := containerProbe(disk, func(context.Context) (string, error) {
		calls++
		if calls == 1 {
			return "", broken
		}
		return containerDisk, nil
	})
	if snapshot := probe.Snapshot(context.Background()); snapshot.Freshness != executor.Unavailable || !errors.Is(snapshot.Cause, broken) {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	for range 2 {
		if snapshot := probe.Snapshot(context.Background()); snapshot.Freshness != executor.Fresh {
			t.Fatalf("snapshot = %#v", snapshot)
		}
	}
	if calls != 2 {
		t.Errorf("podman was asked %d times, want once more after the failure and then never again", calls)
	}
	disk.err = errors.New("df: /srv/containers: No such file or directory")
	if snapshot := probe.Snapshot(context.Background()); snapshot.Freshness != executor.Stale {
		t.Fatalf("a storage directory that is gone = %#v", snapshot)
	}
}
