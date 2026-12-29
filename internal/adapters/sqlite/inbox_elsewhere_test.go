package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

const elsewhereSet = int64(7)

func deliverHere(t *testing.T, store *Store, message int64, events ...operations.DemandEvent) {
	t.Helper()
	if _, err := store.ApplyDemandBatch(context.Background(), elsewhereSet, message, events); err != nil {
		t.Fatal(err)
	}
}

func named(kind operations.DemandEventKind, requestID int64, runner, result string) operations.DemandEvent {
	event := demandEvent(kind, requestID)
	event.RunnerName, event.Result = runner, result
	if runner != "" {
		event.RunnerID = 41
	}
	return event
}

// Another node may run a job that waits here (ADR 0115). Refusing its start
// would cost this node its session.
func TestAStartOnARunnerOfAnotherNodeIsAccepted(t *testing.T) {
	store, ctx := testStore(t), context.Background()
	started := named(operations.DemandJobStarted, 92, "trf-of-another-node", "")
	deliverHere(t, store, 1, started)
	if err := store.ProjectDemandEvent(ctx, elsewhereSet, started); err != nil {
		t.Fatalf("start on another node = %v", err)
	}

	// A guest of this node that is already deleted did not start it: unknown.
	store = testStore(t)
	deliverHere(t, store, 1, started)
	gone := runnerDemandInstance("trf-of-another-node", 92)
	gone.State = operations.StateDeleted
	if err := store.CreateInstance(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if err := store.ProjectDemandEvent(ctx, elsewhereSet, started); !errors.Is(err, operations.ErrUncertain) {
		t.Fatalf("start on a deleted guest = %v", err)
	}
}

// Measured on 2026-12-29: five minutes after a job was handed to a runner that
// died, one message carries JobAssigned and JobCompleted `canceled` naming that
// runner. The job waits again.
func TestAJobGitHubTakesBackFromADeadRunnerWaitsAgain(t *testing.T) {
	ctx := context.Background()
	for name, state := range map[string]operations.State{
		"no guest here":  "",
		"idle guest":     operations.StateOnlineIdle,
		"assigned guest": operations.StateAssigned,
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			deliverHere(t, store, 1, demandEvent(operations.DemandJobAvailable, 92))
			if state != "" {
				guest := runnerDemandInstance("trf-dead", 92)
				guest.State = state
				if err := store.CreateInstance(ctx, guest); err != nil {
					t.Fatal(err)
				}
			}
			taken := named(operations.DemandJobCompleted, 92, "trf-dead", "canceled")
			again := demandEvent(operations.DemandJobAssigned, 92)
			deliverHere(t, store, 2, again, taken)
			for _, event := range []operations.DemandEvent{again, taken} {
				if err := store.ProjectDemandEvent(ctx, elsewhereSet, event); err != nil {
					t.Fatal(err)
				}
			}
			active, err := store.ActiveDemands(ctx, elsewhereSet)
			if err != nil || len(active) != 1 || active[0].Status != operations.DemandJobAvailable ||
				active[0].RunnerName != "" || active[0].RunnerID != 0 || active[0].Result != "" {
				t.Fatalf("the job does not wait again: %+v, %v", active, err)
			}
			if state == "" {
				return
			}
			guest, err := store.Instance(ctx, "trf-dead")
			if err != nil || guest.State != operations.StateDraining || guest.DrainPhase != operations.DrainPhaseStalledAssignment {
				t.Fatalf("dead runner's guest = %s in phase %d, %v", guest.State, guest.DrainPhase, err)
			}
		})
	}
}

func TestOnlyAJobThatNeverStartedIsTakenBack(t *testing.T) {
	for name, test := range map[string]struct {
		before operations.DemandEventKind
		end    operations.DemandEvent
	}{
		"canceled while it ran":      {operations.DemandJobStarted, named(operations.DemandJobCompleted, 92, "trf-a", "canceled")},
		"canceled while it waited":   {operations.DemandJobAvailable, named(operations.DemandJobCompleted, 92, "", "canceled")},
		"failed on a runner":         {operations.DemandJobAvailable, named(operations.DemandJobCompleted, 92, "trf-a", "failed")},
		"never heard of the job":     {"", named(operations.DemandJobCompleted, 92, "trf-a", "canceled")},
		"canceled after it was over": {operations.DemandJobCompleted, named(operations.DemandJobCompleted, 92, "trf-a", "canceled")},
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			if test.before != "" {
				deliverHere(t, store, 1, demandEvent(test.before, 92))
			}
			deliverHere(t, store, 2, test.end)
			record, err := store.DemandRecord(context.Background(), elsewhereSet, 92)
			if err != nil || record.Status != operations.DemandJobCompleted {
				t.Fatalf("record = %+v, %v", record, err)
			}
		})
	}
}

