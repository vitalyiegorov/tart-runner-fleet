package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

// TestAdvertisedCapacityOnlyLowersAndNeverBelowWhatIsHeld is issue #388's
// composition rule: min(configured, held + fit), with the configured value as
// the answer whenever the headroom is unknown, floored at a standing offer of
// one (issue #422).
func TestAdvertisedCapacityOnlyLowersAndNeverBelowWhatIsHeld(t *testing.T) {
	cases := []struct {
		name       string
		configured int
		headroom   ScaleSetHeadroom
		known      bool
		want       int
	}{
		{"unknown fails open", 2, ScaleSetHeadroom{}, false, 2},
		{"a full node keeps a standing offer of one", 2, ScaleSetHeadroom{}, true, 1},
		{"a set configured at zero stays at zero", 0, ScaleSetHeadroom{Fit: 3}, true, 0},
		{"already assigned work is kept", 2, ScaleSetHeadroom{Held: 1}, true, 1},
		{"held plus fit", 4, ScaleSetHeadroom{Held: 1, Fit: 2}, true, 3},
		{"never above the configured ceiling", 2, ScaleSetHeadroom{Held: 1, Fit: 5}, true, 2},
		{"negative terms are not capacity", 2, ScaleSetHeadroom{Held: -1, Fit: -4}, true, 1},
		// Issue #422 again: a set whose every held job already has a guest on
		// the node, on a node with no residual, advertised exactly what it held
		// -- zero free slots -- so a job queued while every matching set looked
		// like that was still assigned to no set. One free slot stays open.
		{"a busy set with nothing waiting keeps one free slot", 4, ScaleSetHeadroom{Held: 1, Placed: 1}, true, 2},
		{"work waiting for a guest spends the standing offer", 4, ScaleSetHeadroom{Held: 2, Placed: 1}, true, 2},
		{"the free slot stays under the configured ceiling", 2, ScaleSetHeadroom{Held: 2, Placed: 2}, true, 2},
		// Issue #428: a node whose own guardrails refuse admission for host
		// pressure cannot start the job the free slot attracts, and a sibling
		// serving the same labels may be idle. It offers only what it holds.
		{"a gated node's idle set offers nothing extra", 2, ScaleSetHeadroom{Gated: true}, true, 0},
		{"a gated node's busy set offers what it holds", 4, ScaleSetHeadroom{Held: 1, Placed: 1, Gated: true}, true, 1},
		{"a gated node still keeps work already assigned", 4, ScaleSetHeadroom{Held: 2, Placed: 1, Gated: true}, true, 2},
		// Issue #483: a gate held through a brief reopening still offers only
		// what the set holds, even though that reopening measured a residual.
		{"a gated set offers none of a residual a brief opening measured", 8,
			ScaleSetHeadroom{Held: 2, Placed: 2, Fit: 3, Gated: true}, true, 2},
		// Issue #439: a set whose vector cannot start here even once every
		// Linux guest drains -- macOS guests hold what it needs -- would make the
		// job the free slot attracts wait for them. It too offers what it holds.
		{"a stranded idle set offers nothing extra", 2, ScaleSetHeadroom{Stranded: true}, true, 0},
		{"a stranded set still keeps work already assigned", 4, ScaleSetHeadroom{Held: 1, Stranded: true}, true, 1},
		{"a stranded busy set keeps what it holds", 4, ScaleSetHeadroom{Held: 2, Placed: 2, Stranded: true}, true, 2},
		{"a stranded set configured at zero stays at zero", 0, ScaleSetHeadroom{Held: 1, Stranded: true}, true, 0},
		// Issue #535: a node whose residual can start two or more of the set's
		// profile bids one above the standing offer on every set the division
		// gave a share, so it outbids a slot-full node's free slot of one. The
		// bid is bounded: one extra per set holding a share, never the node's
		// whole residual per set (ADR 0076, issue #397).
		{"an idle multi-slot node outbids a full node's standing offer", 4, ScaleSetHeadroom{Fit: 1, NodeFit: 3}, true, 2},
		{"a set holding no share keeps the standing offer of one", 4, ScaleSetHeadroom{NodeFit: 3}, true, 1},
		{"the bid is one extra, never the whole residual", 6, ScaleSetHeadroom{Fit: 1, NodeFit: 6}, true, 2},
		{"a share of two already outbids", 4, ScaleSetHeadroom{Fit: 2, NodeFit: 3}, true, 2},
		{"a busy spacious node bids one above what it holds", 6, ScaleSetHeadroom{Held: 1, Placed: 1, Fit: 1, NodeFit: 2}, true, 3},
		{"work waiting spends the bid", 6, ScaleSetHeadroom{Held: 2, Placed: 1, Fit: 1, NodeFit: 3}, true, 3},
		{"a node with one slot left keeps the old offer", 4, ScaleSetHeadroom{Fit: 1, NodeFit: 1}, true, 1},
		{"the bid stays under the configured ceiling", 1, ScaleSetHeadroom{Fit: 1, NodeFit: 6}, true, 1},
		{"a gated set suppresses the bid", 4, ScaleSetHeadroom{Held: 1, Placed: 1, Fit: 1, NodeFit: 3, Gated: true}, true, 1},
		{"a job on another node leaves the capacity free", 1, ScaleSetHeadroom{Held: 1, Placed: 1, Elsewhere: 1, Fit: 1, NodeFit: 1}, true, 2},
		{"a withdrawn set stays at zero beside it", 0, ScaleSetHeadroom{Held: 1, Placed: 1, Elsewhere: 1, Fit: 1, NodeFit: 1}, true, 0},
		{"a gated node offers nothing beside it", 1, ScaleSetHeadroom{Held: 1, Placed: 1, Elsewhere: 1, Fit: 1, NodeFit: 1, Gated: true}, true, 1},
		{"a stranded set suppresses the bid", 4, ScaleSetHeadroom{Held: 1, Placed: 1, Fit: 1, NodeFit: 3, Stranded: true}, true, 2},
	}
	for _, tc := range cases {
		if got := AdvertisedCapacity(tc.configured, tc.headroom, tc.known); got != tc.want {
			t.Fatalf("%s: AdvertisedCapacity = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func headroomInput(instances domain.Observation[[]domain.Instance]) scheduler.Input {
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	profile := domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux,
		Resources: domain.Resources{CPU: 1, MemoryMB: 2_048, Slots: 1}}
	return scheduler.Input{Now: now, Demands: domain.Fresh([]domain.Demand{}, now), Instances: instances,
		Host: domain.Fresh(domain.Host{Available: domain.Resources{CPU: 4, MemoryMB: 8_192, Slots: 4}}, now),
		Config: scheduler.Config{LinuxCapacity: domain.Resources{CPU: 4, MemoryMB: 8_192, Slots: 4},
			Profiles: map[domain.ProfileID]domain.Profile{"small": profile}}}
}

// TestScaleSetHeadroomFloorsAtTheLargerHeldCountAndOmitsTheUnknown: what a set
// holds is the larger of its own record and GitHub's fresh statistics, and a set
// whose statistics cannot be read has no row at all, so it fails open.
func TestScaleSetHeadroomFloorsAtTheLargerHeldCountAndOmitsTheUnknown(t *testing.T) {
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	binding := Binding{StoreKey: 7, ScaleSetID: 7, Targets: []string{"owner/repo"},
		Profile: domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux}}
	live := domain.Instance{ID: "i-1", Repo: "owner/repo", Profile: "small", Platform: domain.PlatformLinux,
		Resources: domain.Resources{CPU: 1, MemoryMB: 2_048, Slots: 1}, State: domain.InstanceRunning,
		Power: domain.InstancePowerRunning, Demand: domain.DemandKey{Repo: "owner/repo", RunID: 1, Attempt: 1, JobID: 1}}
	foreign := live
	foreign.ID, foreign.Repo = "i-2", "other/repo"
	foreign.Demand.Repo = "other/repo"
	in := headroomInput(domain.Fresh([]domain.Instance{live, foreign}, now))
	ctx := context.Background()

	store := &fakeDemandStore{statistics: operations.DemandStatistics{MessageID: 3, ObservedAt: now,
		Available: 1, Acquired: 1, Assigned: 3, Running: 1}}
	coordinator := DemandCoordinator{Store: store, Now: func() time.Time { return now }}
	rows := coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, map[int64]int{7: 1}, nil)
	if len(rows) != 1 || rows[0].Held != 3 || rows[0].Fit != 2 {
		t.Fatalf("fresh assigned statistics outrank a smaller local count: %+v", rows)
	}
	// GitHub documents no disjointness between its counters: one job may be
	// reported as both acquired and assigned. TotalAssignedJobs is the scaling
	// truth, so that job is held once, not twice.
	store.statistics = operations.DemandStatistics{MessageID: 4, ObservedAt: now, Acquired: 1, Assigned: 1}
	rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil)
	if len(rows) != 1 || rows[0].Held != 1 {
		t.Fatalf("a job reported acquired and assigned must be held once: %+v", rows)
	}
	store.statistics = operations.DemandStatistics{MessageID: 3, ObservedAt: now,
		Available: 1, Acquired: 1, Assigned: 3, Running: 1}
	store.statistics.ObservedAt = now.Add(-time.Hour)
	rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, map[int64]int{7: 1}, nil)
	if len(rows) != 1 || rows[0].Held != 2 {
		t.Fatalf("stale statistics leave the local count (one queued, one live): %+v", rows)
	}
	// A job that another node runs is held here until it ends, and it waits for no
	// guest, so the free slot stays offered (ADR 0115). One on a guest of this node
	// is not elsewhere, also when that guest is gone and its completion got lost.
	store.guests = []string{live.ID, "trf-deleted"}
	store.records = []operations.DemandRecord{{Status: operations.DemandJobStarted, RunnerName: "trf-elsewhere"},
		{Status: operations.DemandJobStarted, RunnerName: live.ID}, {Status: operations.DemandJobStarted},
		{Status: operations.DemandJobStarted, RunnerName: "trf-deleted"},
		{Status: operations.DemandJobAvailable},
		{Status: operations.DemandJobStarted, RunnerName: "trf-faster", Owner: "owner", Repository: "repo", RunnerRequestID: live.Demand.JobID, WorkflowRunID: live.Demand.RunID}}
	rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil)
	if len(rows) != 1 || rows[0].Held != 2 || rows[0].Placed != 2 {
		t.Fatalf("a job that another node runs is held here: %+v", rows)
	}
	// The queue was read before a job started there: it is one of the waiting ones.
	early := in
	early.Demands = domain.Fresh([]domain.Demand{{Key: store.records[0].DemandKey()}}, in.Now)
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, early, map[int64]int{7: 1}, nil); len(rows) != 1 || rows[0].Held != 2 || rows[0].Placed != 1 {
		t.Fatalf("one job counted as waiting and as started: %+v", rows)
	}
	// GitHub counted one job in its last message, the guest here, so that end got lost.
	assigned := store.statistics.Assigned
	store.statistics.Assigned = 1
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 1 || rows[0].Held != 1 || rows[0].Elsewhere != 0 {
		t.Fatalf("a job that GitHub no longer counts still runs elsewhere: %+v", rows)
	}
	store.statistics.Assigned = assigned
	store.guestErr = errors.New("instances down")
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 0 {
		t.Fatalf("unreadable instances are unknown, not another node's: %+v", rows)
	}
	store.guestErr = nil
	store.records, store.err = nil, errors.New("demand down")
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 0 {
		t.Fatalf("unreadable demand is unknown, not zero: %+v", rows)
	}
	store.err = nil
	missing := DemandCoordinator{Store: statisticsNotFoundStore{store}, Now: coordinator.Now}
	if rows = missing.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 1 || rows[0].Held != 1 {
		t.Fatalf("absent statistics leave the live instance: %+v", rows)
	}
	broken := DemandCoordinator{Store: statisticsReadErrorStore{store}, Now: coordinator.Now}
	if rows = broken.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 0 {
		t.Fatalf("unreadable statistics are unknown, not zero: %+v", rows)
	}
	unlisted := DemandCoordinator{Store: activeDemandsErrorStore{store}, Now: coordinator.Now}
	if rows = unlisted.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 0 {
		t.Fatalf("unreadable jobs are unknown, not absent elsewhere: %+v", rows)
	}
	unknownProfile := binding
	unknownProfile.Profile.ID = "absent"
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{unknownProfile}, in, nil, nil); len(rows) != 0 {
		t.Fatalf("a profile the scheduler cannot size is unknown: %+v", rows)
	}
	unavailable := headroomInput(domain.Unavailable[[]domain.Instance]("tart down"))
	if rows = coordinator.scaleSetHeadroom(ctx, []Binding{binding}, unavailable, nil, nil); rows != nil {
		t.Fatalf("an unavailable inventory has no headroom at all: %+v", rows)
	}
	plain := DemandCoordinator{Store: noStatisticsStore{store}, Now: coordinator.Now}
	if rows = plain.scaleSetHeadroom(ctx, []Binding{binding}, in, nil, nil); len(rows) != 1 || rows[0].Held != 1 {
		t.Fatalf("a store without statistics leaves the local count: %+v", rows)
	}
}

