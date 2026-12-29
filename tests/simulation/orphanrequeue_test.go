package simulation_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type orphanBrokerRecovery struct {
	world  *world
	calls  int
	denied bool
}

func (b *orphanBrokerRecovery) RequeueOrphan(_ context.Context, job githubscaleset.WorkflowJob, excluded func(string, []string) bool, canCancel func() bool, act bool) (string, error) {
	if b.denied {
		return "permission_denied", nil
	}
	if !job.ResumeOrphan && excluded("build", []string{"large"}) {
		return "held", nil
	}
	if !act {
		return "would_requeue", nil
	}
	if !job.ResumeOrphan && !canCancel() {
		return "held", nil
	}
	b.calls++
	if b.world.arrive("a/repo", "large", "push") == nil {
		return "failed", nil
	}
	return "rerun", nil
}

// The broker's old arrival is not automatically retried at rejoin. Feed that
// missing REST job through production recovery and model rerun as a new offer.
func TestIssue526FreshAuditReoffersAllGatedArrival(t *testing.T) {
	cfg := gatedWorld()
	cfg.SiblingsFull = true
	trace := simTrace{Seed: 5201, Ticks: 40, Config: cfg.Name, Events: []simEvent{{Tick: 1, Kind: eventHostTenant, Count: gatedTenant}, {Tick: 4, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "push"}, {Tick: 20, Kind: eventHostTenant}}}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatal(findings)
	}
	if w.unassigned != 1 {
		t.Fatal(w.unassigned)
	}
	var binding app.Binding
	for _, b := range cfg.Bindings {
		if b.Profile.ID == "large" {
			binding = b
		}
	}
	job := githubscaleset.WorkflowJob{ID: 520, RunID: 520, RunAttempt: 1, Repository: githubscaleset.Repository{Owner: "a", Name: "repo"}, Name: "large", Status: "queued", Labels: binding.ScaleSetLabels, CreatedAt: simEpoch.Add(4 * simTick), QueueTimeExact: true}
	snapshot := simSnapshotView{snapshot: &simSnapshot{at: w.now, jobs: []githubscaleset.WorkflowJob{job}}}
	coordinator := app.DemandCoordinator{Store: w.store, Now: func() time.Time { return w.now }, AuditedAssignments: []app.ScaleSetAssignment{{Scope: binding.Scope, ID: binding.ScaleSetID, Labels: binding.ScaleSetLabels, UnassignedSince: w.now, Fresh: true}}}
	broker := &orphanBrokerRecovery{world: w}
	audits := 0
	recovery := app.OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, AuditMaxAge: 2 * time.Minute, Store: w.store, API: broker, RequestAudit: func(context.Context) error {
		audits++
		coordinator.AuditedAssignments[0].ObservedAt = w.now
		return nil
	}}
	if _, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, snapshot, time.Minute); err != nil {
		t.Fatal(err)
	}
	if audits != 1 || broker.calls != 0 {
		t.Fatalf("audits=%d calls=%d before fresh reconcile", audits, broker.calls)
	}
	if _, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, snapshot, time.Minute); err != nil {
		t.Fatal(err)
	}
	if broker.calls != 1 || len(w.jobs) != 1 {
		t.Fatalf("calls=%d jobs=%d", broker.calls, len(w.jobs))
	}
	for range 20 {
		w.tick++
		w.now = simEpoch.Add(time.Duration(w.tick) * simTick)
		w.advancePhysics()
		w.produceMessages()
		w.deliverMessages()
		w.deliverSnapshots()
		observation := w.reconcile()
		w.executeOperations()
		if w.check(observation) {
			t.Fatal(w.findings)
		}
	}
	if w.jobs[0].startedAt.IsZero() {
		t.Fatal("rerun offer never started")
	}
}

