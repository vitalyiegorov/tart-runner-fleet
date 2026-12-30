package lifecycle

import (
	"context"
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

// A new runner registered while the row still names the old one would be ended by
// the wrong ID after a crash.
func TestNoRunnerIsRegisteredWhileTheOldIDStays(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, state.recordErr = 41, operations.ErrConflict
	expectStage(t, executor.Execute(context.Background(), provisionSmall), StagePersist, state, operations.StateReachable)
	if want := []string{"remove:trf-small-1:41"}; !reflect.DeepEqual(*registration.calls, want) {
		t.Fatalf("calls=%#v want=%#v", *registration.calls, want)
	}
}

func TestARetryReplacesTheRunnerOfAFailedBootstrap(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, registration.secret = 41, registeredSecret(42)
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:trf-small-1:41", "acquire:trf-small-1:_work", "bootstrap:trf-small-1"}
	if !reflect.DeepEqual(*registration.calls, want) || state.instance.RunnerID != 42 || state.instance.State != operations.StateAssigned {
		t.Fatalf("calls=%#v state=%s runner=%d", *registration.calls, state.instance.State, state.instance.RunnerID)
	}
}

// A container outlives its runner, so one that got a configuration may have run a job
// that left no trace. It is drained, and its job gets a new guest (ADR 0010, issue #617).
func TestARetryReplacesAContainerThatMayHaveRunAJob(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	executor.ContainerGuest, state.instance.RunnerID, state.recordErr = true, 41, operations.ErrConflict
	expectStage(t, executor.Execute(context.Background(), provisionSmall), StagePersist, state, operations.StateReachable)
	state.recordErr = nil
	replaced := ""
	executor.OnReplace = func(instance operations.Instance, failure string) { replaced = instance.ID + ": " + failure }
	retry := provisionSmall
	retry.LastError = "bootstrap failed"
	if err := executor.Execute(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:trf-small-1:41", "remove:trf-small-1:41"}
	if !reflect.DeepEqual(*registration.calls, want) || state.instance.State != operations.StateDraining || state.instance.RunnerID != 41 || replaced != "trf-small-1: bootstrap failed" {
		t.Fatalf("calls=%#v state=%s runner=%d reported=%q", *registration.calls, state.instance.State, state.instance.RunnerID, replaced)
	}
}

// GitHub's removal decides, not the fleet's record: that may still name a job whose
// completion was lost, and would hold the used container for hours.
func TestAStaleJobDoesNotKeepAUsedContainer(t *testing.T) {
	executor, state, _, control := stalledProvisionDrain()
	state.instance.RunnerID, control.busy, control.deregisterErr = 41, true, scaleset.JobStillRunningError
	drain := operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"}
	if err := executor.Execute(context.Background(), drain); err == nil || state.instance.State != operations.StateDraining {
		t.Fatalf("a working runner: %v, state = %s", err, state.instance.State)
	}
	control.deregisterErr = nil
	if err := executor.Execute(context.Background(), drain); err != nil || state.instance.State != operations.StateDeleted {
		t.Fatalf("a removed runner: %v, state = %s", err, state.instance.State)
	}
}

// The guest checks its capabilities before it reads the configuration, so a refusal
// proves that no runner started there.
func TestAContainerThatRefusedItsCapabilitiesIsUsedAgain(t *testing.T) {
	executor, state, _, registration, _, bootstrap := provisionFixture(operations.StateReachable)
	executor.ContainerGuest, registration.secret = true, registeredSecret(41)
	bootstrap.err = stageError{stage: StageBootstrap, reason: ReasonGuestCapabilityMissing}
	if err := executor.Execute(context.Background(), provisionSmall); err == nil || state.instance.State != operations.StateReachable || state.instance.RunnerID != 0 {
		t.Fatalf("refused = %v, state=%s runner=%d", err, state.instance.State, state.instance.RunnerID)
	}
	bootstrap.err, registration.secret = nil, registeredSecret(42)
	if err := executor.Execute(context.Background(), provisionSmall); err != nil || state.instance.State != operations.StateAssigned || state.instance.RunnerID != 42 {
		t.Fatalf("retry = %v, state=%s runner=%d", err, state.instance.State, state.instance.RunnerID)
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
	source.err = nil
	if err := drain.Execute(context.Background(), operation); err != nil || state.instance.State != operations.StateDeleted {
		t.Fatalf("drain after the job = %v, state %s", err, state.instance.State)
	}
}

// A lookup that missed a runner without a stored ID let the guest stop. The
// lookups that follow find the runner again, and the drain must still end.
func TestADrainRemovesARunnerItsFirstLookupMissed(t *testing.T) {
	state := &memoryState{instance: lifecycleInstance(operations.StateStopping)}
	state.instance.RunnerID = 0
	source := &fakeScaleControl{registered: true}
	router := ControlRouter{State: state, Demand: fakeDemandReader{record: operations.DemandRecord{Status: operations.DemandJobCompleted}},
		Sources: map[SourceKey]SourceBinding{{Repo: state.instance.Repo, Profile: state.instance.Profile}: {StoreKey: 3, Source: source}}}
	calls := []string{}
	drain := DrainExecutor{State: state, VM: fakeVM{calls: &calls}, Control: router}
	operation := operations.Operation{Kind: OperationDrain, ResourceID: state.instance.ID}
	if err := drain.Execute(context.Background(), operation); err != nil || state.instance.State != operations.StateDeleted {
		t.Fatalf("drain = %v, state %s", err, state.instance.State)
	}
	source.registered, source.err = true, scaleset.JobStillRunningError
	state.instance.State, state.changes = operations.StateStopping, nil
	expectStage(t, drain.Execute(context.Background(), operation), StageDeregister, state, operations.StateStopping)
}

// The inventory asks for confirmations on every tick, in shadow mode too, and the
// row can start draining between its read and that question.
func TestAConfirmationNeverRemovesARunner(t *testing.T) {
	state := &memoryState{instance: lifecycleInstance(operations.StateDraining)}
	state.instance.RunnerID = 41
	source := &fakeScaleControl{registered: true}
	router := ControlRouter{State: state, Demand: fakeDemandReader{record: operations.DemandRecord{Status: operations.DemandJobStarted}},
		Sources: map[SourceKey]SourceBinding{{Repo: state.instance.Repo, Profile: state.instance.Profile}: {StoreKey: 3, Source: source}}}
	confirmation, err := router.ConfirmDeletion(context.Background(), state.instance.ID)
	if err != nil || confirmation.RunnerInactive || source.deregister != 0 {
		t.Fatalf("confirmation = %+v, %v; removals = %d", confirmation, err, source.deregister)
	}
}