// TestScaleSetHeadroomSharesOneResidualAcrossTheNodesSets is issue #397. Three
// scopes each bind one set of the same profile on a node whose residual starts
// four more instances. Every set used to be handed all four, so GitHub, which
// fills each set to what it advertised, could place twelve jobs on a node that
// can start four while a sibling advertising the same labels sat idle. What the
// sets are offered beyond what they hold must add up to the residual, once.
func TestScaleSetHeadroomSharesOneResidualAcrossTheNodesSets(t *testing.T) {
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	in := headroomInput(domain.Fresh([]domain.Instance{}, now))
	// The node admits, so the advertisement below is the ungated offer the
	// bound is about (a gated node offers only what it holds).
	in.Host.Value.Pressure = domain.HostPressure{AdmissionAllowed: true}
	profile := domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux}
	bindings := []Binding{
		{StoreKey: 1, ScaleSetID: 1, Scope: "fleet", Targets: []string{"a/repo"}, Profile: profile},
		{StoreKey: 2, ScaleSetID: 2, Scope: "knee", Targets: []string{"b/repo"}, Profile: profile},
		{StoreKey: 3, ScaleSetID: 3, Scope: "sudoku", Targets: []string{"c/repo"}, Profile: profile},
	}
	coordinator := DemandCoordinator{Store: noStatisticsStore{&fakeDemandStore{}}, Now: func() time.Time { return now }}
	rows := coordinator.scaleSetHeadroom(context.Background(), bindings, in, nil, nil)
	if len(rows) != len(bindings) {
		t.Fatalf("every set is sized: %+v", rows)
	}
	offered, advertisedFree := 0, 0
	for _, row := range rows {
		offered += row.Fit
		// Issue #535 bids one above the standing offer on an idle node, and that
		// is the whole of it: beyond its share a set is offered at most the one
		// standing slot (ADR 0082), never the node's residual once per set.
		free := AdvertisedCapacity(4, row, true) - row.Held
		if free > row.Fit+1 {
			t.Fatalf("a set is advertised %d free on a share of %d; at most its share plus one standing slot: %+v", free, row.Fit, row)
		}
		advertisedFree += free
	}
	if offered != 4 {
		t.Fatalf("the sets are offered %d beyond what they hold in total, want the residual of 4 once: %+v", offered, rows)
	}
	if limit := 4 + len(rows); advertisedFree > limit {
		t.Fatalf("the sets advertise %d free in total, want at most the residual of 4 plus one standing slot per set (%d): %+v",
			advertisedFree, limit, rows)
	}
}

