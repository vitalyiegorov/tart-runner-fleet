package simulation_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

// This file pins history. Three production incidents that already have ADRs are
// re-expressed as deterministic simulator traces, proving the harness reaches
// the state each incident reached; and FINDING 1 -- the defect this harness found
// first -- is pinned as a minimal three-tick regression over the real store.

// ---------------------------------------------------------------------------
// FINDING 1 -- fixed 2026-08-03, ADR 0027's cross-tick amendment
// ---------------------------------------------------------------------------

// TestFindingRespawnOfALiveIncarnation is the smallest complete statement of
// FINDING 1, and it needs no simulator at all: a real store, a real
// DemandCoordinator, a real Engine, one demand, three consecutive ticks.
//
// GitHub keeps a job Available until a runner acquires it, and production
// acquires at the reachable -> registering edge, minutes after the spawn. In
// between, ActiveDemands still returns the demand as JobAvailable and the
// statistics bound still admits it. Before the fix nothing between the queue and
// the plan filtered a demand a live instance already incarnates -- only the
// degraded trickle path did -- so the second tick re-derived the byte-identical
// content-addressed spawn, ApplyPlan refused it on the instances primary key,
// and because a refused plan is discarded whole the tick admitted nothing else.
// The plan is a pure function of its inputs, so every tick of the boot window
// rebuilt the same refusal.
//
// app.plannableDemands is now the one seam that assembles the scheduler's queue,
// so the second tick plans nothing. The third tick proves the other half of the
// rule: a TERMINAL incarnation releases its demand, which is how an instance
// failure is retried.
func TestFindingRespawnOfALiveIncarnation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 8, 3, 9, 0, 0, 0, time.UTC)
	// One clock for the whole incident, the store included (issue #249). Everything
	// below judges instants against `now`, so a store stamping durable rows from
	// the process clock would be a second world with no relation to this one.
	store, err := sqlite.Open(ctx, ":memory:", sqlite.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	profile := domain.Profile{ID: "small", Platform: domain.PlatformLinux, Route: "linux-small",
		Resources: domain.Resources{CPU: 1, MemoryMB: 2_048, Slots: 1}}
	binding := app.Binding{StoreKey: 1, ScaleSetID: 1, Scope: "sim/small",
		ScaleSetLabels: []string{"self-hosted", "linux-small"}, Profile: profile}
	if _, err := store.ApplyDemandBatch(ctx, 1, 1, []operations.DemandEvent{{
		Kind: operations.DemandJobAvailable, RunnerRequestID: 77, Owner: "a", Repository: "repo",
		WorkflowRunID: 9, JobID: "job-77", DisplayName: "build", WorkflowRef: "refs/heads/main",
		EventName: "push", Labels: []string{"self-hosted", "linux-small"}, QueueTime: now.Add(-time.Minute),
	}}); err != nil {
		t.Fatalf("apply demand batch: %v", err)
	}
	if _, err := store.PutDemandStatistics(ctx, 1, operations.DemandStatistics{MessageID: 1, Available: 1, ObservedAt: now}); err != nil {
		t.Fatalf("publish statistics: %v", err)
	}

	engine := app.Engine{Store: store, Inventory: durableInventory{store: store, now: func() time.Time { return now }},
		Config: scheduler.Config{LinuxCapacity: domain.Resources{CPU: 10, MemoryMB: 22_528, Slots: 4},
			FairnessAge: 5 * time.Minute, RepoCaps: map[string]int{"a/repo": 4},
			Profiles: map[domain.ProfileID]domain.Profile{"small": profile}},
		Bindings: []app.Binding{binding}, ControllerID: simOwner, Mode: reconcile.Authority,
		Now: func() time.Time { return now }}

	first, err := engine.Tick(ctx)
	if err != nil || !first.Applied || len(first.Plan.Operations) != 1 {
		t.Fatalf("first tick must spawn exactly once: applied=%t ops=%d err=%v", first.Applied, len(first.Plan.Operations), err)
	}
	spawned := firstInstance(t, store)

	now = now.Add(20 * time.Second)
	second, secondErr := engine.Tick(ctx)
	if secondErr != nil {
		t.Fatalf("FINDING 1 is back: the boot window refused a tick: %v", secondErr)
	}
	if len(second.Plan.Operations) != 0 {
		t.Fatalf("a demand its own VM is already booting must not be planned again: %#v", second.Plan.Operations)
	}
	if len(second.Demands) != 0 {
		t.Fatalf("the plannable queue must not carry an incarnated demand: %#v", second.Demands)
	}
	// The queue itself stays fully visible: filtering the plannable queue is not
	// hiding durable demand from the SLO monitor.
	if second.Queues["small"].Count != 1 {
		t.Fatalf("queue visibility lost during the boot window: %#v", second.Queues)
	}
	// And the property (e) oracle -- the one that named this defect -- is clean.
	observation := tickObservation{Tick: 2, Now: now, Plan: second.Plan, Applied: second.Applied,
		Err: secondErr, Demands: second.Demands, Instances: second.Instances}
	if findings := noDoubleAdmissionChecker()(&world{}, observation); len(findings) != 0 {
		t.Fatalf("property (e) must be clean, got %v", findings)
	}

	// The lifecycle edge the fix must not break: the VM fails, releasing the
	// demand, and the next tick retries it as a fresh attempt (ADR 0028).
	failInstance(t, store, spawned)
	now = now.Add(20 * time.Second)
	third, thirdErr := engine.Tick(ctx)
	if thirdErr != nil || !third.Applied {
		t.Fatalf("a failed incarnation must be retried: applied=%t err=%v", third.Applied, thirdErr)
	}
	if len(third.Plan.Operations) != 1 || third.Plan.Operations[0].Kind != scheduler.OperationSpawn {
		t.Fatalf("the retry must be exactly one spawn: %#v", third.Plan.Operations)
	}
	if retried := firstInstance(t, store); retried == spawned {
		t.Fatalf("the retry reused the failed identity %q", spawned)
	}
}

// firstInstance is the identity of the sole non-terminal instance the store
// holds, so the regression can name the incarnation it drives.
func firstInstance(t *testing.T, store *sqlite.Store) string {
	t.Helper()
	live, err := store.LiveInstances(context.Background())
	if err != nil {
		t.Fatalf("read live instances: %v", err)
	}
	for _, instance := range live {
		if instance.State != operations.StateFailed {
			return instance.ID
		}
	}
	t.Fatalf("no live instance: %#v", live)
	return ""
}

// failInstance drives one instance to the terminal failed state through the real
// durable transition, which is what releases its demand for a retry.
func failInstance(t *testing.T, store *sqlite.Store, id string) {
	t.Helper()
	ctx := context.Background()
	instance, err := store.Instance(ctx, id)
	if err != nil {
		t.Fatalf("read instance %s: %v", id, err)
	}
	if _, err := store.Advance(ctx, lifecycle.StateChange{InstanceID: id, ExpectedState: instance.State,
		ExpectedVersion: instance.Version, NextState: operations.StateFailed, FailureCode: "clone_failed"}); err != nil {
		t.Fatalf("fail instance %s: %v", id, err)
	}
}

