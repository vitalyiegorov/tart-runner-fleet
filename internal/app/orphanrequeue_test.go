package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type requeueMemory struct{ records []operations.OrphanRequeue }

func (s *requeueMemory) RecentOrphanRequeues(context.Context, string) ([]operations.OrphanRequeue, error) {
	return s.records, nil
}
func (s *requeueMemory) ClaimOrphanRequeue(_ context.Context, r operations.OrphanRequeue, cooldown time.Duration, limit int) (bool, error) {
	count := 0
	now := r.At
	if !r.RetryAt.IsZero() {
		now = r.RetryAt
	}
	for _, old := range s.records {
		if old.Repository == r.Repository && old.RunID == r.RunID && now.Sub(old.At) < cooldown {
			return false, nil
		}
		if now.Sub(old.At) < time.Hour {
			count++
		}
	}
	if count >= limit {
		return false, nil
	}
	if !r.RetryAt.IsZero() {
		for i, old := range s.records {
			if old.RunID == r.RunID && old.Repository == r.Repository && old.At.Equal(r.At) {
				r.At = r.RetryAt
				s.records[i].Outcome = "noop"
				s.records = append(s.records, r)
				return true, nil
			}
		}
		return false, nil
	}
	s.records = append(s.records, r)
	return true, nil
}
func (s *requeueMemory) FinishOrphanRequeue(_ context.Context, r operations.OrphanRequeue) error {
	if !r.RetryAt.IsZero() {
		if r.Outcome == "permission_denied" {
			for i, old := range s.records {
				if old.Repository == r.Repository && old.RunID == r.RunID && old.At.Equal(r.At) {
					s.records[i].Outcome = "cancelled_not_rerun"
				}
			}
		}
		r.At = r.RetryAt
	}
	s.records[len(s.records)-1] = r
	return nil
}

type requeueAPI struct {
	calls    int
	attempts int
	running  bool
	workflow string
	denied   bool
	dynamic  bool
}

func (a *requeueAPI) RequeueOrphan(_ context.Context, job githubscaleset.WorkflowJob, excluded func(string, []string) bool, canCancel func() bool, act bool) (string, error) {
	a.attempts++
	if a.dynamic {
		return "not_rerunnable", nil
	}
	if a.denied {
		return "permission_denied", nil
	}
	if !job.ResumeOrphan && (a.running || excluded(a.workflow, []string{"Maestro"})) {
		return "held", nil
	}
	if !act {
		return "would_requeue", nil
	}
	if !job.ResumeOrphan && !canCancel() {
		return "held", nil
	}
	a.calls++
	return "rerun", nil
}
func TestIssue520AutomaticOrphanRequeue(t *testing.T) {
	for _, scenario := range []string{"act", "running", "excluded", "observe", "off", "sibling owner", "cooldown restart", "rate", "permission", "threshold", "queue slo", "dedupe jobs", "not rerunnable"} {
		t.Run(scenario, func(t *testing.T) {
			store := newShardedDemandStore()
			c := DemandCoordinator{Store: store, Now: func() time.Time { return restShareEpoch }, AuditedAssignments: []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
			job := restJob(42, 78*time.Minute)
			snapshot := fakeQueueSnapshot{at: restShareEpoch, jobs: []githubscaleset.WorkflowJob{job}}
			ledger := &requeueMemory{}
			api := &requeueAPI{}
			cfg := config.OrphanRequeue{Mode: "act"}
			slo := 10 * time.Minute
			switch scenario {
			case "not rerunnable":
				api.dynamic = true
			case "threshold":
				snapshot.jobs[0].CreatedAt = restShareEpoch.Add(-12 * time.Minute)
			case "queue slo":
				snapshot.jobs[0].CreatedAt = restShareEpoch.Add(-18 * time.Minute)
				slo = 20 * time.Minute
			case "dedupe jobs":
				cfg.Mode = "observe"
				snapshot.jobs = append(snapshot.jobs, snapshot.jobs[0])
			case "running":
				api.running = true
			case "excluded":
				cfg.Exclusions = []config.OrphanExclusion{{Workflow: "farm"}}
				api.workflow = "farm"
			case "observe":
				cfg.Mode = "observe"
			case "off":
				cfg.Mode = "off"
			case "sibling owner":
				snapshot.jobs[0].CreatedAt = restShareEpoch.Add(-20 * time.Minute)
				c.AuditedAssignments = append(c.AuditedAssignments, ScaleSetAssignment{Scope: "sudoku-repo", ID: 0, Labels: job.Labels, UnassignedSince: restShareEpoch, Fresh: true})
			case "rate":
				for i := range 3 {
					ledger.records = append(ledger.records, operations.OrphanRequeue{Repository: "other/repo", RunID: int64(i), At: restShareEpoch})
				}
			case "permission":
				api.denied = true
			}
			r := OrphanRecovery{Config: cfg, Store: ledger, API: api}
			findings, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, snapshot, slo)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "cooldown restart" || scenario == "permission" {
				r = OrphanRecovery{Config: cfg, Store: ledger, API: api}
				_, err = r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, snapshot, slo)
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "dedupe jobs" && api.attempts != 1 {
				t.Fatal("duplicate run observed more than once")
			}
			if scenario == "permission" && api.attempts != 1 {
				t.Fatalf("permission retries=%d", api.attempts)
			}
			want := 0
			if scenario == "act" || scenario == "cooldown restart" {
				want = 1
			}
			if api.calls != want {
				t.Fatalf("calls=%d want %d", api.calls, want)
			}
			if scenario == "not rerunnable" && !strings.Contains(strings.Join(findings, " "), fmt.Sprintf("run %d", job.RunID)) {
				t.Fatal(findings)
			}
			if scenario == "not rerunnable" && !strings.Contains(strings.Join(findings, " "), "not_rerunnable") {
				t.Fatal(findings)
			}
			if scenario != "off" && len(findings) == 0 {
				t.Fatal("missing doctor mode/outcome")
			}
		})
	}
}