// TestScaleSetHeadroomHoldsOnlyWorkGitHubStillAssignsTheSet: a set's floor is
// the work GitHub has given it and not finished. A failed guest and a guest
// tearing down after its job are on the node but hold no assignment, so counting
// them advertised a slot GitHub then filled while the node had none (#397).
func TestScaleSetHeadroomHoldsOnlyWorkGitHubStillAssignsTheSet(t *testing.T) {
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	binding := Binding{StoreKey: 7, ScaleSetID: 7, Targets: []string{"owner/repo"},
		Profile: domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux}}
	key := func(job int64) domain.DemandKey {
		return domain.DemandKey{Repo: "owner/repo", RunID: 1, Attempt: 1, JobID: job}
	}
	running := domain.Instance{ID: "i-run", Repo: "owner/repo", Profile: "small", Platform: domain.PlatformLinux,
		Resources: domain.Resources{CPU: 1, MemoryMB: 2_048, Slots: 1}, State: domain.InstanceRunning,
		Power: domain.InstancePowerRunning, Demand: key(1)}
	failed, draining, stopping := running, running, running
	failed.ID, failed.State, failed.Demand = "i-failed", domain.InstanceFailed, key(2)
	draining.ID, draining.State, draining.Demand = "i-drain", domain.InstanceDraining, key(3)
	stopping.ID, stopping.State, stopping.Demand = "i-stop", domain.InstanceStopping, key(4)
	in := headroomInput(domain.Fresh([]domain.Instance{running, failed, draining, stopping}, now))
	coordinator := DemandCoordinator{Store: noStatisticsStore{&fakeDemandStore{}}, Now: func() time.Time { return now }}
	rows := coordinator.scaleSetHeadroom(context.Background(), []Binding{binding}, in, nil, nil)
	if len(rows) != 1 || rows[0].Held != 1 || rows[0].Placed != 1 {
		t.Fatalf("only the running guest holds an assignment, and it is placed: %+v", rows)
	}
	// A queued job with no guest yet is held but not placed.
	rows = coordinator.scaleSetHeadroom(context.Background(), []Binding{binding}, in, map[int64]int{7: 1}, nil)
	if len(rows) != 1 || rows[0].Held != 2 || rows[0].Placed != 1 {
		t.Fatalf("a queued job is held, not placed: %+v", rows)
	}
}