// durableInventory is the smallest honest inventory: the durable rows, powered
// on, against a fixed envelope. FINDING 1 needs no host or Tart nondeterminism to
// reproduce, and leaving them out is what makes the reproduction unarguable.
type durableInventory struct {
	store *sqlite.Store
	now   func() time.Time
}

func (d durableInventory) Observe(ctx context.Context) (domain.Observation[[]domain.Instance], domain.Observation[domain.Host]) {
	stored, err := d.store.LiveInstances(ctx)
	if err != nil {
		return domain.Unavailable[[]domain.Instance]("durable instance inventory unavailable"),
			domain.Unavailable[domain.Host]("durable instance inventory unavailable")
	}
	instances := make([]domain.Instance, 0, len(stored))
	for _, instance := range stored {
		instances = append(instances, domain.Instance{ID: instance.ID, Repo: instance.Repo, Demand: instance.Demand,
			Platform: instance.Platform, Profile: instance.Profile, Route: instance.Route,
			Resources: instance.Resources, State: instance.State, Power: domain.InstancePowerRunning})
	}
	host := domain.Host{Available: domain.Resources{CPU: 10, MemoryMB: 22_528, Slots: 4}}
	return domain.Fresh(instances, d.now()), domain.Fresh(host, d.now())
}

// ---------------------------------------------------------------------------
// Incident 2026-08-01 -- ADR 0026, the ghost queued demand
// ---------------------------------------------------------------------------

// TestGhostQueuedDemandIncidentReplaysThroughTheSimulator drives the whole
// 2026-08-01 incident through the harness: a run cancelled server side that the
// broker keeps advertising, a VM spawned for it that registers and never goes
// busy, a queue that never reaches zero, and a fleet that cannot become
// quiescent -- which is what blocked every production release that night.
//
// The trace is one arrival and one silent cancellation. Everything else is the
// composition: complete REST snapshots accrue absence, both of ADR 0026's bounds
// close, the demand is retired as a revocable conclusion, and the fleet settles.
func TestGhostQueuedDemandIncidentReplaysThroughTheSimulator(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	trace := simTrace{Seed: 20_260_801, Ticks: 80, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "push"},
		{Tick: 3, Kind: eventSilentCancel},
		{Tick: 4, Kind: eventStopArrivals},
	}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("the ghost incident must no longer violate a property: %s", findings[0])
	}
	// While the ghost is durable the queue is non-empty and a runner exists for
	// it: the fleet is doing exactly what the incident describes.
	if !w.observationsShowGhost() {
		t.Fatal("the harness never reproduced the ghost: no tick carried queued demand for the cancelled run")
	}
	// And the REST evidence eventually retires it, which is the ADR 0026 repair.
	final := w.observations[len(w.observations)-1]
	if final.Queued != 0 {
		t.Fatalf("proven-absent demand was never retired: %d still queued", final.Queued)
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
	if pending := w.pendingOperations(); pending != 0 {
		t.Fatalf("the outbox never drained: %d operations", pending)
	}
}