// The message that ends the hand-over to a dead runner may also carry the job's
// start and even its end on the next one, and its parts carry no order.
func TestTheEndOfADeadRunnerKeepsWhatTheNextDid(t *testing.T) {
	waits := demandEvent(operations.DemandJobAvailable, 92)
	started := named(operations.DemandJobStarted, 92, "trf-next", "")
	ended := named(operations.DemandJobCompleted, 92, "trf-next", "succeeded")
	taken := named(operations.DemandJobCompleted, 92, "trf-dead", "canceled")
	for name, test := range map[string]struct {
		events []operations.DemandEvent
		guest  operations.State
		status operations.DemandEventKind
		result string
		after  operations.State
	}{
		"start first":     {[]operations.DemandEvent{waits, started, taken}, operations.StateAssigned, operations.DemandJobStarted, "", operations.StateDraining},
		"end first":       {[]operations.DemandEvent{waits, taken, started}, operations.StateAssigned, operations.DemandJobStarted, "", operations.StateDraining},
		"already over":    {[]operations.DemandEvent{waits, started, ended, taken}, operations.StateAssigned, operations.DemandJobCompleted, "succeeded", operations.StateDraining},
		"guest that runs": {[]operations.DemandEvent{waits, started, taken}, operations.StateRunning, operations.DemandJobStarted, "", operations.StateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			store, ctx := testStore(t), context.Background()
			guest := runnerDemandInstance("trf-dead", 93)
			guest.State = test.guest
			if err := store.CreateInstance(ctx, guest); err != nil {
				t.Fatal(err)
			}
			deliverHere(t, store, 1, test.events...)
			for _, event := range test.events {
				if err := store.ProjectDemandEvent(ctx, elsewhereSet, event); err != nil {
					t.Fatal(err)
				}
			}
			record, err := store.DemandRecord(ctx, elsewhereSet, 92)
			if err != nil || record.Status != test.status || record.RunnerName != "trf-next" || record.Result != test.result {
				t.Fatalf("what the next runner did is lost: %+v, %v", record, err)
			}
			if guest, err := store.Instance(ctx, "trf-dead"); err != nil || guest.State != test.after {
				t.Fatalf("dead runner's guest = %s, %v", guest.State, err)
			}
		})
	}
}

func TestADeadRunnerIsNotDrainedWhenItsGuestCannotBeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := testStore(t).drainDeadRunner(ctx, "trf-dead"); !errors.Is(err, context.Canceled) {
		t.Fatalf("an unreadable guest counts as gone: %v", err)
	}
}

// A helping guest runs a job of another node's set. If that job's number is also
// one of a job here, the job here still ends and moves only guests of its own set.
func TestNoEventHereMovesAHelpingGuest(t *testing.T) {
	store, ctx := testStore(t), context.Background()
	helper, own := runnerDemandInstance("trf-helper", 92), runnerDemandInstance("trf-own", 93)
	helper.HelpsSet = 12
	for _, guest := range []operations.Instance{helper, own} {
		if err := store.CreateInstance(ctx, guest); err != nil {
			t.Fatal(err)
		}
	}
	started := named(operations.DemandJobStarted, 92, own.ID, "")
	canceled := demandEvent(operations.DemandJobCompleted, 94)
	deliverHere(t, store, 1, demandEvent(operations.DemandJobAvailable, 93), started, canceled)
	if err := store.ProjectDemandEvent(ctx, elsewhereSet, started); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Instance(ctx, own.ID); err != nil || got.Demand.JobID != 92 {
		t.Fatalf("own guest stands for job %d, %v", got.Demand.JobID, err)
	}
	other := runnerDemandInstance("trf-helper-2", 94)
	other.HelpsSet = 12
	if err := store.CreateInstance(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := store.ProjectDemandEvent(ctx, elsewhereSet, canceled); err != nil {
		t.Fatal(err)
	}
	for _, want := range []operations.Instance{helper, other} {
		if got, err := store.Instance(ctx, want.ID); err != nil || got.Demand != want.Demand || got.State != operations.StateRunning {
			t.Fatalf("%s: job %d, %s, %v", want.ID, got.Demand.JobID, got.State, err)
		}
	}
}