// TestScaleSetHeadroomServesTheSetGitHubShowsWaitingAndRespectsItsCeiling: the
// one free slot goes to the set whose scope has a job queued that this node has
// not been handed, and a set already holding its configured capacity is offered
// nothing it could not advertise.
func TestScaleSetHeadroomServesTheSetGitHubShowsWaitingAndRespectsItsCeiling(t *testing.T) {
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	profile := domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux}
	busy := func(id string, job int64) domain.Instance {
		return domain.Instance{ID: id, Repo: "a/repo", Profile: "small", Platform: domain.PlatformLinux,
			Resources: domain.Resources{CPU: 1, MemoryMB: 2_048, Slots: 1}, State: domain.InstanceRunning,
			Power: domain.InstancePowerRunning, Demand: domain.DemandKey{Repo: "a/repo", RunID: 1, Attempt: 1, JobID: job}}
	}
	in := headroomInput(domain.Fresh([]domain.Instance{busy("i-1", 1), busy("i-2", 2), busy("i-3", 3)}, now))
	bindings := []Binding{
		{StoreKey: 1, ScaleSetID: 1, Targets: []string{"a/repo"}, Profile: profile, Capacity: 3},
		{StoreKey: 2, ScaleSetID: 2, Targets: []string{"b/repo"}, Profile: profile, Capacity: 3},
		{StoreKey: 3, ScaleSetID: 3, Targets: []string{"c/repo"}, Profile: profile, Capacity: 3},
	}
	coordinator := DemandCoordinator{Store: noStatisticsStore{&fakeDemandStore{}}, Now: func() time.Time { return now }}
	rows := coordinator.scaleSetHeadroom(context.Background(), bindings, in, nil, map[int64]int{3: 2})
	if len(rows) != 3 || rows[0].Held != 3 || rows[0].Fit != 0 || rows[1].Fit != 0 || rows[2].Fit != 1 {
		t.Fatalf("the one free slot belongs to the set with work waiting, never to the full one: %+v", rows)
	}
}