type failingRequeueStore struct {
	*requeueMemory
	fail string
}

func (s failingRequeueStore) RecentOrphanRequeues(ctx context.Context, scope string) ([]operations.OrphanRequeue, error) {
	if s.fail == "history" {
		return nil, context.Canceled
	}
	return s.requeueMemory.RecentOrphanRequeues(ctx, scope)
}
func (s failingRequeueStore) ClaimOrphanRequeue(ctx context.Context, r operations.OrphanRequeue, d time.Duration, n int) (bool, error) {
	if s.fail == "claim" {
		return false, context.Canceled
	}
	return s.requeueMemory.ClaimOrphanRequeue(ctx, r, d, n)
}
func (s failingRequeueStore) FinishOrphanRequeue(ctx context.Context, r operations.OrphanRequeue) error {
	if s.fail == "finish" {
		return context.Canceled
	}
	return s.requeueMemory.FinishOrphanRequeue(ctx, r)
}

type failingRequeueAPI struct{}

func (failingRequeueAPI) RequeueOrphan(context.Context, githubscaleset.WorkflowJob, func(string, []string) bool, func() bool, bool) (string, error) {
	return "", context.Canceled
}
func TestOrphanRecoveryErrorsFailClosed(t *testing.T) {
	for _, failure := range []string{"history", "claim", "finish", "action", "observe", "candidate"} {
		t.Run(failure, func(t *testing.T) {
			store := newShardedDemandStore()
			c := DemandCoordinator{Store: store, Now: func() time.Time { return restShareEpoch }, AuditedAssignments: []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
			snapshot := fakeQueueSnapshot{at: restShareEpoch, jobs: []githubscaleset.WorkflowJob{restJob(42, time.Hour)}}
			ledger := failingRequeueStore{requeueMemory: &requeueMemory{}, fail: failure}
			r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: ledger, API: &requeueAPI{}}
			switch failure {
			case "action":
				r.API = failingRequeueAPI{}
			case "observe":
				r.Config.Mode = "observe"
				r.API = failingRequeueAPI{}
			case "candidate":
				store.recordErr = context.Canceled
			}
			if _, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, snapshot, time.Minute); err == nil {
				t.Fatal("error ignored")
			}
		})
	}
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}}
	if _, err := r.Reconcile(context.Background(), DemandCoordinator{}, nil, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
}
func TestOrphanOwnerElectsAcrossDifferentJobLabels(t *testing.T) {
	low := sharedLabelBinding(1)
	high := sharedLabelBinding(2)
	high.Profile.Route = "other"
	high.ScaleSetLabels = []string{"self-hosted", "other"}
	first := restJob(42, time.Hour)
	second := restJob(43, time.Hour)
	second.RunID = first.RunID
	second.Labels = []string{"self-hosted", "other"}
	snapshot := fakeQueueSnapshot{jobs: []githubscaleset.WorkflowJob{first, second}}
	rows := []ScaleSetAssignment{{Scope: low.Scope, ID: 1, Labels: first.Labels, UnassignedSince: restShareEpoch, Fresh: true}, {Scope: high.Scope, ID: 2, Labels: second.Labels, UnassignedSince: restShareEpoch, Fresh: true}}
	if orphanOwner(rows, []Binding{low}, snapshot, first, 20*time.Minute, 15*time.Minute, 30*time.Minute) != "" || orphanOwner(rows, []Binding{high}, snapshot, second, 20*time.Minute, 15*time.Minute, 30*time.Minute) == "" {
		t.Fatal("nodes disagreed on actor")
	}
	rows[0].Fresh = false
	if orphanOwner(rows, []Binding{high}, snapshot, second, 20*time.Minute, 15*time.Minute, 30*time.Minute) == "" {
		t.Fatal("stale sibling elected actor")
	}
	snapshot.jobs = append(snapshot.jobs, first)
	snapshot.jobs[2].RunID = 421
	rows[0].Fresh = true
	rows = append(rows, ScaleSetAssignment{Scope: "foreign", ID: 0, UnassignedSince: restShareEpoch, Fresh: true})
	if orphanOwner(rows, []Binding{low}, snapshot, first, 20*time.Minute, 15*time.Minute, 30*time.Minute) != "" {
		t.Fatal("unrelated run/scope interfered")
	}
}