// A cancelled run disappears from REST queued inventory. Recovery must still
// generate a fresh offer from its durable reservation after a process restart.
func TestOrphanCancelledReservationReoffersWithoutInventory(t *testing.T) {
	cfg := gatedWorld()
	w := newWorld(t, cfg, simTrace{Seed: 5202, Ticks: 1, Config: cfg.Name})
	defer w.close()
	var binding app.Binding
	for _, b := range cfg.Bindings {
		if b.Profile.ID == "large" {
			binding = b
		}
	}
	r := operations.OrphanRequeue{Scope: binding.Scope, Repository: "a/repo", RunID: 521, RunAttempt: 1, At: w.now.Add(-time.Hour), Outcome: "cancelled_not_rerun"}
	ok, err := w.store.ClaimOrphanRequeue(w.ctx, r, 30*time.Minute, 3)
	if err != nil || !ok {
		t.Fatalf("claim=%v %v", ok, err)
	}
	if err := w.store.FinishOrphanRequeue(w.ctx, r); err != nil {
		t.Fatal(err)
	}
	broker := &orphanBrokerRecovery{world: w}
	recovery := app.OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: w.store, API: broker}
	if _, err := recovery.Reconcile(w.ctx, app.DemandCoordinator{Now: func() time.Time { return w.now }}, []app.Binding{binding}, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if broker.calls != 1 || len(w.jobs) != 1 {
		t.Fatalf("calls=%d jobs=%d", broker.calls, len(w.jobs))
	}
}

func TestOrphanDeniedResumePausesScopeThenReoffersWithoutInventory(t *testing.T) {
	cfg := gatedWorld()
	w := newWorld(t, cfg, simTrace{Seed: 5202, Ticks: 1, Config: cfg.Name})
	defer w.close()
	var binding app.Binding
	for _, b := range cfg.Bindings {
		if b.Profile.ID == "large" {
			binding = b
		}
	}
	r := operations.OrphanRequeue{Scope: binding.Scope, Repository: "a/repo", RunID: 521, RunAttempt: 1, At: w.now.Add(-time.Hour), Outcome: "cancelled_not_rerun"}
	ok, err := w.store.ClaimOrphanRequeue(w.ctx, r, 30*time.Minute, 3)
	if err != nil || !ok {
		t.Fatalf("claim=%v %v", ok, err)
	}
	if err := w.store.FinishOrphanRequeue(w.ctx, r); err != nil {
		t.Fatal(err)
	}
	broker := &orphanBrokerRecovery{world: w, denied: true}
	recovery := app.OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: w.store, API: broker}
	if _, err := recovery.Reconcile(w.ctx, app.DemandCoordinator{Now: func() time.Time { return w.now }}, []app.Binding{binding}, nil, time.Minute); err != nil {
		t.Fatal(err)
	}

	rows, err := w.store.RecentOrphanRequeues(w.ctx, binding.Scope)
	if err != nil {
		t.Fatal(err)
	}
	denied, unfinished := false, false
	for _, row := range rows {
		denied = denied || row.Outcome == "permission_denied"
		unfinished = unfinished || row.Outcome == "cancelled_not_rerun"
		if row.Outcome == "rerun" {
			t.Fatal("denied resume counted as rerun")
		}
	}
	if !denied || !unfinished {
		t.Fatalf("denied=%v unfinished=%v history=%v", denied, unfinished, rows)
	}
	// A new coordinator/recovery reads only durable state, as after restart.
	broker.denied = false
	recovery = app.OrphanRecovery{Config: config.OrphanRequeue{Mode: "act", Exclusions: []config.OrphanExclusion{{Workflow: "*"}}}, Store: w.store, API: broker}
	for _, elapsed := range []time.Duration{30 * time.Minute, time.Hour - time.Nanosecond, time.Hour} {
		now := w.now.Add(elapsed)
		coordinator := app.DemandCoordinator{Now: func() time.Time { return now }}
		if _, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
		want := 0
		if elapsed == time.Hour {
			want = 1
		}
		if broker.calls != want || len(w.jobs) != want {
			t.Fatalf("at %s calls=%d jobs=%d want=%d", elapsed, broker.calls, len(w.jobs), want)
		}
		// Fresh candidate claims in the same scope must also respect the pause.
		other := operations.OrphanRequeue{Scope: binding.Scope, Repository: "a/repo", RunID: 999, At: now}
		if elapsed < time.Hour {
			if ok, err := w.store.ClaimOrphanRequeue(w.ctx, other, time.Minute, 3); err != nil || ok {
				t.Fatalf("scope not paused: %v %v", ok, err)
			}
		}
	}
}