// TestResidualAdvertisementKeepsTheLastReadyView pins how the node-wide view
// moves (issues #388 and #397). Before any ready tick every set advertises its
// configured capacity. A ready tick replaces the view. Nothing else does: a
// failed tick, a tick whose plan was not ready, and a ready tick that could not
// size the envelope all leave the last view in place, for as long as they last.
func TestResidualAdvertisementKeepsTheLastReadyView(t *testing.T) {
	var advertisement ResidualAdvertisement
	if advertisement.Capacity(18, 2) != 2 {
		t.Fatal("before any tick the configured capacity is advertised")
	}
	ready := TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady},
		Headroom: []ScaleSetHeadroom{{StoreKey: 18}, {StoreKey: 20, Held: 2}}}
	advertisement.Observe(ready, nil)
	if advertisement.Capacity(18, 2) != 1 || advertisement.Capacity(20, 3) != 2 || advertisement.Capacity(99, 3) != 3 {
		t.Fatalf("ready view: %d %d %d, want 1 2 3", advertisement.Capacity(18, 2), advertisement.Capacity(20, 3),
			advertisement.Capacity(99, 3))
	}
	for name, tick := range map[string]struct {
		result TickResult
		err    error
	}{
		"a failed tick":         {err: errors.New("store")},
		"a blocked plan":        {result: TickResult{Plan: scheduler.Plan{Status: scheduler.PlanBlockedObservation}}},
		"a ready tick, unsized": {result: TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady}}},
		"a ready tick that errs": {result: TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady},
			Headroom: []ScaleSetHeadroom{{StoreKey: 20}}}, err: errors.New("commit")},
	} {
		advertisement.Observe(tick.result, tick.err)
		if got := advertisement.Capacity(20, 3); got != 2 {
			t.Fatalf("%s replaced the last view: advertised %d, want 2", name, got)
		}
	}
	advertisement.Observe(TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady},
		Headroom: []ScaleSetHeadroom{{StoreKey: 20, Held: 2, Fit: 1}}}, nil)
	if advertisement.Capacity(20, 3) != 3 || advertisement.Capacity(18, 2) != 2 {
		t.Fatal("a new ready view replaces the old one whole")
	}
	var absent *ResidualAdvertisement
	absent.Observe(ready, nil)
	if absent.Capacity(18, 2) != 2 {
		t.Fatal("no advertisement advertises the configured capacity")
	}
	if absent.Offering(18, 2) {
		t.Fatal("no headroom observation cannot prove a free slot")
	}
	var fresh ResidualAdvertisement
	if fresh.Offering(18, 1) {
		t.Fatal("unobserved advertisement must not report offering")
	}
	fresh.Observe(TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady}, Headroom: []ScaleSetHeadroom{
		{StoreKey: 1, Gated: true},
	}}, nil)
	if fresh.Offering(1, 1) {
		t.Fatal("gated scale set must not report offering")
	}
	fresh.Observe(TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady}, Headroom: []ScaleSetHeadroom{
		{StoreKey: 2, Stranded: true},
		{StoreKey: 3},
	}}, nil)
	if fresh.Offering(2, 1) || !fresh.Offering(3, 1) || fresh.Offering(99, 1) {
		t.Fatalf("Offering(stranded=%v open=%v unknown=%v), want false true false",
			fresh.Offering(2, 1), fresh.Offering(3, 1), fresh.Offering(99, 1))
	}
	// Issue #520: a tick that cannot replace the view keeps it for the
	// advertisement, but it is no longer a current offer. Orphan recovery acts
	// on an offer only while the latest tick measured it.
	for name, tick := range map[string]struct {
		result TickResult
		err    error
	}{
		"a failed tick":         {err: errors.New("store")},
		"a blocked plan":        {result: TickResult{Plan: scheduler.Plan{Status: scheduler.PlanBlockedObservation}}},
		"a ready tick, unsized": {result: TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady}}},
	} {
		fresh.Observe(TickResult{Plan: scheduler.Plan{Status: scheduler.PlanReady}, Headroom: []ScaleSetHeadroom{{StoreKey: 3}}}, nil)
		fresh.Observe(tick.result, tick.err)
		if fresh.Offering(3, 1) {
			t.Fatalf("after %s the last view is stale and must not report offering", name)
		}
		if fresh.Capacity(3, 2) != 1 {
			t.Fatalf("after %s the advertisement still keeps the last view", name)
		}
	}
}

