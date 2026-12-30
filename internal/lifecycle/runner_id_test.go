package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	if want := []string{"remove:trf-small-1:41", "took-job:trf-small-1"}; !reflect.DeepEqual(*registration.calls, want) {
		t.Fatalf("calls=%#v want=%#v", *registration.calls, want)
	}
}

func TestARetryReplacesTheRunnerOfAFailedBootstrap(t *testing.T) {
	executor, state, _, registration, _, _ := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, registration.secret = 41, registeredSecret(42)
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:trf-small-1:41", "took-job:trf-small-1", "acquire:trf-small-1:_work", "bootstrap:trf-small-1"}
	if !reflect.DeepEqual(*registration.calls, want) || state.instance.RunnerID != 42 || state.instance.State != operations.StateAssigned {
		t.Fatalf("calls=%#v state=%s runner=%d", *registration.calls, state.instance.State, state.instance.RunnerID)
	}
}

// A container stays up after its runner's job, so a retry after a crash would find
// it ready for another one (ADR 0010, issue #617).
func TestAGuestThatTookAJobGetsNoSecondRunner(t *testing.T) {
	executor, state, _, registration, _, bootstrap := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, bootstrap.tookJob = 41, true
	if err := executor.Execute(context.Background(), provisionSmall); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:trf-small-1:41", "took-job:trf-small-1"}
	if !reflect.DeepEqual(*registration.calls, want) || state.instance.RunnerID != 41 || state.instance.State != operations.StateAssigned {
		t.Fatalf("calls=%#v state=%s runner=%d", *registration.calls, state.instance.State, state.instance.RunnerID)
	}
}

func TestAGuestThatDoesNotAnswerGetsNoSecondRunner(t *testing.T) {
	executor, state, _, registration, _, bootstrap := provisionFixture(operations.StateReachable)
	state.instance.RunnerID, bootstrap.guestErr = 41, errors.New("no answer")
	expectStage(t, executor.Execute(context.Background(), provisionSmall), StageBootstrap, state, operations.StateReachable)
	if want := []string{"remove:trf-small-1:41", "took-job:trf-small-1"}; !reflect.DeepEqual(*registration.calls, want) || state.instance.RunnerID != 41 {
		t.Fatalf("calls=%#v runner=%d", *registration.calls, state.instance.RunnerID)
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

// The script really runs, in a home as GitHub's runner leaves it.
func TestAContainerThatTookAJobIsToldByTheRunnersLog(t *testing.T) {
	guest := newGuestShell(t)
	container := StdinBootstrapper{Runner: guest, ContainerGuest: true}
	expect := func(step string, want bool) {
		t.Helper()
		if took, err := container.TookJob(context.Background(), "trf-small-1"); took != want || err != nil {
			t.Fatalf("%s: took a job = %v, %v", step, took, err)
		}
	}
	runner := filepath.Join(guest.home, "actions-runner")
	if err := os.MkdirAll(runner, 0o700); err != nil {
		t.Fatal(err)
	}
	expect("no logs yet", false)
	logs := filepath.Join(runner, "_diag")
	if err := os.Mkdir(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		log  string
		took bool
	}{{"Runner_20261230-132626-utc.log", false}, {"Worker_20261230-132632-utc.log", true}} {
		if err := os.WriteFile(filepath.Join(logs, step.log), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		expect(step.log, step.took)
	}
	if took, err := (StdinBootstrapper{Runner: guest}).TookJob(context.Background(), "trf-small-1"); took || err != nil {
		t.Fatalf("a virtual machine was asked: %v, %v", took, err)
	}
}

func TestAnUnreadableContainerIsNotAnUnusedOne(t *testing.T) {
	for name, bootstrap := range map[string]StdinBootstrapper{
		"podman failed":     {Runner: &captureStdin{err: failing(125)}, ContainerGuest: true},
		"no such directory": {Runner: newGuestShell(t), ContainerGuest: true},
		"no runner":         {ContainerGuest: true},
	} {
		if took, err := bootstrap.TookJob(context.Background(), "trf-small-1"); took || err == nil {
			t.Errorf("%s: took a job = %v, %v", name, took, err)
		}
	}
}
