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
	kiHeader      = "Filesystem 1024-blocks Used Available Capacity Mounted on\n"
	inodeHeader   = "Filesystem Inodes IUsed IFree IUse% Mounted on\n"
	rootRoomy     = "/dev/sda1 104857600 20971520 83886080 20% /\n"
	rootFull      = "/dev/sda1 104857600 99614720 5242880 95% /\n"
	storeRoomy    = "/dev/sdb1 524288000 104857600 419430400 20% /srv\n"
	storeFull     = "/dev/sdb1 524288000 520093696 4194304 99% /srv\n"
	rootInodes    = "/dev/sda1 1000 100 900 10% /\n"
	rootNoLimit   = "/dev/sda1 0 0 0 - /\n"
	storeInodes   = "/dev/sdb1 1000 990 10 99% /srv\n"
	storeNoLimit  = "/dev/sdb1 0 0 0 - /srv\n"
)

// twoDisks answers like df: the header, and one row for each path it was given.
type twoDisks struct {
	blocks, inodes map[string]string
	err            error
}

func (d *twoDisks) Run(_ context.Context, args ...string) ([]byte, error) {
	output, rows := kiHeader, d.blocks
	if args[1] == "-i" {
		output, rows = inodeHeader, d.inodes
	}
	for _, path := range args[2:] {
		output += rows[path]
	}
	return []byte(output), d.err
}

func disks(root, store, rootInodes, storeInodes string) *twoDisks {
	return &twoDisks{blocks: map[string]string{"/": root, containerDisk: store},
		inodes: map[string]string{"/": rootInodes, containerDisk: storeInodes}}
}

func containerProbe(disk *twoDisks, storage func(context.Context) (string, error)) *Probe {
	probe := newProbe(fixture(), disk, fixedClock(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)))
	probe.Storage = storage
	return probe
}

func at(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return path, nil }
}

func TestTheTighterOfTwoDisksDecides(t *testing.T) {
	for name, test := range map[string]struct {
		disk         *twoDisks
		reason       string
		freeGB       int64
		freeInodes   int64
		bytes, files string
	}{
		"the container disk is full": {disks(rootRoomy, storeFull, rootInodes, storeNoLimit), "disk reserve", 4, 900, "/srv", "/"},
		"the system disk is full":    {disks(rootFull, storeRoomy, rootInodes, storeNoLimit), "disk reserve", 5, 900, "/", "/"},
		"the container disk is out of inodes": {disks(rootRoomy, storeRoomy, rootInodes, storeInodes),
			"inode reserve", 80, 10, "/", "/srv"},
		"only the container disk has an inode limit": {disks(rootRoomy, storeRoomy, rootNoLimit, storeInodes),
			"inode reserve", 80, 10, "/", "/srv"},
		"both have room":    {disks(rootRoomy, storeRoomy, rootInodes, storeNoLimit), "capacity available", 80, 900, "/", "/"},
		"both are one disk": {disks(rootRoomy, rootRoomy, rootInodes, rootInodes), "capacity available", 80, 900, "/", "/"},
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := containerProbe(test.disk, at(containerDisk)).Snapshot(context.Background())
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
	disk := disks(rootRoomy, storeRoomy, rootInodes, storeNoLimit)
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