// TestResidualAdvertisementHoldsTheGateThroughBriefOpenings is issue #483's
// busy case. On 2026-11-03 ubuntu-vitalii ran guests while its admission gate
// flapped between swap and CPU pressure, open for 1 to 23 s every minute or
// two. Session yield rightly kept its sessions, because the running guests
// report through them (#432). Each brief opening put the node's sets back on
// the standing offer and the measured residual for a whole long poll, so jobs
// kept binding to a node that could not start them, and waited up to an hour
// while siblings were idle. A gate that reopens must stay open for Reopen
// before the node is offered more than it holds.
func TestResidualAdvertisementHoldsTheGateThroughBriefOpenings(t *testing.T) {
	start := time.Date(2026, 11, 3, 14, 7, 5, 0, time.UTC)
	advertisement := ResidualAdvertisement{Reopen: 2 * time.Minute}
	// Two live guests hold the set's two assigned jobs. An open tick measures
	// room for three more.
	tick := func(at time.Duration, gated bool) {
		fit := 3
		if gated {
			fit = 0
		}
		advertisement.Observe(TickResult{At: start.Add(at), Plan: scheduler.Plan{Status: scheduler.PlanReady},
			Headroom: []ScaleSetHeadroom{{StoreKey: 7, Held: 2, Placed: 2, Fit: fit, Gated: gated}}}, nil)
	}
	steps := []struct {
		at    time.Duration
		gated bool
		want  int
		why   string
	}{
		{0, true, 2, "a gated busy set offers what it holds"},
		{37 * time.Second, false, 2, "a gate open for one tick is not a node that can admit"},
		{38 * time.Second, true, 2, "closed again"},
		{129 * time.Second, false, 2, "a 7 s opening"},
		{136 * time.Second, true, 2, "closed again"},
		{200 * time.Second, false, 2, "open, but not yet for the reopen bound"},
		{260 * time.Second, false, 2, "open for one minute"},
		{320 * time.Second, false, 5, "open for the whole bound: held plus fit"},
	}
	for _, step := range steps {
		tick(step.at, step.gated)
		if got := advertisement.Capacity(7, 8); got != step.want {
			t.Fatalf("at +%s (%s): advertised %d, want %d", step.at, step.why, got, step.want)
		}
	}
}