func TestOrphanCandidateAmbiguityCannotAuthorizeRecovery(t *testing.T) {
	low := sharedLabelBinding(1)
	other := sharedLabelBinding(2)
	other.Profile.ID = "different"
	job := restJob(42, time.Hour)
	snapshot := fakeQueueSnapshot{at: restShareEpoch, jobs: []githubscaleset.WorkflowJob{job}}
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return restShareEpoch }, AuditedAssignments: []ScaleSetAssignment{{Scope: low.Scope, ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
	if _, err := c.orphanCandidates(context.Background(), []Binding{low, other}, snapshot, time.Minute); err == nil {
		t.Fatal("ambiguous routing authorized recovery")
	}
	if localAuditMatch(c.AuditedAssignments[0], []Binding{low, other}, job) {
		t.Fatal("ambiguous binding counted as local")
	}
	if localAuditMatch(ScaleSetAssignment{ID: 99}, []Binding{low}, job) {
		t.Fatal("unrelated binding counted as local")
	}
}

func TestOrphanObserveCooldownAndStagger(t *testing.T) {
	for _, scenario := range []string{"observe cooldown", "offline owner", "stale audit"} {
		t.Run(scenario, func(t *testing.T) {
			job := restJob(42, 78*time.Minute)
			rows := []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true}, {Scope: "sudoku-repo", ID: 0, Labels: job.Labels, UnassignedSince: restShareEpoch, Fresh: true}}
			if scenario == "stale audit" {
				rows[0].Fresh = false
			}
			c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return restShareEpoch }, AuditedAssignments: rows}
			api := &requeueAPI{}
			mode := "act"
			if scenario == "observe cooldown" {
				mode = "observe"
				c.AuditedAssignments = rows[:1]
			}
			r := OrphanRecovery{Config: config.OrphanRequeue{Mode: mode}, Store: &requeueMemory{}, API: api}
			snapshot := fakeQueueSnapshot{at: restShareEpoch, jobs: []githubscaleset.WorkflowJob{job}}
			for range 2 {
				if _, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, snapshot, time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if scenario == "stale audit" {
				want = 0
			}
			if api.attempts != want {
				t.Fatalf("attempts=%d want %d", api.attempts, want)
			}
		})
	}
}

func TestOrphanRecoveryAuditAge(t *testing.T) {
	now := restShareEpoch
	threshold := now.Add(-time.Minute)
	for _, test := range []struct {
		at   time.Time
		want bool
	}{
		{now.Add(-30 * time.Minute), false},
		{now.Add(-30 * time.Second), true},
		{now.Add(-2 * time.Minute), false},
		{time.Time{}, false},
		{now.Add(time.Second), false},
	} {
		if got := recoveryAuditFresh(test.at, now, threshold, time.Minute); got != test.want {
			t.Fatalf("at %s: %v", test.at, got)
		}
	}
	if !recoveryAuditFresh(now.Add(-2*time.Minute), now, now.Add(-3*time.Minute), time.Minute) {
		t.Fatal("audit after threshold rejected")
	}
}