// Issue #520: when an all-gated outage outlasts the orphan threshold (15m),
// cancelling and rerunning while the local node is still gated (or inside ADR
// 0096's reopen window) re-orphans attempt 2 and attempt 3 into zero capacity.
// Once the node reopens, run_attempt >= 3 / lifetime cap permanently strands
// the job even with orphanRequeue.mode=act.
func TestIssue520OrphanRecoveryWaitsForOpenGateInsteadOfStranding(t *testing.T) {
	cfg := gatedWorld()
	cfg.SiblingsFull = true
	cfg.AdmissionReopen = 2 * time.Minute
	trace := simTrace{
		Seed:   5203,
		Ticks:  140,
		Config: cfg.Name,
		Events: []simEvent{
			{Tick: 1, Kind: eventHostTenant, Count: gatedTenant},
			{Tick: 4, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "push"},
			{Tick: 100, Kind: eventHostTenant}, // reopens at 50m; AdmissionReopen completes at 52m
		},
	}
	w := newWorld(t, cfg, trace)
	defer w.close()
	var binding app.Binding
	var bindingIndex int
	for i, b := range cfg.Bindings {
		if b.Profile.ID == "large" {
			binding = b
			bindingIndex = i
		}
	}
	// Track the single unassigned REST job as GitHub sees it across reruns.
	orphanJob := githubscaleset.WorkflowJob{
		ID: 5203, RunID: 5203, RunAttempt: 1,
		Repository: githubscaleset.Repository{Owner: "a", Name: "repo"},
		Name:       "large", Status: "queued", Labels: binding.ScaleSetLabels,
		CreatedAt: simEpoch.Add(4 * simTick), QueueTimeExact: true,
	}
	var wastedReruns, totalReruns int
	broker := &orphanAttemptBroker{
		world: w,
		onRerun: func(job githubscaleset.WorkflowJob) (string, error) {
			if job.RunAttempt >= 3 {
				return "noop", nil
			}
			totalReruns++
			if w.arrive("a/repo", "large", "push") == nil {
				// GitHub created the next attempt, but every node still advertised 0,
				// so the new attempt is immediately orphaned again.
				wastedReruns++
				orphanJob.RunAttempt++
				orphanJob.ID++
				orphanJob.CreatedAt = w.now
				return "rerun", nil
			}
			// Assigned to the open node!
			orphanJob.Status = "in_progress"
			return "rerun", nil
		},
	}
	var lastPollCapacity int
	recovery := app.OrphanRecovery{
		Config:      config.OrphanRequeue{Mode: "act"},
		CanOffer:    func(b app.Binding) bool { return w.advertisement.Offering(b.StoreKey, lastPollCapacity) },
		AuditMaxAge: 2 * time.Minute,
		Store:       w.store,
		API:         broker,
	}

	for w.tick = 1; w.tick <= w.trace.Ticks; w.tick++ {
		lastPollCapacity = w.advertisedCapacity(bindingIndex)
		w.now = simEpoch.Add(time.Duration(w.tick) * simTick)
		w.applyTraceEvents()
		w.advancePhysics()
		w.produceMessages()
		w.deliverMessages()
		w.deliverSnapshots()
		observation := w.reconcile()
		w.executeOperations()
		w.observations = append(w.observations, observation)
		if w.check(observation) {
			t.Fatal(w.findings)
		}
		if w.tick%simSnapshotEvery == 0 && orphanJob.Status == "queued" {
			snapshot := simSnapshotView{snapshot: &simSnapshot{at: w.now, jobs: []githubscaleset.WorkflowJob{orphanJob}}}
			coordinator := app.DemandCoordinator{
				Store: w.store,
				Now:   func() time.Time { return w.now },
				AuditedAssignments: []app.ScaleSetAssignment{{
					Scope: binding.Scope, ID: binding.ScaleSetID,
					Labels: binding.ScaleSetLabels, ObservedAt: w.now, UnassignedSince: w.now, Fresh: true,
				}},
			}
			findings, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, snapshot, 10*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			// Tick 104 reopens the gate, but the outstanding poll still advertises
			// only the held capacity it started with while the gate was closed.
			if w.tick == 104 {
				if next := w.advertisedCapacity(bindingIndex); lastPollCapacity != 0 || next <= lastPollCapacity {
					t.Fatalf("fixture did not reopen the gate during a zero-capacity poll: last=%d next=%d", lastPollCapacity, next)
				}
				if totalReruns != 0 || !strings.Contains(strings.Join(findings, " "), "awaiting open gate") {
					t.Fatalf("recovery acted before a new poll advertised a free slot: reruns=%d findings=%v", totalReruns, findings)
				}
			}
		}
	}

	if wastedReruns != 0 {
		t.Fatalf("orphan recovery fired %d wasted rerun(s) into a closed gate (total=%d, jobs=%d, attempt=%d)",
			wastedReruns, totalReruns, len(w.jobs), orphanJob.RunAttempt)
	}
	if len(w.jobs) != 1 || w.jobs[0].startedAt.IsZero() {
		t.Fatalf("orphaned job stayed stranded after gate reopened: jobs=%d totalReruns=%d attempt=%d",
			len(w.jobs), totalReruns, orphanJob.RunAttempt)
	}
}