// TestResidualAdvertisementAnEmptyHeadroomDoesNotMoveTheGate covers a tick
// that planned but measured no set at all, as when every binding's statistics
// read fails. Such a tick says nothing about the host's guardrails. Counting it
// as an open tick let two minutes of statistics outage end a refusal that was
// still standing, and put the standing offer back on the first opening after
// the outage. A node never widens what it advertises on a fact it could not
// establish (ADR 0096).
func TestResidualAdvertisementAnEmptyHeadroomDoesNotMoveTheGate(t *testing.T) {
	start := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	advertisement := ResidualAdvertisement{Reopen: 2 * time.Minute}
	observe := func(at time.Duration, rows []ScaleSetHeadroom) {
		advertisement.Observe(TickResult{At: start.Add(at), Plan: scheduler.Plan{Status: scheduler.PlanReady}, Headroom: rows}, nil)
	}
	gated := []ScaleSetHeadroom{{StoreKey: 7, Held: 2, Placed: 2, Gated: true}}
	open := []ScaleSetHeadroom{{StoreKey: 7, Held: 2, Placed: 2, Fit: 3}}
	observe(0, gated)
	// Three minutes with no row at all: longer than the reopen bound.
	for at := 5 * time.Second; at <= 3*time.Minute; at += 5 * time.Second {
		observe(at, []ScaleSetHeadroom{})
	}
	if got := advertisement.Capacity(7, 8); got != 2 {
		t.Fatalf("after an outage of rows: advertised %d, want the 2 it holds", got)
	}
	// The first measured tick lands in a brief opening of a gate that never
	// stayed open.
	observe(3*time.Minute+5*time.Second, open)
	if got := advertisement.Capacity(7, 8); got != 2 {
		t.Fatalf("on the first opening after the outage: advertised %d, want the 2 it holds", got)
	}
}

// TestRefusalEpisodeEndsOnlyAfterContinuousAdmission pins the hysteresis both
// the advertisement and session yield read: a refusal outlives openings
// shorter than Reopen, and a clock correction earns no elapsed time.
func TestRefusalEpisodeEndsOnlyAfterContinuousAdmission(t *testing.T) {
	start := time.Date(2026, 11, 3, 14, 0, 0, 0, time.UTC)
	episode := RefusalEpisode{Reopen: 2 * time.Minute}
	if episode.Observe(start, false) || !episode.Since().IsZero() {
		t.Fatal("admission outside a refusal started one")
	}
	if !episode.Observe(start.Add(time.Minute), true) || !episode.Since().Equal(start.Add(time.Minute)) {
		t.Fatal("a refused tick did not start a refusal")
	}
	opened := start.Add(2 * time.Minute)
	if !episode.Observe(opened, false) {
		t.Fatal("the first allowed tick ended the refusal")
	}
	// The clock moves back a minute: the reopen bound restarts from there.
	corrected := opened.Add(-time.Minute)
	if !episode.Observe(corrected, false) || !episode.Observe(corrected.Add(time.Minute+59*time.Second), false) {
		t.Fatal("a backward clock let the refusal end before the reopen bound")
	}
	if episode.Observe(corrected.Add(2*time.Minute), false) || !episode.Since().IsZero() {
		t.Fatal("two minutes of continuous admission did not end the refusal")
	}
	// A refusal whose clock moves back is dated from the corrected instant.
	episode.Observe(start.Add(time.Hour), true)
	episode.Observe(start.Add(50*time.Minute), true)
	if !episode.Since().Equal(start.Add(50 * time.Minute)) {
		t.Fatalf("a refusal is dated %s after a backward clock, want the corrected instant", episode.Since())
	}
}

// TestScaleSetHeadroomMarksANodeItsOwnGuardrailsRefuse is issue #428: a node
// behind its memory, swap, CPU, disk or inode gate is gated, and loses the
// standing offer of one. An update drain is not host pressure (hostHealthy): it
// is bounded and self-imposed, and keeping its offer is what keeps a job queued
// while every matching node is draining or full from being assigned to no set
// (issue #422).
func TestScaleSetHeadroomMarksANodeItsOwnGuardrailsRefuse(t *testing.T) {
	now := time.Date(2026, 10, 26, 6, 49, 0, 0, time.UTC)
	binding := Binding{StoreKey: 7, ScaleSetID: 7, Targets: []string{"owner/repo"},
		Profile: domain.Profile{ID: "small", Route: "tiered", Platform: domain.PlatformLinux}}
	coordinator := DemandCoordinator{Store: noStatisticsStore{&fakeDemandStore{}}, Now: func() time.Time { return now }}
	for _, tc := range []struct {
		reason  string
		allowed bool
		gated   bool
	}{
		{"capacity available", true, false},
		{"memory reserve", false, true},
		{"swap pressure", false, true},
		{"cpu pressure", false, true},
		{"disk reserve", false, true},
		{"inode reserve", false, true},
		{updateDrainReason, false, false},
	} {
		in := headroomInput(domain.Fresh([]domain.Instance{}, now))
		in.Host.Value.Pressure = domain.HostPressure{AdmissionAllowed: tc.allowed, AdmissionReason: tc.reason}
		if !tc.allowed {
			in.Host.Value.Available = domain.Resources{}
		}
		rows := coordinator.scaleSetHeadroom(context.Background(), []Binding{binding}, in, nil, nil)
		if len(rows) != 1 || rows[0].Gated != tc.gated {
			t.Fatalf("%s: gated = %+v, want %v", tc.reason, rows, tc.gated)
		}
	}
}

