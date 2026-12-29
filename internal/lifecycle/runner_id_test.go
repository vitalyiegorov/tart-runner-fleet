package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

func registeredSecret(id int64) *githubscaleset.JITSecret {
	secret := githubscaleset.NewJITSecret("jit")
	secret.RunnerID = id
	return secret
}

var provisionSmall = operations.Operation{Kind: OperationProvision, ResourceID: "trf-small-1"}

// storedAtBootstrap notes which runner ID was durable when the guest received
// its configuration.
type storedAtBootstrap struct {
	fakeBootstrap
	state  *memoryState
	stored *int64
}

func (b storedAtBootstrap) Bootstrap(ctx context.Context, name string, secret *githubscaleset.JITSecret, capabilities []string) error {
	*b.stored = b.state.instance.RunnerID
	return b.fakeBootstrap.Bootstrap(ctx, name, secret, capabilities)
}

func TestTheRunnerIDIsStoredBeforeTheGuestGetsItsConfiguration(t *testing.T) {
	executor, state, _, registration, _, bootstrap := provisionFixture(operations.StateReachable)
	registration.secret = registeredSecret(41)
	stored := int64(0)
	executor.Bootstrap = storedAtBootstrap{fakeBootstrap: *bootstrap, state: state, stored: &stored}
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	if stored != 41 || state.instance.State != operations.StateAssigned {
		t.Fatalf("ID at bootstrap = %d, state = %s", stored, state.instance.State)
	}
	// The ID is the proof of registration, so nothing asks for the name again.
	if want := []string{"remove:trf-small-1:0", "acquire:trf-small-1:_work", "bootstrap:trf-small-1"}; !reflect.DeepEqual(*registration.calls, want) {
		t.Fatalf("calls=%#v want=%#v", *registration.calls, want)
	}
}

func TestAnIDThatCannotBeStoredKeepsTheConfigurationFromTheGuest(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	registration.secret, state.recordErr = registeredSecret(41), operations.ErrConflict
	err := executor.Execute(context.Background(), provisionSmall)
	expectStage(t, err, StagePersist, state, operations.StateReachable)
	if want := []string{"remove:trf-small-1:0", "acquire:trf-small-1:_work"}; !reflect.DeepEqual(*registration.calls, want) || registration.secret.Reveal() != "" {
		t.Fatalf("calls=%#v, configuration destroyed=%v", *registration.calls, registration.secret.Reveal() == "")
	}
}

func TestARetryReplacesTheRunnerOfAFailedBootstrap(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, registration.secret = 41, registeredSecret(42)
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:trf-small-1:41", "remove:trf-small-1:0", "acquire:trf-small-1:_work", "bootstrap:trf-small-1"}
	if !reflect.DeepEqual(*registration.calls, want) || state.instance.RunnerID != 42 || state.instance.State != operations.StateAssigned {
		t.Fatalf("calls=%#v state=%s runner=%d", *registration.calls, state.instance.State, state.instance.RunnerID)
	}
}

func TestARetryLeavesARunnerThatAlreadyWorks(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, registration.resetErr = 41, scaleset.JobStillRunningError
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*registration.calls, []string{"remove:trf-small-1:41"}) || state.instance.RunnerID != 41 || state.instance.State != operations.StateAssigned {
		t.Fatalf("calls=%#v state=%s runner=%d", *registration.calls, state.instance.State, state.instance.RunnerID)
	}
}

func TestADrainAsksGitHubToRemoveTheRunnerByItsID(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	state := &memoryState{instance: lifecycleInstance(operations.StateDraining)}
	state.instance.RunnerID = 41
	// The lookup by name wrongly finds nothing and the fleet's own record says the
	// demand completed; the job that runs is one the fleet has not heard of.
	source := &fakeScaleControl{err: scaleset.JobStillRunningError}
	router := ControlRouter{State: state, Demand: fakeDemandReader{record: operations.DemandRecord{Status: operations.DemandJobCompleted}},
		Sources: map[SourceKey]SourceBinding{{Repo: state.instance.Repo, Profile: state.instance.Profile}: {StoreKey: 3, Source: source}},
		Now:     func() time.Time { return now }}
	calls := []string{}
	drain := DrainExecutor{State: state, VM: fakeVM{calls: &calls}, Control: router, Now: router.Now}
	operation := operations.Operation{Kind: OperationDrain, ResourceID: state.instance.ID}
	err := drain.Execute(context.Background(), operation)
	expectStage(t, err, StageDeregister, state, operations.StateDraining)
	if len(calls) != 0 || source.removedID != 41 {
		t.Fatalf("a working guest was touched: %v, asked for runner %d", calls, source.removedID)
	}
	if _, err := router.ConfirmDeletion(context.Background(), state.instance.ID); !errors.Is(err, scaleset.JobStillRunningError) {
		t.Fatalf("confirmation beside a running job = %v", err)
	}
	source.err = nil
	if err := drain.Execute(context.Background(), operation); err != nil || state.instance.State != operations.StateDeleted {
		t.Fatalf("drain after the job = %v, state %s", err, state.instance.State)
	}
}

// The inventory asks for a confirmation of every working guest on every tick.
// Outside a drain that question must never remove anything.
func TestAConfirmationOutsideADrainRemovesNothing(t *testing.T) {
	state := &memoryState{instance: lifecycleInstance(operations.StateRunning)}
	state.instance.RunnerID = 41
	source := &fakeScaleControl{registered: true}
	router := ControlRouter{State: state, Demand: fakeDemandReader{record: operations.DemandRecord{Status: operations.DemandJobStarted}},
		Sources: map[SourceKey]SourceBinding{{Repo: state.instance.Repo, Profile: state.instance.Profile}: {StoreKey: 3, Source: source}}}
	confirmation, err := router.ConfirmDeletion(context.Background(), state.instance.ID)
	if err != nil || confirmation.RunnerInactive || source.deregister != 0 {
		t.Fatalf("confirmation = %+v, %v; removals = %d", confirmation, err, source.deregister)
	}
}