func TestOrphanRecoveryResumesWithoutQueueAndReportsRemedy(t *testing.T) {
	ledger := &requeueMemory{records: []operations.OrphanRequeue{{Scope: "sudoku-repo", Repository: "o/r", RunID: 420, RunAttempt: 1, At: restShareEpoch.Add(-time.Hour), Outcome: "cancelled_not_rerun"}}}
	api := &requeueAPI{}
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: ledger, API: api}
	findings, err := r.Reconcile(context.Background(), DemandCoordinator{Now: func() time.Time { return restShareEpoch }}, []Binding{sharedLabelBinding(1)}, nil, time.Minute)
	if err != nil || api.calls != 1 || ledger.records[len(ledger.records)-1].Outcome != "rerun" {
		t.Fatalf("calls=%d records=%v err=%v", api.calls, ledger.records, err)
	}
	found := false
	for _, f := range findings {
		if f == "gh run rerun 420 --failed -R o/r" {
			found = true
		}
	}
	if !found {
		t.Fatal(findings)
	}
}

type resumeResultAPI struct {
	outcome string
	err     error
}

func (a resumeResultAPI) RequeueOrphan(context.Context, githubscaleset.WorkflowJob, func(string, []string) bool, func() bool, bool) (string, error) {
	return a.outcome, a.err
}

func TestOrphanResumeKeepsUnfinishedOnFailure(t *testing.T) {
	for _, scenario := range []string{"api error", "permission", "finish error", "legacy attempt", "invalid repository", "not rerunnable"} {
		t.Run(scenario, func(t *testing.T) {
			record := operations.OrphanRequeue{Scope: "sudoku-repo", Repository: "o/r", RunID: 420, RunAttempt: 1, At: restShareEpoch.Add(-time.Hour), Outcome: "cancelled_not_rerun"}
			if scenario == "legacy attempt" {
				record.RunAttempt = 0
			}
			if scenario == "invalid repository" {
				record.Repository = "invalid"
			}
			memory := &requeueMemory{records: []operations.OrphanRequeue{record}}
			store := failingRequeueStore{requeueMemory: memory}
			api := resumeResultAPI{outcome: "permission_denied"}
			if scenario == "api error" {
				api = resumeResultAPI{err: context.Canceled}
			}
			if scenario == "not rerunnable" {
				api.outcome = "not_rerunnable"
			}
			if scenario == "finish error" {
				store.fail = "finish"
			}
			r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: store, API: api}
			_, err := r.Reconcile(context.Background(), DemandCoordinator{Now: func() time.Time { return restShareEpoch }}, []Binding{sharedLabelBinding(1)}, nil, time.Minute)
			if (err != nil) != (scenario == "api error" || scenario == "finish error") {
				t.Fatal(err)
			}
			want := "cancelled_not_rerun"
			if scenario == "permission" {
				want = "permission_denied"
			}
			if scenario == "not rerunnable" {
				want = "not_rerunnable"
			}
			if (scenario == "api error" || scenario == "permission" || scenario == "not rerunnable") && memory.records[len(memory.records)-1].Outcome != want {
				t.Fatal(memory.records)
			}
		})
	}
}

func TestOrphanResumeAdmissionAndReservedRemedy(t *testing.T) {
	for _, outcome := range []string{"reserved", "cancelled_not_rerun"} {
		t.Run(outcome, func(t *testing.T) {
			ledger := &requeueMemory{records: []operations.OrphanRequeue{{Scope: "sudoku-repo", Repository: "o/r", RunID: 420, RunAttempt: 1, At: restShareEpoch.Add(-2 * time.Hour), Outcome: outcome}}}
			for i := range 3 {
				if outcome == "reserved" {
					break
				}
				ledger.records = append(ledger.records, operations.OrphanRequeue{Repository: "other/r", RunID: int64(i), At: restShareEpoch, Outcome: "rerun"})
			}
			api := &requeueAPI{}
			r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: ledger, API: api}
			c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return restShareEpoch }}
			findings, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, fakeQueueSnapshot{at: restShareEpoch}, time.Minute)
			if err != nil || api.attempts != 0 {
				t.Fatalf("attempts=%d err=%v", api.attempts, err)
			}
			if outcome == "reserved" {
				found := false
				for _, f := range findings {
					if f == "gh run rerun 420 --failed -R o/r" {
						found = true
					}
				}
				if !found {
					t.Fatal(findings)
				}
			}
		})
	}
}