// observationsShowGhost reports whether any tick saw the cancelled run still
// queued, which is the incident state the harness must be able to reach.
//
// It reads the durable queue depth rather than the plannable one: the ghost's
// own runner is live for most of the window, so the plannable queue correctly
// excludes it, while the queue the incident was reported from -- and the one the
// SLO monitor watches -- still carries it.
func (w *world) observationsShowGhost() bool {
	for _, observation := range w.observations {
		if observation.Tick > 6 && observation.Queued > 0 {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Incident 2026-08-02 -- ADR 0027, one tick admitting a demand twice
// ---------------------------------------------------------------------------

// TestDoubleAdmissionIncidentIsPinnedByPropertyE re-expresses the 2026-08-02
// wedge. The incident's own artifact was a single plan carrying two operations
// with one content address and two instance intents with one instance name, so
// this pins both halves: the oracle names that artifact, and today's scheduler in
// the incident's exact topology emits the demand once.
func TestDoubleAdmissionIncidentIsPinnedByPropertyE(t *testing.T) {
	t.Parallel()
	// The incident topology: a busy xl Linux runner holding six of ten cores, an
	// aged macOS builder heading the global FIFO that cannot fit beside it, and an
	// aged smallest-tier Linux job that fits the residual. The historical plan
	// admitted that Linux job twice -- once as bounded handoff backfill, once
	// through the complementary remainder pass.
	config := findingConfig(nil)
	live := []domain.Instance{findingInstance("trf-xl-live", "a/repo", "xl", domain.InstanceRunning)}
	head := findingDemand("b/repo", 51, 80*time.Minute, "builder")
	contested := findingDemand("a/repo", 52, 70*time.Minute, "small")

	plan := scheduler.PlanTick(scheduler.Input{Now: findingNow, Config: config,
		Demands:   domain.Fresh([]domain.Demand{head, contested}, findingNow),
		Instances: domain.Fresh(live, findingNow),
		Host:      domain.Fresh(domain.Host{Available: domain.Resources{CPU: 4, MemoryMB: 10_240, Slots: 3}}, findingNow)})
	admitted := spawnedKeys(plan)
	if len(admitted) != 1 || admitted[0] != contested.Key {
		t.Fatalf("ADR 0027 regressed: the contested demand must be admitted exactly once, got %v", admitted)
	}

	// The historical artifact, replayed against the oracle. This is what the
	// harness would have reported on 2026-08-02 at 09:59:51Z.
	historical := plan
	historical.Operations = append(append([]scheduler.Operation(nil), plan.Operations...), plan.Operations[0])
	observation := tickObservation{Tick: 1, Now: findingNow, Plan: historical,
		Demands: []domain.Demand{head, contested}, Instances: live}
	findings := noDoubleAdmissionChecker()(&world{}, observation)
	if len(findings) != 1 || findings[0].Kind != findingDoubleAdmit || findings[0].Signature != "" {
		t.Fatalf("property (e) must flag the historical plan as a hard violation, got %v", findings)
	}
	// A duplicated operation is also a duplicated identity, so property (d) is a
	// second, independent witness of the same incident.
	if identity := identityUniquenessChecker()(&world{}, observation); len(identity) != 1 {
		t.Fatalf("property (d) must flag the repeated operation identity, got %v", identity)
	}
}

// ---------------------------------------------------------------------------
// Incident 2026-08-02 -- ADR 0033, the sibling handoff (issue #123)
// ---------------------------------------------------------------------------

// TestCrossedSiblingHandoffIncidentReplaysThroughTheSimulator drives the whole
// 2026-08-02 churn end to end.
//
// The trace is three events. Two builder jobs of one repository arrive, and
// MaxActive is one, so exactly one VM is spawned and the second job stays
// queued -- the sibling. The broker then hands that queued sibling to the VM's
// runner and returns the VM's own request to the queue, which is exactly what
// `runner_demands` recorded for `trf-xl-25a374b60f46dafe`: one request
// JobStarted on the runner, its sibling still JobAvailable. The sibling is a
// long job, because the whole incident turns on work that outlives a recovery
// deadline.
//
// Before ADR 0033 this produced, deterministically:
//
//   - a binding that named a job GitHub had given away, so `JobActive` (bound
//     demand) reported idle while `RunnerActiveJob` (runner name) reported busy;
//   - a stalled-assignment drain at the assignment deadline, aborted by GitHub's
//     refusal to deregister a busy runner, then a lingering-runner drain one
//     idle-runner deadline later, aborted the same way -- the 09:44:48Z and
//     09:59:51Z operations of the incident;
//   - a released request nobody could ever spawn for, whose queue age grew for
//     as long as the fleet stayed up.
//
// After it, the binding follows GitHub, both jobs run, and the fleet settles.
func TestCrossedSiblingHandoffIncidentReplaysThroughTheSimulator(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	trace := simTrace{Seed: 20_260_802, Ticks: 200, Config: cfg.Name, Events: []simEvent{
		{Tick: 1, Kind: eventLongJob, Count: 14},
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "pull_request"},
		{Tick: 3, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "pull_request"},
		{Tick: 4, Kind: eventSiblingSubstitute},
		{Tick: 5, Kind: eventStopArrivals},
	}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("the sibling-handoff incident must no longer violate a property: %s", findings[0])
	}
	// The harness really did reach the incident state; a green run over a trace
	// that never handed a sibling over would prove nothing.
	if w.substitutions != 1 {
		t.Fatalf("the harness never reproduced the handoff: %d substitutions", w.substitutions)
	}
	// The runner that was given the sibling is never drained while it works: no
	// recovery drain is planned for it at all, so none has to be aborted.
	if len(w.drainAborts) != 0 {
		t.Fatalf("the churn is back: %v", w.drainAborts)
	}
	// Both sibling jobs ran. The released one is the whole point -- before the
	// repair it could neither be respawned nor executed.
	for _, job := range w.jobs {
		if job.status != jobDone {
			t.Fatalf("job %d never completed: status %s runner %q", job.requestID, job.status, job.runner)
		}
	}
	// jobs are recorded in arrival order, and the substitution released the first
	// one -- the request whose VM was spawned -- in favour of the queued second.
	released, sibling := w.jobs[0], w.jobs[1]
	// The released demand waited for CAPACITY and nothing else: the only builder
	// slot was held by the long sibling, and the fleet served it within a boot of
	// that slot coming free. Before the repair it waited for the whole run.
	if wait := released.startedAt.Sub(sibling.finishedAt); wait <= 0 || wait > 8*simTick {
		t.Fatalf("the released demand started %s after capacity freed, not promptly", wait)
	}
	// Its queue age is GitHub's, untouched by the rebind (ADR 0033). The
	// scheduler therefore ranks it by how long the job has really been waiting,
	// which is what keeps aging an honest starvation guard.
	if !w.queueCarried(released.requestID, released.queuedAt) {
		t.Fatal("the released demand never re-entered the plannable queue with its original queue time")
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
	final := w.observations[len(w.observations)-1]
	if final.Queued != 0 {
		t.Fatalf("the released demand never drained: %d still queued", final.Queued)
	}
}

// queueCarried reports whether any observed tick offered the scheduler this
// request with exactly the queue time GitHub gave it.
func (w *world) queueCarried(requestID int64, queuedAt time.Time) bool {
	for _, observation := range w.observations {
		for _, demand := range observation.Demands {
			if demand.Key.JobID == requestID && demand.CreatedAt.Equal(queuedAt) {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Incident 2026-08-09 -- ADR 0036, the vector one hung job held forever (#223)
// ---------------------------------------------------------------------------

// TestOccupancyBudgetReclaimsAHungBuilder drives the 2026-08-09 incident end to
// end: a job that stopped making progress -- an `if: always()` cleanup step
// waiting on `adb` -- held a builder's whole vector for seventy-three minutes
// while the next job of the same repository sat queued behind it.
//
// The trace is four literal events, and it is pinned rather than drawn from a
// seed because the shape is the point. `builder` declares MaxActive 1, so the
// second arrival is admissible only when the first instance gives its vector
// back; and the first job overruns by a whole profile budget, so nothing in the
// fleet except the occupancy reclaim can make that happen.
//
// Before the budget existed this ran forever. Every other recovery this fleet
// has is premised on the runner being IDLE and re-verifies that premise at
// execution time: the assignment deadline sees a job that started, the
// idle-runner deadline sees a job that is active, and GitHub refuses to
// deregister a runner it considers busy. A hung job satisfies none of them --
// it is genuinely executing -- so the queue behind it was unserved for as long
// as the fleet stayed up.
func TestOccupancyBudgetReclaimsAHungBuilder(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	trace := simTrace{Seed: 20_260_809, Ticks: 200, Config: cfg.Name, Events: []simEvent{
		// One whole profile budget on top of the base duration: the job will not
		// end on its own inside this run, or any run.
		{Tick: 1, Kind: eventOverrunJob, Count: 1},
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		// The work queued behind it. MaxActive 1 means it cannot start until the
		// hung builder's vector comes back.
		{Tick: 3, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 4, Kind: eventStopArrivals},
	}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("the hung-builder incident must no longer violate a property: %s", findings[0])
	}
	// The harness really did reach the incident state. A green run over a trace
	// whose job finished on its own would prove nothing at all.
	hung, queued := w.jobs[0], w.jobs[1]
	if hung.status != jobCancelled {
		t.Fatalf("the hung job was never ended by a reclaim: status %s", hung.status)
	}
	// It was the occupancy budget that ended it, and not some other recovery that
	// happened to fire -- the reclaim is only correct because its premise is the
	// hold, and every other premise is provably false here.
	reclaimed := w.occupancyReclaims()
	if len(reclaimed) != 1 {
		t.Fatalf("expected exactly one occupancy reclaim, got %v", reclaimed)
	}
	// The hold really did reach the ceiling, measured the way the harness measures
	// it: from the virtual instant the instance row began holding the vector.
	if held := hung.finishedAt.Sub(w.createdAt[reclaimed[0]]); held < simOccupancyBudget {
		t.Fatalf("%s held its vector for %s, less than the %s budget it must outlive",
			reclaimed[0], held, simOccupancyBudget)
	}
	// The whole point of taking the vector back: the queued work behind it runs.
	if queued.status != jobDone {
		t.Fatalf("the queued job behind the hung builder never ran: status %s runner %q", queued.status, queued.runner)
	}
	if wait := queued.startedAt.Sub(hung.finishedAt); wait <= 0 || wait > 12*simTick {
		t.Fatalf("the queued job started %s after the reclaim, not promptly", wait)
	}
	// And the fleet settles, which it could not do while a job nothing could end
	// held a runner GitHub still believed was working.
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
	final := w.observations[len(w.observations)-1]
	if final.Queued != 0 {
		t.Fatalf("the queue never drained: %d still queued", final.Queued)
	}
}

// occupancyReclaims names every instance a planned drain reclaimed on the
// occupancy budget's premise. It reads the scheduler's own operations, so a test
// can assert WHICH recovery acted rather than merely that the instance went away.
func (w *world) occupancyReclaims() []string {
	var reclaimed []string
	for _, observation := range w.observations {
		for _, operation := range observation.Plan.Operations {
			if operation.Kind == scheduler.OperationDrain && operation.OccupancyExceeded {
				reclaimed = append(reclaimed, operation.Instance)
			}
		}
	}
	return reclaimed
}

// ---------------------------------------------------------------------------
// Incident 2026-07-25 -- ADR 0017, the stranded residual behind a wedged drain
// ---------------------------------------------------------------------------

// TestStrandedResidualIncidentReplaysThroughTheSimulator drives the 2026-07-25
// shape end to end: a drain GitHub will not let finish holds a large vector, an
// aged head cannot fit what remains, and the residual is big enough for smaller
// work. Before ADR 0017 the fleet admitted nothing for forty-five minutes on a
// host reporting 62-77% CPU idle; property (a) is exactly that measurement.
func TestStrandedResidualIncidentReplaysThroughTheSimulator(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	trace := simTrace{Seed: 20_260_725, Ticks: 120, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 3, Kind: eventArrive, Repo: "a/repo", Profile: "xl", Event: "push"},
		{Tick: 4, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		{Tick: 6, Kind: eventArrive, Repo: "b/repo", Profile: "medium", Event: "pull_request"},
		{Tick: 8, Kind: eventArrive, Repo: "c/repo", Profile: "small", Event: "push"},
		// GitHub refuses to deregister a runner it has brokered another job to, so
		// the drain sits in draining for twenty virtual minutes holding its vector.
		{Tick: 20, Kind: eventWedgedDrain, Count: 40},
		{Tick: 24, Kind: eventArrive, Repo: "c/repo", Profile: "medium", Event: "push"},
		{Tick: 30, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "push"},
		{Tick: 60, Kind: eventStopArrivals},
	}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("the stranded-residual incident must no longer violate a property: %s", findings[0])
	}
	if !w.wedgedADrain() {
		t.Fatal("the harness never reproduced the incident: no drain was ever held open")
	}
	if admissions := w.admissionsAfter(20); admissions == 0 {
		t.Fatal("no work was admitted while a drain was wedged: the 2026-07-25 wedge is back")
	}
}

// wedgedADrain reports whether any observed tick carried an instance held in the
// draining state, which is the incident's defining condition.
func (w *world) wedgedADrain() bool {
	for _, observation := range w.observations {
		for _, instance := range observation.Instances {
			if instance.State == domain.InstanceDraining {
				return true
			}
		}
	}
	return false
}

// admissionsAfter counts spawns planned from the given tick onward.
func (w *world) admissionsAfter(tick int) int {
	admissions := 0
	for _, observation := range w.observations {
		if observation.Tick >= tick {
			admissions += len(observation.spawns())
		}
	}
	return admissions
}

// ---------------------------------------------------------------------------
// Incident 2026-08-10 -- ADR 0039, the drain that could not stop its guest
// ---------------------------------------------------------------------------

// unstoppableGuestTrace is the 2026-08-10 mac studio incident (issue #233): a
// builder whose job finishes normally, a guest that then refuses to power itself
// down, and work queued behind the vector it is holding. MaxActive 1 on the
// builder profile means the queued job cannot start until that vector comes
// back, which is what made twelve jobs wait ninety minutes for a job that took
// two.
func unstoppableGuestTrace(cfg worldConfig, level int) simTrace {
	return simTrace{Seed: 20_260_810, Ticks: 120, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 3, Kind: eventUnstoppableGuest, Count: level},
		{Tick: 4, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 5, Kind: eventStopArrivals},
	}}
}

// TestUnstoppableGuestStillReleasesItsVector proves the ladder ends the hold for
// both kinds of stubborn guest: one that yields to a forced power-off, and one
// that has to be removed outright.
func TestUnstoppableGuestStillReleasesItsVector(t *testing.T) {
	t.Parallel()
	for name, level := range map[string]int{"yields to a forced stop": 1, "yields only to removal": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := defaultWorld()
			w := newWorld(t, cfg, unstoppableGuestTrace(cfg, level))
			defer w.close()
			if findings := w.run(); len(findings) > 0 {
				t.Fatalf("the unstoppable-guest incident must no longer violate a property: %s", findings[0])
			}
			// The harness really did reach the incident state. A green run over a
			// trace whose guest stopped politely would prove nothing at all.
			escalated := ""
			for id, attempts := range w.stopAttempts {
				if attempts > lifecycle.GracefulStopAttempts {
					escalated = id
				}
			}
			if escalated == "" {
				t.Fatalf("no guest ever refused a graceful stop: attempts %v", w.stopAttempts)
			}
			if _, stillWedged := w.unstoppableGuest[escalated]; stillWedged {
				t.Fatalf("%s was never forced off", escalated)
			}
			// The whole point of taking the vector back: the queued work behind it
			// runs, and the fleet settles.
			if queued := w.jobs[1]; queued.status != jobDone {
				t.Fatalf("the queued job behind the wedged guest never ran: status %s", queued.status)
			}
			if live := w.liveInstanceCount(); live != 0 {
				t.Fatalf("the fleet never settled: %d live instances", live)
			}
			if final := w.observations[len(w.observations)-1]; final.Queued != 0 {
				t.Fatalf("the queue never drained: %d still queued", final.Queued)
			}
		})
	}
}

// TestARepeatedStopIsCaughtByTheReleaseBound is the negative control, and it is
// the part that makes the property worth having. With the executor asking the
// same way every time — which is what it did on 2026-08-10, 67 times over 90
// minutes — property (o) fires and names the instance, the vector, and the rung
// the ladder never left.
func TestARepeatedStopIsCaughtByTheReleaseBound(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	w := newWorld(t, cfg, unstoppableGuestTrace(cfg, 1))
	w.repeatWithoutEscalating = true
	defer w.close()
	findings := w.run()
	if len(findings) == 0 {
		t.Fatal("a stop that never escalates held a whole vector and no property noticed")
	}
	if findings[0].Kind != findingHeldTeardown {
		t.Fatalf("first finding = %s, want the teardown release bound", findings[0])
	}
	for _, want := range []string{"after its runner was deregistered", "release bound", "deregistering",
		"CPU:6", "trf-builder-"} {
		if !strings.Contains(findings[0].Detail, want) {
			t.Fatalf("finding does not name %q:\n%s", want, findings[0].Detail)
		}
	}
}

// silentGuestTrace is the 2026-08-16 incident (issue #236): a builder whose job
// is running normally, a guest kernel that then stops executing, and work queued
// behind the vector it is holding. MaxActive 1 on the builder profile means the
// queued job cannot start until that vector comes back — which on the real fleet
// took sixteen to eighteen minutes, and only because GitHub gave up.
func silentGuestTrace(cfg worldConfig) simTrace {
	return simTrace{Seed: 20_260_816, Ticks: 120, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		// Late enough that the instance has reached Running and its job has started,
		// which is the state every one of the eight production deaths was in.
		{Tick: 12, Kind: eventSilentGuest, Count: 1},
		{Tick: 13, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 14, Kind: eventStopArrivals},
	}}
}

// TestASilentGuestReleasesItsVectorWithoutWaitingForGitHub is the incident with
// the mechanism in place. Nothing GitHub does is part of this: the harness's
// broker goes on calling the job in_progress forever, exactly as the real one did
// for sixteen to eighteen minutes, and the vector comes back anyway.
func TestASilentGuestReleasesItsVectorWithoutWaitingForGitHub(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	cfg.GuestDeathReleaseTicks = simGuestDeathRelease
	w := newWorld(t, cfg, silentGuestTrace(cfg))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("the silent-guest incident must no longer violate a property: %s", findings[0])
	}
	// The harness really did reach the incident state. A green run over a trace
	// whose guest kept answering would prove nothing at all.
	if len(w.guestDiedAt) != 1 {
		t.Fatalf("no guest ever stopped executing: %v", w.guestDiedAt)
	}
	dead, queued := w.jobs[0], w.jobs[1]
	if dead.status != jobCancelled {
		t.Fatalf("the job on the dead guest was never ended by a reclaim: status %s", dead.status)
	}
	// It was the guest-liveness verdict that ended it, and not some other recovery
	// that happened to fire. Every other premise is provably false here: GitHub
	// calls the runner busy, the bound demand carries a started job, and the hold
	// is nowhere near the occupancy ceiling.
	reclaimed := w.guestDeathReclaims()
	if len(reclaimed) != 1 {
		t.Fatalf("expected exactly one guest-death reclaim, got %v", reclaimed)
	}
	if len(w.occupancyReclaims()) != 0 {
		t.Fatalf("the occupancy budget must not have been what acted: %v", w.occupancyReclaims())
	}
	// And it happened on the fleet's own bound rather than on GitHub's. Sixteen
	// minutes is thirty-two ticks; this must be a small multiple of the probe
	// window, not a small multiple of the grace timer.
	held := 0
	for id, diedAt := range w.guestDiedAt {
		if id == reclaimed[0] {
			held = w.releaseTick(id, diedAt) - diedAt
		}
	}
	if held <= 0 || held > cfg.GuestDeathReleaseTicks {
		t.Fatalf("%s held its vector for %d ticks after its guest died, outside the %d-tick bound",
			reclaimed[0], held, cfg.GuestDeathReleaseTicks)
	}
	// The whole point of taking the vector back: the queued work behind it runs,
	// and the fleet settles.
	if queued.status != jobDone {
		t.Fatalf("the queued job behind the dead guest never ran: status %s", queued.status)
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
	if final := w.observations[len(w.observations)-1]; final.Queued != 0 {
		t.Fatalf("the queue never drained: %d still queued", final.Queued)
	}
}

// TestADeadGuestNobodyProbesIsCaughtByTheReleaseBound is the negative control,
// and it is the part that makes the property worth having. With the bound
// unconfigured — which is the fleet of every day up to 2026-08-16 — nothing in
// the control plane can express the condition, and property (p) fires.
func TestADeadGuestNobodyProbesIsCaughtByTheReleaseBound(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	cfg.GuestDeathReleaseTicks = simGuestDeathRelease
	cfg.Scheduler.GuestLiveness = domain.GuestLivenessPolicy{}
	w := newWorld(t, cfg, silentGuestTrace(cfg))
	defer w.close()
	findings := w.run()
	if len(findings) == 0 {
		t.Fatal("a guest that stopped executing held a whole vector and no property noticed")
	}
	if findings[0].Kind != findingDeadGuestHold {
		t.Fatalf("first finding = %s, want the dead-guest release bound", findings[0])
	}
	for _, want := range []string{"after its guest stopped executing", "release bound", "running",
		"CPU:6", "trf-builder-"} {
		if !strings.Contains(findings[0].Detail, want) {
			t.Fatalf("finding does not name %q:\n%s", want, findings[0].Detail)
		}
	}
}

// TestANodeThatCannotProbeStillGetsADeadGuestBack is a Tart node since ADR 0111.
// No probe is safe there, so a dead guest is noticed later than above. It must
// still not hold its vector forever: here GitHub never fails the job, and the
// occupancy budget alone ends the hold.
func TestANodeThatCannotProbeStillGetsADeadGuestBack(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	trace := silentGuestTrace(cfg)
	trace.Ticks = 240
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("a dead guest nobody can probe must violate nothing else: %s", findings[0])
	}
	if len(w.guestDiedAt) != 1 || len(w.guestDeathReclaims()) != 0 || len(w.occupancyReclaims()) != 1 {
		t.Fatalf("died=%v liveness=%v occupancy=%v, want the occupancy budget to end one dead guest",
			w.guestDiedAt, w.guestDeathReclaims(), w.occupancyReclaims())
	}
	if queued, live := w.jobs[1], w.liveInstanceCount(); queued.status != jobDone || live != 0 {
		t.Fatalf("the queued job is %s with %d live instances, want it done and the fleet settled", queued.status, live)
	}
}

// TestASaturatedButAliveGuestIsNeverReclaimed is the false-positive control, and
// it is the risk the whole mechanism carries. A guest doing so much legitimate
// work that its probe cannot complete must finish its job untouched, however
// many probes go unanswered and however long that lasts.
func TestASaturatedButAliveGuestIsNeverReclaimed(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	cfg.GuestDeathReleaseTicks = simGuestDeathRelease
	trace := simTrace{Seed: 20_260_817, Ticks: 200, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		// A long, legitimate suite on a guest too busy to answer a probe: the exact
		// pair of facts that would be indistinguishable from death to any mechanism
		// that treated an unanswered probe as a refusal.
		{Tick: 3, Kind: eventLongJob, Count: 6},
		{Tick: 12, Kind: eventSaturatedGuest, Count: 1},
		{Tick: 13, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 14, Kind: eventStopArrivals},
	}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("a saturated guest must violate nothing: %s", findings[0])
	}
	if len(w.saturatedGuest) != 1 {
		t.Fatalf("no guest was ever saturated: %v", w.saturatedGuest)
	}
	if reclaimed := w.guestDeathReclaims(); len(reclaimed) != 0 {
		t.Fatalf("a guest that was merely busy was reclaimed as dead: %v", reclaimed)
	}
	for index, job := range w.jobs {
		if job.status != jobDone {
			t.Fatalf("job %d on a live guest did not complete: status %s", index, job.status)
		}
	}
}