type orphanAttemptBroker struct {
	world   *world
	onRerun func(githubscaleset.WorkflowJob) (string, error)
}

func (b *orphanAttemptBroker) RequeueOrphan(_ context.Context, job githubscaleset.WorkflowJob, _ func(string, []string) bool, canCancel func() bool, act bool) (string, error) {
	if !act {
		return "would_requeue", nil
	}
	if !job.ResumeOrphan && !canCancel() {
		return "held", nil
	}
	return b.onRerun(job)
}

// Issue #520: when AuditedAssignments is empty (e.g., after a failed periodic
// audit or restart), OrphanRecovery must still wake the auditor for a
// threshold-aged matching queued job instead of returning silently until the
// next 15-minute periodic cadence.
func TestIssue520OrphanRecoveryRequestsAuditWhenAuditMissing(t *testing.T) {
	cfg := gatedWorld()
	cfg.SiblingsFull = true
	trace := simTrace{
		Seed: 5204, Ticks: 40, Config: cfg.Name,
		Events: []simEvent{
			{Tick: 1, Kind: eventHostTenant, Count: gatedTenant},
			{Tick: 4, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "push"},
			{Tick: 20, Kind: eventHostTenant},
		},
	}
	w := newWorld(t, cfg, trace)
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatal(findings)
	}
	var binding app.Binding
	for _, b := range cfg.Bindings {
		if b.Profile.ID == "large" {
			binding = b
		}
	}
	job := githubscaleset.WorkflowJob{
		ID: 5204, RunID: 5204, RunAttempt: 1,
		Repository: githubscaleset.Repository{Owner: "a", Name: "repo"},
		Name:       "large", Status: "queued", Labels: binding.ScaleSetLabels,
		CreatedAt: simEpoch.Add(4 * simTick), QueueTimeExact: true,
	}
	snapshot := simSnapshotView{snapshot: &simSnapshot{at: w.now, jobs: []githubscaleset.WorkflowJob{job}}}
	// AuditedAssignments is empty: prior audit expired (>30m) or failed.
	coordinator := app.DemandCoordinator{Store: w.store, Now: func() time.Time { return w.now }}
	audits := 0
	broker := &orphanBrokerRecovery{world: w}
	recovery := app.OrphanRecovery{
		Config:      config.OrphanRequeue{Mode: "act"},
		AuditMaxAge: 2 * time.Minute,
		Store:       w.store,
		API:         broker,
		RequestAudit: func(context.Context) error {
			audits++
			coordinator.AuditedAssignments = []app.ScaleSetAssignment{{
				Scope: binding.Scope, ID: binding.ScaleSetID,
				Labels: binding.ScaleSetLabels, ObservedAt: w.now, UnassignedSince: w.now, Fresh: true,
			}}
			return nil
		},
	}
	if _, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, snapshot, time.Minute); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("RequestAudit calls = %d when audit was missing, want 1", audits)
	}
	if _, err := recovery.Reconcile(w.ctx, coordinator, []app.Binding{binding}, snapshot, time.Minute); err != nil {
		t.Fatal(err)
	}
	if broker.calls != 1 || len(w.jobs) != 1 {
		t.Fatalf("after fresh audit: calls=%d jobs=%d, want 1/1", broker.calls, len(w.jobs))
	}
}
