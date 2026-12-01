package simulation_test

import (
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Issue #546 -- a host out of swap kept admitting guests the OOM killer took
// ---------------------------------------------------------------------------
//
// On 2026-11-30 ubuntu-vitalii's swap stood at 8191 of 8191 MiB while
// `/proc/pressure/memory` read 39.76%. A host whose swap is full has nowhere to
// page out to, so the swap-out rate ADR 0089's guard decides on read zero
// exactly when the last cushion was gone, the gate stayed open, and the global
// OOM killer took processes in seven admitted CI containers.
//
// TestIssue546ExhaustedSwapLeavesTheJobToASibling: the node carries issue
// #480's cold residue the whole run, swap full and no task waiting on memory,
// and keeps its offer: the first job starts here. Then its tasks stall with the
// swap still full. Property (x) proves nothing is spawned while they do, the
// gate refuses with `swap reserve`, and the job queued meanwhile goes to the
// idle sibling. Once the stall recovers, swap still full because Linux never
// drains it, the gate reopens, and the job queued after the reopen bound is
// assigned here and runs.
func TestIssue546ExhaustedSwapLeavesTheJobToASibling(t *testing.T) {
	t.Parallel()
	cfg := containerNodeWorld()
	cfg.Name = "linux-gated-and-flapping"
	cfg.BrokerHonorsAdvertisedCapacity = true
	cfg.AdmissionReopen = 2 * time.Minute
	trace := simTrace{Seed: 546, Ticks: 90, Config: cfg.Name, Events: []simEvent{
		{Tick: 1, Kind: eventSwapColdResidue, Count: 89},
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		{Tick: 10, Kind: eventSwapExhausted, Count: 10},
		{Tick: 12, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		{Tick: 40, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "pull_request"},
	}}
	world := newWorld(t, cfg, trace)
	defer world.close()
	if findings := world.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	refused := 0
	for _, observation := range world.observations {
		pressure := observation.Host.Pressure
		if pressure.AdmissionAllowed || pressure.AdmissionReason != "swap reserve" {
			continue
		}
		if observation.Tick < 10 || observation.Tick >= 20 {
			t.Fatalf("tick %d: swap reserve refused outside the stall, on cold residue", observation.Tick)
		}
		refused++
	}
	if refused == 0 {
		t.Fatal("the swap reserve never refused the exhausted host")
	}
	if world.toSibling != 1 {
		t.Fatalf("%d jobs went to the idle sibling, want the one queued while swap was exhausted", world.toSibling)
	}
	if len(world.jobs) != 2 {
		t.Fatalf("%d jobs were assigned here, want the one before the stall and the one after the reopen",
			len(world.jobs))
	}
	if job := world.jobs[0]; job.startedAt.IsZero() || job.startedAt.Sub(simEpoch) >= 10*simTick {
		t.Fatalf("cold residue must keep the offer: the first job did not start before the stall: %+v", job)
	}
	if job := world.jobs[1]; job.startedAt.IsZero() || job.queuedAt.Sub(simEpoch) < 20*simTick {
		t.Fatalf("the job queued after the stall recovered must run here: %+v", job)
	}
}