// wedgedSilentGuestTrace is the 2026-08-17 nightly counterexample, and it is
// silentGuestTrace plus one fact: the reclaim drain is WEDGED at its deregister
// step for two ticks.
//
// That single extra tick is the entire trigger. The guest-liveness reclaim stops
// the guest BEFORE it deregisters (ADR 0040), so the moment the stop lands the
// instance is Draining with a powered-off VM — which is exactly the pair of facts
// domain.ConsumesHostResources reads as "this one has given its vector back". The
// scheduler is then free to spawn against the capacity, and does. A wedge holds
// the drain in Draining across the next tick, so the phase branch is re-entered
// with the guest already off, and whatever it decides there decides the fate of a
// vector that has already been lent to somebody else.
//
// The nightly found this three times over on three different arms (TestSimFuzz
// seed 96 at tick 190, TestSimFuzzBudgetedHost seed 33 at tick 260,
// TestSimFuzzTieredPriority seed 499 at tick 136), each time as a conservation
// violation four ticks after a silent_guest event. This is that shape, minimized.
func wedgedSilentGuestTrace(cfg worldConfig) simTrace {
	return simTrace{Seed: 20_260_817, Ticks: 120, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 12, Kind: eventSilentGuest, Count: 1},
		// Armed on the tick the reclaim's drain operation is claimed, so the wedge
		// lands on the guest-liveness drain itself rather than on a later one.
		{Tick: 13, Kind: eventWedgedDrain, Count: 2},
		{Tick: 14, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		{Tick: 15, Kind: eventStopArrivals},
	}}
}

