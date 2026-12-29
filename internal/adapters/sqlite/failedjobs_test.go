package sqlite

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

func TestFailedJobsAreTheCandidatesForALostJob(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	const completed = operations.DemandJobCompleted
	for request, row := range []struct {
		name, runner string
		status       operations.DemandEventKind
		result       string
		waited       time.Duration
		ended        time.Time
	}{
		{"failed", "trf-a", completed, "failed", time.Minute, at.Add(4 * time.Second)},
		{"cancelled", "trf-b", completed, "canceled", time.Minute, at.Add(3 * time.Second)},
		{"waited a day", "", completed, "canceled", 24 * time.Hour, at.Add(2 * time.Second)},
		{"runs on another node", "trf-elsewhere", operations.DemandJobStarted, "", time.Minute, at.Add(1500 * time.Millisecond)},
		{"runner row gone", "trf-gone", completed, "failed", time.Minute, at.Add(time.Second)},
		{"passed", "trf-c", completed, "succeeded", time.Minute, at},
		{"still running", "trf-d", operations.DemandJobStarted, "", time.Minute, at},
		{"never reported", "trf-e", operations.DemandJobStarted, "", time.Minute, at.Add(-48 * time.Hour)},
		{"given to this node, then silence", "", operations.DemandJobAssigned, "", time.Minute, at.Add(-2 * time.Second)},
		{"given to this node", "", operations.DemandJobAssigned, "", time.Minute, at},
		{"retired in the queue", "", operations.DemandJobAvailable, "", 48 * time.Hour, at.Add(-time.Second)},
		{"cancelled in the queue", "", completed, "canceled", time.Hour, at},
		{"failed on an unnamed runner", "", completed, "failed", time.Minute, at.Add(-3 * time.Second)},
		{"too old", "trf-old", completed, "failed", time.Minute, at.Add(-48 * time.Hour)},
	} {
		if _, err := store.db.Exec(`INSERT INTO runner_demands(scale_set_id,runner_request_id,status,status_rank,owner,
			repository,workflow_run_id,job_id,display_name,workflow_ref,event_name,labels,queue_time,runner_id,runner_name,
			result,updated_at) VALUES(9,?,?,?,'acme','app',42,'j',?,'','push','[]',?,7,?,?,?)`, request, row.status,
			demandRank(row.status), row.name, row.ended.Add(-row.waited).UnixNano(), row.runner, row.result, row.ended.UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO runner_demands(scale_set_id,runner_request_id,status,status_rank,owner,
		repository,workflow_run_id,job_id,display_name,workflow_ref,event_name,labels,queue_time,runner_id,runner_name,
		result,updated_at,expired_at) VALUES(9,?,'JobAvailable',?,'acme','app',42,'j','assigned without a request id, then silence','','push','[]',?,0,'','',?,?)`,
		operations.PreassignedRequestIDFloor+1, demandRank(operations.DemandJobAvailable), at.UnixNano(),
		at.Add(-4*time.Second).UnixNano(), at.UnixNano()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE runner_demands SET expired_at=updated_at WHERE display_name='given to this node, then silence'`); err != nil {
		t.Fatal(err)
	}
	for runner, phase := range map[string]int{"trf-b": operations.DrainPhaseEvent,
		"trf-d": 0, "trf-e": 0} {
		state := operations.StateDraining
		if runner == "trf-d" {
			state = operations.StateRunning
		}
		seedInstanceRow(t, store, runner, state, at, domain.DemandKey{}, "")
		if _, err := store.db.Exec(`UPDATE instances SET drain_phase=? WHERE id=?`, phase, runner); err != nil {
			t.Fatal(err)
		}
	}
	// The scheduler drained trf-a for the second time; the first attempt was aborted.
	running := operations.Instance{ID: "trf-a", State: operations.StateRunning, CreatedAt: at,
		Ownership: operations.Ownership{ControllerID: "controller", ResourceID: "trf-a", OperationID: "spawn"}}
	if err := store.CreateInstance(ctx, running); err != nil {
		t.Fatal(err)
	}
	draining := running
	draining.State, draining.Version, draining.DrainPhase = operations.StateDraining, 1, operations.DrainPhaseStoppedRecovery
	for attempt, intents := range [][]operations.InstanceIntent{nil, {{ExpectedVersion: running.Version, ExpectedState: running.State, Instance: draining}}} {
		id, version, drained := fmt.Sprintf("drain-%d", attempt), int64(attempt), at.Add(time.Duration(attempt-1)*time.Minute)
		if applied, err := store.ApplyPlan(ctx, operations.Plan{ID: id, ExpectedSchedulerVersion: version, CreatedAt: drained,
			Scheduler: operations.SchedulerState{Version: version + 1}, Instances: intents, Operations: []operations.Operation{
				{ID: id, IdempotencyKey: id, EffectKey: id, Kind: lifecycle.OperationDrain, ResourceID: "trf-a", AvailableAt: drained}}}); err != nil || !applied {
			t.Fatalf("plan drain %d: %t, %v", attempt, applied, err)
		}
	}
	jobs, err := store.FailedJobs(ctx, at.Add(-time.Hour), 20)
	want := []operations.FailedJob{
		{Name: "failed", Result: "failed", InstanceID: "trf-a", DrainPhase: operations.DrainPhaseStoppedRecovery, DrainedAt: at, EndedAt: at.Add(4 * time.Second)},
		{Name: "cancelled", Result: "canceled", InstanceID: "trf-b", DrainPhase: operations.DrainPhaseEvent, EndedAt: at.Add(3 * time.Second)},
		{Name: "waited a day", Result: "canceled", EndedAt: at.Add(2 * time.Second)},
		{Name: "runs on another node", Result: "unknown", InstanceID: "trf-elsewhere", Elsewhere: true, EndedAt: at.Add(1500 * time.Millisecond)},
		{Name: "runner row gone", Result: "failed", InstanceID: "trf-gone", Elsewhere: true, EndedAt: at.Add(time.Second)},
		{Name: "never reported", Result: "unknown", InstanceID: "trf-e", EndedAt: at},
		{Name: "retired in the queue", Result: "unknown", EndedAt: at.Add(-time.Second)},
		{Name: "given to this node, then silence", Result: "unknown", EndedAt: at.Add(-2 * time.Second)},
		{Name: "failed on an unnamed runner", Result: "failed", EndedAt: at.Add(-3 * time.Second)},
		{Name: "assigned without a request id, then silence", Result: "unknown", EndedAt: at.Add(-4 * time.Second)},
	}
	if err != nil || len(jobs) != len(want) {
		t.Fatalf("FailedJobs() = %+v, %v; want %d jobs", jobs, err, len(want))
	}
	for index := range want {
		want[index].Repo, want[index].RunID = "acme/app", 42
		if jobs[index] != want[index] {
			t.Errorf("job %d = %+v, want %+v", index, jobs[index], want[index])
		}
	}
	if jobs, err := store.FailedJobs(ctx, at.Add(-time.Hour), 1); err != nil || len(jobs) != 1 {
		t.Fatalf("a limit of one returned %+v, %v", jobs, err)
	}
	if _, err := store.FailedJobs(ctx, at, 0); err == nil {
		t.Fatal("a limit of zero must be refused")
	}
	_ = store.Close()
	if jobs, err := store.FailedJobs(ctx, at, 1); err == nil || jobs != nil {
		t.Fatalf("an unreadable store must not answer an empty list: %+v %v", jobs, err)
	}
}
