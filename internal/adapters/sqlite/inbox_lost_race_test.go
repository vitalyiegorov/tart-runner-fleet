package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// raceStore holds one instance in state, bound to request 101, and moves it one
// lifecycle step each time the projection is about to write at point. That is the
// provision worker, which owns the same row.
func raceStore(t *testing.T, state operations.State, point string, moves ...operations.State) *Store {
	t.Helper()
	store := testStore(t)
	instance := runnerDemandInstance("runner-alpha", 101)
	instance.State = state
	if err := store.CreateInstance(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO operations(id,idempotency_key,effect_key,kind,resource_id,payload,status,attempts,available_at,lease_owner,lease_until,last_error,created_at,updated_at)
		VALUES('spawn-101','spawn-101','spawn-101','provision','runner-alpha','{}','claimed',1,0,'',0,'',0,0)`); err != nil {
		t.Fatal(err)
	}
	store.injectFault = func(at string) error {
		if at != point || len(moves) == 0 {
			return nil
		}
		next := moves[0]
		moves = moves[1:]
		_, err := store.db.Exec(`UPDATE instances SET state=?,version=version+1 WHERE id='runner-alpha'`, next)
		return err
	}
	return store
}

func deliver(t *testing.T, store *Store, event operations.DemandEvent) error {
	t.Helper()
	if _, err := store.ApplyDemandBatch(context.Background(), 1, 1, []operations.DemandEvent{event}); err != nil {
		t.Fatal(err)
	}
	return store.ProjectDemandEvent(context.Background(), 1, event)
}

// Issue #502: GitHub ran the job on another runner and reported it completed while
// this fleet was still booting the VM it had planned for it. Provisioning moved the
// row between the projection's read and its write. The refused write failed the
// whole ingest, and the node stopped being ready until the next good poll. Two Macs
// logged 57 such lost races between 2026-11-18 and 2026-12-28.
func TestACompletionThatRacesProvisioningDrainsTheInstance(t *testing.T) {
	for _, race := range []struct{ read, moved operations.State }{
		{operations.StatePlanned, operations.StateCloning},
		{operations.StateCloning, operations.StateBooting},
		{operations.StateBooting, operations.StateReachable},
		{operations.StateReachable, operations.StateRegistering},
	} {
		t.Run(string(race.read), func(t *testing.T) {
			store := raceStore(t, race.read, "transition.begin", race.moved)
			if err := deliver(t, store, demandEvent(operations.DemandJobCompleted, 101)); err != nil {
				t.Fatalf("a lost race must be read again, not reported: %v", err)
			}
			instances, err := store.LiveInstances(context.Background())
			if err != nil || len(instances) != 1 || instances[0].State != operations.StateDraining {
				t.Fatalf("instances = %+v, %v; want one draining", instances, err)
			}
		})
	}
}

// The same race on the other two writes of a projection: a started job's lifecycle
// step, and the binding GitHub moved to a sibling request.
func TestAStartThatRacesTheLifecycleIsReadAgain(t *testing.T) {
	event := demandEvent(operations.DemandJobStarted, 101)
	event.RunnerName = "runner-alpha"
	store := raceStore(t, operations.StateRegistering, "advance.begin", operations.StateOnlineIdle)
	if err := deliver(t, store, event); err != nil {
		t.Fatalf("lifecycle step: %v", err)
	}
	event.RunnerRequestID, event.JobID = 102, "sibling"
	store = raceStore(t, operations.StateReachable, "runner-demand.rebind", operations.StateRegistering)
	if err := deliver(t, store, event); err != nil {
		t.Fatalf("binding: %v", err)
	}
	instances, err := store.LiveInstances(context.Background())
	if err != nil || instances[0].Demand.JobID != 102 || instances[0].State != operations.StateRunning {
		t.Fatalf("instances = %+v, %v; want the sibling running", instances, err)
	}
}

// A conflict that a fresh read does not resolve is a contradiction, and stays loud.
func TestAConflictThatSurvivesAFreshReadIsReported(t *testing.T) {
	store := raceStore(t, operations.StatePlanned, "transition.begin",
		operations.StateCloning, operations.StateBooting, operations.StateReachable)
	assertDemandConflict(t, deliver(t, store, demandEvent(operations.DemandJobCompleted, 101)), "transition_instance_cas", "runner-alpha")
	var detail *operations.DemandConflict
	store = raceStore(t, operations.StateRunning, "")
	if err := store.CreateInstance(context.Background(), runnerDemandInstance("runner-beta", 101)); err != nil {
		t.Fatal(err)
	}
	err := deliver(t, store, demandEvent(operations.DemandJobCompleted, 101))
	if !errors.As(err, &detail) || detail.Check != operations.ConflictReservationDuplicate || detail.RequestID != 101 {
		t.Fatalf("two instances for one request must stay a conflict: %v", err)
	}
}