// TestAStoppedGuestIsNeverProbedBackToLife pins the defect the 2026-08-17 nightly
// found: a guest-liveness reclaim that has already powered its guest off must not
// then abort, because its vector is no longer its own to take back.
//
// The mechanism is a disagreement about what a powered-off guest answers. The
// production probe runs `exec <instance> true` and classifies an immediate
// failure as Refused (daemon.execGuestProbe) — a VM that is not running executes
// nothing, so the premise of the reclaim is if anything MORE established after
// the stop than before it. The production executor is built on that: the only
// abort in the guest-unresponsive phase sits ahead of the stop, and the one abort
// that could follow a stop is explicitly withheld from this phase
// (lifecycle.stopsItsGuestFirst). Nothing in the fleet can return a
// stopped-guest instance to Running.
//
// The harness could, and did. It answered the probe from the silent-guest flag
// alone, and the reclaim's own stop CLEARS that flag — so one tick after the stop
// the guest read as alive, the drain aborted, and the instance came back to
// Running holding a full vector the scheduler had already committed to a
// replacement.
//
// That is a WORLD-MODEL defect, not an oracle defect and not a fleet defect, and
// the difference is worth being exact about. Property (g) was right about every
// tick it judged: two instances really were holding the vector at once, and it
// reported the sum it was given. The world it was given is what could not happen.
// So this test asserts the world rather than the property — the fleet settles,
// and no drain aborts — because a test that had relaxed the property instead
// would have deleted a correct oracle and kept the fiction.
func TestAStoppedGuestIsNeverProbedBackToLife(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	cfg.GuestDeathReleaseTicks = simGuestDeathRelease
	w := newWorld(t, cfg, wedgedSilentGuestTrace(cfg))
	defer w.close()
	findings := w.run()
	if len(findings) > 0 {
		t.Fatalf("a wedged guest-death reclaim must violate nothing: %s", findings[0])
	}
	// The trace really did reach the incident state: a guest died, its reclaim was
	// planned, and the drain really was held across a tick after its stop. A green
	// run over a trace that never wedged anything would prove nothing.
	if len(w.guestDiedAt) != 1 {
		t.Fatalf("no guest ever stopped executing: %v", w.guestDiedAt)
	}
	reclaimed := w.guestDeathReclaims()
	if len(reclaimed) != 1 {
		t.Fatalf("expected exactly one guest-death reclaim, got %v", reclaimed)
	}
	if w.wedgedDrain[reclaimed[0]] == 0 && len(w.wedgedDrain) == 0 {
		t.Fatalf("the reclaim drain was never wedged, so the defect's trigger never fired: %v", w.wedgedDrain)
	}
	// The heart of it. A stopped guest cannot answer a probe, so this drain has
	// nothing left that could disprove its premise and must never abort.
	if aborts := w.drainAborts[reclaimed[0]]; aborts != 0 {
		t.Fatalf("the reclaim of %s aborted %d times after powering its own guest off; "+
			"a stopped guest must never read as alive", reclaimed[0], aborts)
	}
	// And the vector really came back rather than being re-taken by the corpse.
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// guestDeathReclaims names every instance a planned drain reclaimed on the
// guest-liveness premise. It reads the scheduler's own operations, so a test can
// assert WHICH recovery acted rather than merely that the instance went away.
// stoppedPowerReclaims names every instance the scheduler planned a STOPPED
// recovery drain for, which is ADR 0042's "row with no flag set": a recovery
// whose only possible premise is `Power == InstancePowerStopped`.
func (w *world) stoppedPowerReclaims() []string {
	var reclaimed []string
	for _, observation := range w.observations {
		for _, operation := range observation.Plan.Operations {
			if operation.Kind != scheduler.OperationDrain || !operation.Recovery {
				continue
			}
			if operation.ConfirmedInactive || operation.StalledAssignment || operation.LingeringRunner ||
				operation.GuestUnresponsive || operation.OccupancyExceeded || operation.ProvisionStalled {
				continue
			}
			reclaimed = append(reclaimed, operation.Instance)
		}
	}
	return reclaimed
}

func (w *world) guestDeathReclaims() []string {
	var reclaimed []string
	for _, observation := range w.observations {
		for _, operation := range observation.Plan.Operations {
			if operation.Kind == scheduler.OperationDrain && operation.GuestUnresponsive {
				reclaimed = append(reclaimed, operation.Instance)
			}
		}
	}
	return reclaimed
}

// releaseTick is the first tick after `from` at which an instance stopped
// consuming host resources, which is when the vector actually came back.
func (w *world) releaseTick(id string, from int) int {
	for _, observation := range w.observations {
		if !observation.InstancesUsable || observation.Tick <= from {
			continue
		}
		held := false
		for _, instance := range observation.Instances {
			if instance.ID == id && instance.ConsumesHostResources() {
				held = true
			}
		}
		if !held {
			return observation.Tick
		}
	}
	return 0
}

// retakenVectors names every instance that stopped charging the host and then
// charged it again.
//
// It states issue #247 directly, and more sharply than the conservation oracle
// can. Property (g) reports the moment a total exceeds a ceiling, which is one
// tick of one consequence; this reports the CAUSE, whatever the totals happened
// to be. The scheduler commits freed capacity on the tick it sees it, so a vector
// that comes back is one the host is now holding twice — and the fleet has no
// mechanism for un-admitting the replacement it lent it to.
func (w *world) retakenVectors() []string {
	released := map[string]bool{}
	var retaken []string
	for _, observation := range w.observations {
		if !observation.InstancesUsable {
			// An unreadable inventory is not a released vector and not a held one.
			continue
		}
		for _, instance := range observation.Instances {
			switch {
			case !instance.ConsumesHostResources():
				released[instance.ID] = true
			case released[instance.ID]:
				retaken = append(retaken, instance.ID)
				released[instance.ID] = false
			}
		}
	}
	return retaken
}

// misreportedTeardownTrace is issue #247's nightly counterexample
// (geekom-linux-amd64 seed 8, tick 36) reduced to the two instances and the one
// vector it is about.
//
// The budgeted world is what makes the vector indivisible: one maestro is exactly
// the 4-vCPU ceiling, so a second can never coexist with it however idle the
// machine is and however much work is queued. The sibling arriving at tick 10
// waits for precisely the vector the first one holds.
//
// The lie lands on the tick the first job ends, which is the state the nightly
// reached: the instance is tearing down for a reason entirely its own — its work
// is finished — and the enumeration says its VM is already off. ADR 0042 exempted
// exactly that pair from corroboration, reasoning that a teardown the fleet
// itself decided corroborates a stopped reading. It does not. Deciding to drain
// is not powering anything off, and three ticks later the enumeration tells the
// truth again while the instance is still tearing down.
func misreportedTeardownTrace(cfg worldConfig) simTrace {
	return simTrace{Seed: 20_260_818, Ticks: 60, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "maestro", Event: "push"},
		{Tick: 10, Kind: eventArrive, Repo: "b/repo", Profile: "maestro", Event: "push"},
		{Tick: 11, Kind: eventStopArrivals},
		// Three readings: long enough for the release to be seen and the replacement
		// admitted, short enough that the enumeration corrects itself while the
		// instance that released it is still there to take it back.
		{Tick: 12, Kind: eventMisreportedPower, Count: 3},
	}}
}