func TestIssue526OrphanOwnerReasons(t *testing.T) {
	job := restJob(42, 20*time.Minute)
	snapshot := fakeQueueSnapshot{jobs: []githubscaleset.WorkflowJob{job}}
	b := sharedLabelBinding(2)
	for _, tc := range []struct {
		name string
		rows []ScaleSetAssignment
		want string
	}{
		{"missing", nil, "awaiting fresh audit"},
		{"zero from the second of the job", []ScaleSetAssignment{{Scope: b.Scope, ID: 2, UnassignedSince: job.CreatedAt.Add(time.Second - 1), Fresh: true}}, "awaiting fresh audit"},
		{"stale", []ScaleSetAssignment{{Scope: b.Scope, ID: 2}}, "awaiting fresh audit"},
		{"assigned", []ScaleSetAssignment{{Scope: b.Scope, ID: 2, Fresh: true, Assigned: 1}}, "assigned to set 2"},
		{"sibling", []ScaleSetAssignment{{Scope: b.Scope, ID: 2, UnassignedSince: restShareEpoch, Fresh: true}, {Scope: b.Scope, ID: 1, Labels: job.Labels, UnassignedSince: restShareEpoch, Fresh: true}}, "sibling owner (rank 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := orphanOwner(tc.rows, []Binding{b}, snapshot, job, 20*time.Minute, 15*time.Minute, 30*time.Minute)
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestIssue526ThresholdRequestsAuditThenRecovers(t *testing.T) {
	now := restShareEpoch
	job := restJob(42, 14*time.Minute)
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return now }, AuditedAssignments: []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true, ObservedAt: now.Add(-10 * time.Minute)}}}
	snapshot := fakeQueueSnapshot{at: now, jobs: []githubscaleset.WorkflowJob{job}}
	api := &requeueAPI{}
	requests := 0
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, AuditMaxAge: 2 * time.Minute, Store: &requeueMemory{}, API: api, RequestAudit: func(context.Context) error { requests++; c.AuditedAssignments[0].ObservedAt = now; return nil }}
	reconcile := func() []string {
		t.Helper()
		findings, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, snapshot, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	reconcile()
	if requests != 0 || api.calls != 0 {
		t.Fatal("recovery before threshold")
	}
	now = now.Add(time.Minute)
	findings := reconcile()
	if requests != 1 || api.calls != 0 || !strings.Contains(strings.Join(findings, " "), "awaiting fresh audit") {
		t.Fatalf("requests=%d calls=%d findings=%v", requests, api.calls, findings)
	}
	reconcile()
	if requests != 1 || api.calls != 1 {
		t.Fatalf("requests=%d calls=%d", requests, api.calls)
	}
}

func TestIssue526AuditRequestFailureStaysClosed(t *testing.T) {
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return restShareEpoch }, AuditedAssignments: []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
	api := &requeueAPI{}
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, AuditMaxAge: time.Minute, Store: &requeueMemory{}, API: api, RequestAudit: func(context.Context) error { return context.Canceled }}
	_, err := r.Reconcile(context.Background(), c, []Binding{sharedLabelBinding(1)}, fakeQueueSnapshot{jobs: []githubscaleset.WorkflowJob{restJob(42, time.Hour)}}, time.Minute)
	if err == nil || api.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, api.calls)
	}
}

type issue526RecoveryAPI struct{ runs []int64 }