// TestScaleSetHeadroomStrandsAVectorOnlyMacOSGuestsHold is issue #439 on the
// mini: two maestro guests hold 8 of its 10 CPUs for up to their occupancy
// budget. The linux-4x8 set cannot start a job until they end, so it keeps no
// standing offer and the job goes to a sibling; the linux-2x4 set starts one
// beside them and keeps its offer. Work already assigned is never taken back,
// and a node full of its own Linux work keeps the offer (issue #422).
func TestScaleSetHeadroomStrandsAVectorOnlyMacOSGuestsHold(t *testing.T) {
	now := time.Date(2026, 10, 28, 5, 18, 5, 0, time.UTC)
	large := domain.Profile{ID: "large", Route: "linux-4x8", Platform: domain.PlatformLinux,
		Resources: domain.Resources{CPU: 4, MemoryMB: 8_192, Slots: 1}}
	medium := domain.Profile{ID: "medium", Route: "linux-2x4", Platform: domain.PlatformLinux,
		Resources: domain.Resources{CPU: 2, MemoryMB: 4_096, Slots: 1}}
	maestro := domain.Profile{ID: "maestro", Route: "macos-maestro", Platform: domain.PlatformMacOS,
		Resources: domain.Resources{CPU: 4, MemoryMB: 7_168, Slots: 1}, MaxActive: 2}
	guest := func(id string, profile domain.Profile, job int64) domain.Instance {
		return domain.Instance{ID: id, Repo: "other/repo", Profile: profile.ID, Platform: profile.Platform,
			Resources: profile.Resources, State: domain.InstanceRunning, Power: domain.InstancePowerRunning,
			Demand: domain.DemandKey{Repo: "other/repo", RunID: 1, Attempt: 1, JobID: job}}
	}
	mini := func(instances ...domain.Instance) scheduler.Input {
		return scheduler.Input{Now: now, Demands: domain.Fresh([]domain.Demand{}, now),
			Instances: domain.Fresh(instances, now),
			Host: domain.Fresh(domain.Host{Capacity: domain.Resources{CPU: 10, MemoryMB: 24_576, Slots: 4},
				Available: domain.Resources{CPU: 10, MemoryMB: 20_000, Slots: 4},
				Pressure:  domain.HostPressure{AdmissionAllowed: true, AdmissionReason: "capacity available"}}, now),
			Config: scheduler.Config{ElasticHostEnvelope: true, MixedPlatformAdmission: true,
				LinuxCapacity: domain.Resources{CPU: 10, MemoryMB: 23_552, Slots: 4},
				HostBudget:    domain.Resources{CPU: 10, MemoryMB: 23_552},
				Profiles:      map[domain.ProfileID]domain.Profile{"large": large, "medium": medium, "maestro": maestro}}}
	}
	bindings := []Binding{
		{StoreKey: 18, ScaleSetID: 18, Scope: "knee", Targets: []string{"owner/repo"}, Profile: large, Capacity: 2},
		{StoreKey: 19, ScaleSetID: 19, Scope: "knee", Targets: []string{"owner/repo"}, Profile: medium, Capacity: 2},
	}
	coordinator := DemandCoordinator{Store: noStatisticsStore{&fakeDemandStore{}}, Now: func() time.Time { return now }}
	advertised := func(in scheduler.Input, held map[int64]int) map[int64]int {
		t.Helper()
		rows := coordinator.scaleSetHeadroom(context.Background(), bindings, in, held, nil)
		if len(rows) != len(bindings) {
			t.Fatalf("every set is sized: %+v", rows)
		}
		got := map[int64]int{}
		for index, row := range rows {
			got[row.StoreKey] = AdvertisedCapacity(bindings[index].Capacity, row, true)
		}
		return got
	}

	maestros := mini(guest("maestro-1", maestro, 1), guest("maestro-2", maestro, 2))
	if got := advertised(maestros, nil); got[18] != 0 || got[19] != 1 {
		t.Fatalf("beside two maestro guests the 4x8 set offers %d (want 0) and the 2x4 set %d (want 1)", got[18], got[19])
	}
	if got := advertised(maestros, map[int64]int{18: 1}); got[18] != 1 {
		t.Fatalf("a 4x8 job already assigned here is kept: advertised %d, want 1", got[18])
	}
	full := mini(guest("large-1", large, 1), guest("large-2", large, 2))
	if got := advertised(full, nil); got[18] != 1 {
		t.Fatalf("a node full of its own Linux work keeps the standing offer: advertised %d, want 1", got[18])
	}
}