// TestATearingDownInstanceDoesNotLendAVectorItStillHolds pins the defect: a
// vector released on a reading nobody acted on is lent to a replacement, and the
// reading is then retracted by the next enumeration.
//
// Before the fix this is a conservation violation two ticks after the lie: eight
// CPU held against a four-CPU budget, by one instance that is still tearing down
// with its guest executing and one that was admitted into the capacity it was
// believed to have released.
func TestATearingDownInstanceDoesNotLendAVectorItStillHolds(t *testing.T) {
	t.Parallel()
	cfg := budgetedWorld()
	w := newWorld(t, cfg, misreportedTeardownTrace(cfg))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("a misreported teardown must violate nothing: %s", findings[0])
	}
	// The harness really did lie about a VM that was really running. A green run
	// over a trace that misreported nothing would prove nothing at all.
	if len(w.powerMisreport) != 1 {
		t.Fatalf("no instance was ever misreported: %v", w.powerMisreport)
	}
	// The heart of it: nothing gave a vector back and then took it again.
	if retaken := w.retakenVectors(); len(retaken) > 0 {
		t.Fatalf("%v took back a vector the scheduler was already free to commit; "+
			"a release the fleet cannot honour is not a release", retaken)
	}
	// And the queued work behind it still ran, which is what the release was for.
	for index, job := range w.jobs {
		if job.status != jobDone {
			t.Fatalf("job %d did not complete: status %s", index, job.status)
		}
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// abortedRecoveryTrace is issue #247's other path to the same defect, and it is
// the one the issue states: the misreport is corroborated while the instance is
// RUNNING, so the fleet plans the destructive recovery ADR 0042 bounds, stops
// charging the host the moment that drain starts, admits a replacement into the
// capacity — and then the drain's own re-read of the power at the moment of
// acting finds the VM running and aborts back to Running (ADR 0033), holding a
// vector that is no longer its to hold.
//
// The wedge makes the window observable rather than creating it. This harness
// drives one lifecycle edge per tick, so an unwedged drain is claimed and aborted
// on the tick it is planned; production's window is the operation's own latency,
// which the 2026-08-18 incident measured at about two seconds, eighty-six times.
func abortedRecoveryTrace(cfg worldConfig) simTrace {
	// The horizon is longer than the other traces here because the long job is: the
	// sibling that waits for its vector cannot start until it ends, and a trace that
	// stopped before the queue drained would prove nothing about the queue.
	return simTrace{Seed: 20_260_818, Ticks: 100, Config: cfg.Name, Events: []simEvent{
		// The job has to outlive the recovery it triggers. Without this the drain the
		// fleet plans is the ordinary one for a finished job, which disproves nothing
		// and never aborts.
		{Tick: 1, Kind: eventLongJob, Count: 6},
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "maestro", Event: "push"},
		{Tick: 10, Kind: eventArrive, Repo: "b/repo", Profile: "maestro", Event: "push"},
		{Tick: 11, Kind: eventStopArrivals},
		// Ten readings: past the corroboration bound, and still lying when the drain
		// aborts, so it is the ABORT that takes the vector back rather than the
		// enumeration correcting itself. That is the mechanism issue #247 states.
		{Tick: 12, Kind: eventMisreportedPower, Count: 10},
		{Tick: 12, Kind: eventWedgedDrain, Count: 3},
	}}
}