func (a *issue526RecoveryAPI) RequeueOrphan(_ context.Context, job githubscaleset.WorkflowJob, _ func(string, []string) bool, _ func() bool, _ bool) (string, error) {
	a.runs = append(a.runs, job.RunID)
	if job.RunID == 420 {
		return "not_rerunnable", nil
	}
	return "rerun", nil
}
func TestIssue526DynamicDoesNotStarvePush(t *testing.T) {
	ctx := context.Background()
	ledger, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	now := restShareEpoch
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return now }, AuditedAssignments: []ScaleSetAssignment{{Scope: "sudoku-repo", ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
	dynamic, push := restJob(42, 78*time.Minute), restJob(43, 78*time.Minute)
	dynamic.RunID = 420
	push.RunID = 430
	snapshot := fakeQueueSnapshot{at: now, jobs: []githubscaleset.WorkflowJob{dynamic, push}}
	api := &issue526RecoveryAPI{}
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: ledger, API: api}
	for range 2 {
		if _, err := r.Reconcile(ctx, c, []Binding{sharedLabelBinding(1)}, snapshot, 10*time.Minute); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	if fmt.Sprint(api.runs) != "[420 430]" {
		t.Fatalf("claimed runs=%v", api.runs)
	}
}

func TestIssue520OrphanRecoveryGatesOnLocalOfferingAndMissingAudit(t *testing.T) {
	ctx := context.Background()
	now := restShareEpoch
	binding := sharedLabelBinding(1)
	job := restJob(42, 78*time.Minute)
	snapshot := fakeQueueSnapshot{at: now, jobs: []githubscaleset.WorkflowJob{job}}

	// A run this node already cancelled and failed to rerun is resumed even
	// while the node is gated: it is no longer queued, the ledger that remembers
	// it is this node's alone (ADR 0034), and no other node will rerun it. The
	// new attempt goes to whichever node advertises room.
	ledger := &requeueMemory{records: []operations.OrphanRequeue{
		{Scope: binding.Scope, Repository: "owner/repo", RunID: 99, RunAttempt: 1, At: now.Add(-time.Hour), Outcome: "cancelled_not_rerun"},
	}}
	api := &requeueAPI{}
	audits := 0
	offering := false
	r := OrphanRecovery{
		Config:       config.OrphanRequeue{Mode: "act"},
		Store:        ledger,
		API:          api,
		CanOffer:     func(Binding) bool { return offering },
		RequestAudit: func(context.Context) error { audits++; return nil },
	}
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return now },
		AuditedAssignments: []ScaleSetAssignment{{Scope: binding.Scope, ID: 1, UnassignedSince: restShareEpoch, Fresh: true}}}
	findings, err := r.Reconcile(ctx, c, []Binding{binding}, snapshot, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if api.calls != 1 || audits != 0 || strings.Contains(strings.Join(findings, " "), "awaiting open gate") {
		t.Fatalf("gated node did not resume the run it cancelled: calls=%d audits=%d findings=%v", api.calls, audits, findings)
	}

	// A closed gate still blocks cancelling a queued orphan, and requests no
	// out-of-cycle audit while gated.
	ledger.records = nil
	api.calls = 0
	findings, err = r.Reconcile(ctx, c, []Binding{binding}, snapshot, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if api.calls != 0 || audits != 0 || !strings.Contains(strings.Join(findings, " "), "awaiting open gate") {
		t.Fatalf("gated reconcile: calls=%d audits=%d findings=%v", api.calls, audits, findings)
	}
	// Missing audit while gated must not wake auditor either.
	c.AuditedAssignments = nil
	if _, err := r.Reconcile(ctx, c, []Binding{binding}, snapshot, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if audits != 0 {
		t.Fatalf("woke auditor while gated: audits=%d", audits)
	}

	// Open gate with missing audit wakes auditor and surfaces audit request errors.
	offering = true
	// A foreign scope row in AuditedAssignments does not satisfy local coverage.
	c.AuditedAssignments = []ScaleSetAssignment{{Scope: "other-scope", ID: 99, UnassignedSince: restShareEpoch, Fresh: true}}
	if findings, err := r.Reconcile(ctx, c, []Binding{binding}, snapshot, 10*time.Minute); err != nil || audits != 1 || !strings.Contains(strings.Join(findings, " "), "awaiting fresh audit") {
		t.Fatalf("missing audit while open: err=%v audits=%d findings=%v", err, audits, findings)
	}
	r.RequestAudit = func(context.Context) error { return context.Canceled }
	if _, err := r.Reconcile(ctx, c, []Binding{binding}, snapshot, 10*time.Minute); err == nil {
		t.Fatal("missing audit request error was ignored")
	}

	// Ambiguous bindings in jobOffering fail closed.
	other := sharedLabelBinding(2)
	other.Profile.ID = "different"
	if r.jobOffering([]Binding{binding, other}, job) {
		t.Fatal("ambiguous bindings reported offering")
	}
}

type orphanActionToken struct{ githubscaleset.TokenSourceFunc }

func (orphanActionToken) ActionsWrite(context.Context) (bool, error) { return true, nil }

type orphanHTTPFunc func(*http.Request) (*http.Response, error)

func (f orphanHTTPFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestIssue520OfferClosesDuringFinalGitHubReads(t *testing.T) {
	for _, phase := range []string{"final workflow read", "cancel token"} {
		t.Run(phase, func(t *testing.T) {
			now := restShareEpoch
			job := restJob(42, time.Hour)
			binding := sharedLabelBinding(1)
			offering, checkedWorkflow := true, false
			observer, err := githubscaleset.NewObserver(githubscaleset.ObserverConfig{
				BaseURL: "https://api.test",
				Tokens: orphanActionToken{func(context.Context) (string, error) {
					if checkedWorkflow && phase == "cancel token" {
						offering = false
					}
					return "test", nil
				}},
				HTTP: orphanHTTPFunc(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodGet {
						t.Fatalf("offer closed before cancel, sent %s %s", req.Method, req.URL.Path)
					}
					var body string
					switch req.URL.Path {
					case "/repos/owner/repo/actions/runs/420":
						body = `{"id":420,"workflow_id":99,"name":"build","run_attempt":1,"status":"queued"}`
					case "/repos/owner/repo/actions/runs/420/jobs":
						body = `{"jobs":[{"id":42,"name":"Maestro","status":"queued","created_at":"2020-01-01T00:00:00Z"}]}`
					case "/repos/owner/repo/actions/workflows/99":
						offering, checkedWorkflow = phase == "cancel token", true
						body = `{"state":"active"}`
					default:
						t.Fatalf("unexpected GET %s", req.URL.Path)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger := &requeueMemory{}
			r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, Store: ledger, API: observer,
				CanOffer: func(Binding) bool { return offering }}
			c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return now },
				AuditedAssignments: []ScaleSetAssignment{{Scope: binding.Scope, ID: binding.ScaleSetID, UnassignedSince: restShareEpoch, Fresh: true}}}
			findings, err := r.Reconcile(context.Background(), c, []Binding{binding}, fakeQueueSnapshot{jobs: []githubscaleset.WorkflowJob{job}}, 15*time.Minute)
			if err != nil || !checkedWorkflow || len(ledger.records) != 1 || ledger.records[0].Outcome != "held" ||
				!strings.Contains(strings.Join(findings, " "), "awaiting open gate") {
				t.Fatalf("workflow checked=%v ledger=%v findings=%v err=%v", checkedWorkflow, ledger.records, findings, err)
			}
		})
	}
}

func TestIssue520OldAssignmentRequestsRecoveryAudit(t *testing.T) {
	now := restShareEpoch
	binding := sharedLabelBinding(1)
	job := restJob(42, 17*time.Minute)
	snapshot := fakeQueueSnapshot{jobs: []githubscaleset.WorkflowJob{job}}
	c := DemandCoordinator{Store: newShardedDemandStore(), Now: func() time.Time { return now },
		AuditedAssignments: []ScaleSetAssignment{{Scope: binding.Scope, ID: binding.ScaleSetID, Fresh: true, Assigned: 1,
			ObservedAt: now.Add(-10 * time.Minute)}}}
	requests := 0
	api := &requeueAPI{}
	r := OrphanRecovery{Config: config.OrphanRequeue{Mode: "act"}, AuditMaxAge: 2 * time.Minute, Store: &requeueMemory{}, API: api,
		RequestAudit: func(context.Context) error { requests++; return nil }}
	ctx := context.Background()
	findings, err := r.Reconcile(ctx, c, []Binding{binding}, snapshot, 15*time.Minute)
	if err != nil || requests != 1 || api.attempts != 0 || !strings.Contains(strings.Join(findings, " "), "awaiting fresh audit") {
		t.Fatalf("requests=%d attempts=%d findings=%v err=%v", requests, api.attempts, findings, err)
	}
	// Doctor still trusts the assignment under its own freshness window.
	diagnosis, err := c.UndeliveredJobs(ctx, []Binding{binding}, snapshot, 15*time.Minute)
	if err != nil || len(diagnosis) != 0 {
		t.Fatalf("Doctor diagnosis=%v err=%v", diagnosis, err)
	}
}