// TestAnAbortedRecoveryNeverLentItsVector is the same rule judged on the path the
// issue describes: the release and the admission must not straddle the window in
// which the drain can still disprove its own premise.
func TestAnAbortedRecoveryNeverLentItsVector(t *testing.T) {
	t.Parallel()
	cfg := budgetedWorld()
	w := newWorld(t, cfg, abortedRecoveryTrace(cfg))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("an aborted recovery must violate nothing: %s", findings[0])
	}
	if len(w.powerMisreport) != 1 {
		t.Fatalf("no instance was ever misreported: %v", w.powerMisreport)
	}
	// The trace really reached the incident state. A corroborated misreport really
	// did plan a destructive recovery, and that drain really did disprove its own
	// premise at the moment of acting — which is the whole window under test.
	for id := range w.powerMisreport {
		if aborts := w.drainAborts[id]; aborts != 1 {
			t.Fatalf("%s had %d aborted recovery drains, want exactly the one this "+
				"trace is about: %v", id, aborts, w.drainAborts)
		}
	}
	if retaken := w.retakenVectors(); len(retaken) > 0 {
		t.Fatalf("%v took back a vector released by a drain that then aborted; "+
			"the release and the abort must not straddle the same window", retaken)
	}
	for index, job := range w.jobs {
		if job.status != jobDone {
			t.Fatalf("job %d did not complete: status %s", index, job.status)
		}
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// misreportedPowerTrace is the 2026-08-18 incident (issue #246): a job running
// normally, and an enumeration that says its VM is powered off while it runs.
//
// Nothing about the machine is wrong. `tart` reports a VM whose configuration it
// cannot open as `"Running": false` — its running() swallows the error — so a
// transient failure that says nothing about the guest arrives at the fleet as a
// confident claim that the guest is gone. On the real fleet that claim planned a
// destructive drain, the drain's own re-read of the same source contradicted it
// and aborted, and the pair repeated eighty-six times in nine minutes.
//
// The count is the longest misreport the generator can draw (faultThisTick draws
// 1..6), so the pinned trace is the worst case the sweep also covers.
func misreportedPowerTrace(cfg worldConfig, count int) simTrace {
	return simTrace{Seed: 20_260_818, Ticks: 120, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		// Late enough that the instance has reached Running and its job has started,
		// which is the state both production storms were in.
		{Tick: 12, Kind: eventMisreportedPower, Count: count},
		{Tick: 13, Kind: eventStopArrivals},
	}}
}

// TestAMisreportedPowerReadingDoesNotPlanAKill is the incident with the bound in
// place. A misreport shorter than the corroboration window is not a premise at
// all: nothing is planned, nothing is aborted, and the job the fleet would have
// ended runs to completion.
func TestAMisreportedPowerReadingDoesNotPlanAKill(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	w := newWorld(t, cfg, misreportedPowerTrace(cfg, 2))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("a misreported power reading must violate nothing: %s", findings[0])
	}
	// The harness really did lie about a running VM. A green run over a trace that
	// misreported nothing would prove nothing at all.
	if len(w.powerMisreport) != 1 {
		t.Fatalf("no instance was ever misreported: %v", w.powerMisreport)
	}
	for id := range w.powerMisreport {
		if !w.vms[id] && w.liveInstanceCount() > 0 {
			t.Fatalf("%s was genuinely powered off; the fault must corrupt the reading, not the machine", id)
		}
		if aborts := w.drainAborts[id]; aborts != 0 {
			t.Fatalf("%s had %d recovery drains planned and aborted; a reading held for less "+
				"than the corroboration window must plan none", id, aborts)
		}
	}
	if w.jobs[0].status != jobDone {
		t.Fatalf("the job on the misreported instance did not complete: status %s", w.jobs[0].status)
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// TestARetractedPowerPremiseDoesNotRefire is the damping half. A misreport long
// enough to satisfy the bound gets exactly one drain — and that drain's abort is
// the fleet disproving its own premise, after which the same reading may not act
// again until it has held for eight times as long.
//
// Without that, the run refills in three readings and the identical operation is
// re-derived immediately, which is the storm: eighty-six drains over nine minutes
// at a five-second poll.
func TestARetractedPowerPremiseDoesNotRefire(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	w := newWorld(t, cfg, misreportedPowerTrace(cfg, 6))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("a corroborated misreport must still violate nothing: %s", findings[0])
	}
	if len(w.powerMisreport) != 1 {
		t.Fatalf("no instance was ever misreported: %v", w.powerMisreport)
	}
	for id := range w.powerMisreport {
		// Property (i) bounds this at DrainChurnN, and asserting it here as well is
		// deliberate: the property judges every instance in every trace, and this
		// names the one the incident is about.
		if aborts := w.drainAborts[id]; aborts > cfg.DrainChurnN {
			t.Fatalf("%s had %d recovery drains aborted, above the %d-abort bound; "+
				"a disproven premise re-fired", id, aborts, cfg.DrainChurnN)
		}
	}
	// The runner survived its own reclaim being planned, which is what the abort
	// has always guaranteed. The bound is about not planning it eighty-six times.
	if w.jobs[0].status != jobDone {
		t.Fatalf("the job on the misreported instance did not complete: status %s", w.jobs[0].status)
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// unreadablePowerTrace is the 2026-08-18 and 2026-08-19 incidents (issue #252),
// and it differs from misreportedPowerTrace in exactly one way: the backend does
// not claim the VM is off, it cannot tell.
//
// That is the fact the fleet lost. `tart` 2.32.1 renders both as `"Running":
// false` — running() swallows every failure to open the VM's config.json — so an
// unavailable observation reached the scheduler as a corroborated claim that the
// machine was powered off, and stayed that way for eight and nine minutes while
// the nightly sweep ran on it. Thirty destructive recovery drains were planned
// against a live runner on the second night, and eighty-six on the first.
//
// The trace carries no count. The production condition had no duration: seventy
// nine consecutive readings, not one of them cleared by a contrary reading, which
// is why ADR 0042's corroboration window — any corroboration window — cannot be
// the answer. A premise that is wrong for longer than the bound is believed.
func unreadablePowerTrace(cfg worldConfig) simTrace {
	return simTrace{Seed: 20_260_819, Ticks: 200, Config: cfg.Name, Events: []simEvent{
		{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "builder", Event: "push"},
		// A long, legitimate suite — the nightly sweep is a thirty-six minute job,
		// and the reading went unreadable a hundred seconds into its race-detector
		// arm. The length is not decoration: an instance that finishes before the
		// corroboration bound is met can never reach the gate this test is about,
		// and a trace that cannot reach the gate is green for the wrong reason.
		{Tick: 3, Kind: eventLongJob, Count: 6},
		// Late enough that the instance has reached Running and its job has started,
		// which is the state both production incidents were in.
		{Tick: 12, Kind: eventUnreadablePower},
		{Tick: 13, Kind: eventStopArrivals},
	}}
}

// TestAnUnreadablePowerStateNeverPlansAKill is the property: no instance is
// reclaimed on a premise the fleet never established.
//
// It is deliberately stated over the PLAN rather than over the abort, because the
// abort is what the production evidence shows cannot be relied on. The drain's
// act-time re-verification reads the same enumeration the plan read, so when that
// enumeration cannot answer, both readings agree and the guard passes: on
// 2026-08-19 all thirty attempts reached the deregistration call, and the only
// thing that stopped them was GitHub refusing to remove a runner executing a job.
// A test that asserted "the drain aborted" would have been green through the
// whole incident.
func TestAnUnreadablePowerStateNeverPlansAKill(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	w := newWorld(t, cfg, unreadablePowerTrace(cfg))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("an unreadable power state must violate nothing: %s", findings[0])
	}
	// The harness really did make one VM unreadable, and really did leave it
	// running. A green run over a world that read every VM fine proves nothing.
	if len(w.powerUnreadable) != 1 {
		t.Fatalf("no instance's power was ever unreadable: %v", w.powerUnreadable)
	}
	// The premise really did become actionable, or this trace proves nothing: the
	// run of hostile readings has to outlast ADR 0042's bound while the instance
	// is still Running, which is what the long job above buys.
	if readings := w.longestUnreadableRun(); readings < 4 {
		t.Fatalf("the unreadable reading was only observed %d times on a live instance; "+
			"the corroboration bound was never reachable and this trace proves nothing", readings)
	}
	for id := range w.powerUnreadable {
		if !w.vms[id] && w.liveInstanceCount() > 0 {
			t.Fatalf("%s was genuinely powered off; the fault must corrupt the reading, not the machine", id)
		}
		for _, reclaimed := range w.stoppedPowerReclaims() {
			if reclaimed == id {
				t.Fatalf("%s was planned for a destructive recovery on a power state the backend "+
					"could not read; absence of evidence is not evidence of absence", id)
			}
		}
		if aborts := w.drainAborts[id]; aborts != 0 {
			t.Fatalf("%s had %d drains aborted; nothing should have been planned to abort", id, aborts)
		}
	}
	// The job the fleet would have ended runs to completion, which is the whole of
	// what two nightlies lost.
	if w.jobs[0].status != jobDone {
		t.Fatalf("the job on the unreadable instance did not complete: status %s", w.jobs[0].status)
	}
	if live := w.liveInstanceCount(); live != 0 {
		t.Fatalf("the fleet never settled: %d live instances", live)
	}
}

// longestUnreadableRun counts how many ticks an instance whose power the backend
// could not read was observed live. It is the trace's own proof that the state
// under test was reached and held — the production run reached seventy-nine.
func (w *world) longestUnreadableRun() int {
	longest := map[string]int{}
	for _, observation := range w.observations {
		if !observation.InstancesUsable {
			continue
		}
		for _, instance := range observation.Instances {
			if _, unreadable := w.powerUnreadable[instance.ID]; unreadable && instance.Live() {
				longest[instance.ID]++
			}
		}
	}
	best := 0
	for _, count := range longest {
		best = max(best, count)
	}
	return best
}
