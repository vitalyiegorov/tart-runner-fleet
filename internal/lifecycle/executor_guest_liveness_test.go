package lifecycle

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// This file is the 2026-08-16 incident (issue #236) at the drain edge.
//
// A `--privileged` container panicked its guest's kernel. `tart list` went on
// reporting the VM running, GitHub went on reporting the job in_progress, and
// the vector was held until GitHub's grace timer expired sixteen to eighteen
// minutes later. The reclaim below is what ends that, and every test here is
// about the two ways it could be wrong: acting on a guest that came back, or
// failing to act at all.

type fixedGuestProbe struct {
	answer domain.GuestLiveness
	asked  int
}

func (p *fixedGuestProbe) Probe(context.Context, string) domain.GuestLiveness {
	p.asked++
	return p.answer
}

func guestDrainFixture(answer domain.GuestLiveness) (DrainExecutor, *memoryState, *fakeVM, *fixedGuestProbe) {
	executor, state, vm, _ := drainFixture(operations.StateDraining)
	state.instance.DrainPhase = operations.DrainPhaseGuestUnresponsive
	probe := &fixedGuestProbe{answer: answer}
	executor.Guest = probe
	return executor, state, vm, probe
}

// The reclaim, end to end: the guest is powered off before deregistration --
// GitHub will not remove a runner it considers busy -- and the vector is
// released without waiting for GitHub to notice anything.
func TestADeadGuestIsStoppedBeforeItsRunnerIsDeregistered(t *testing.T) {
	executor, state, vm, probe := guestDrainFixture(domain.GuestLivenessRefused)
	if err := executor.Execute(context.Background(), operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"}); err != nil {
		t.Fatal(err)
	}
	if probe.asked != 1 {
		t.Fatalf("the drain must re-verify its premise exactly once per attempt; asked %d", probe.asked)
	}
	if state.instance.State != operations.StateDeleted {
		t.Fatalf("state = %s, want the reclaim to complete", state.instance.State)
	}
	calls := *vm.calls
	stopAt, deregisterAt := -1, -1
	// First occurrence only: the deregistering arm stops the guest again, and an
	// idempotent second stop says nothing about the ordering under test.
	for index, call := range calls {
		if call == "stop:trf-small-1" && stopAt < 0 {
			stopAt = index
		}
		if call == "deregister:trf-small-1" && deregisterAt < 0 {
			deregisterAt = index
		}
	}
	if stopAt < 0 || deregisterAt < 0 || stopAt > deregisterAt {
		t.Fatalf("the guest must be stopped before its runner is deregistered; calls = %v", calls)
	}
}

// The false-positive guard at the last possible moment. A guest that answers the
// fresh probe is alive, whatever the accumulator said a tick ago, and the drain
// returns the instance to Running with its job untouched.
func TestAGuestThatAnswersTheFreshProbeIsNotCut(t *testing.T) {
	executor, state, vm, probe := guestDrainFixture(domain.GuestLivenessAlive)
	if err := executor.Execute(context.Background(), operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"}); err != nil {
		t.Fatal(err)
	}
	if probe.asked != 1 || state.instance.State != operations.StateRunning {
		t.Fatalf("a guest that came back must abort the drain; state = %s asked = %d", state.instance.State, probe.asked)
	}
	if len(*vm.calls) != 0 {
		t.Fatalf("nothing may be done to a live guest; calls = %v", *vm.calls)
	}
}

// Evidence the fleet could not read is never permission to end a job. An
// inconclusive probe, and a power nobody could read on a node without one, fail the
// guard and retry.
func TestAPremiseThatCannotBeReVerifiedFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name  string
		build func() (DrainExecutor, *memoryState, *fakeVM)
	}{
		{name: "the probe established nothing", build: func() (DrainExecutor, *memoryState, *fakeVM) {
			executor, state, vm, _ := guestDrainFixture(domain.GuestLivenessUnknown)
			return executor, state, vm
		}},
		{name: "no probe and no power reading", build: func() (DrainExecutor, *memoryState, *fakeVM) {
			executor, state, vm, _ := guestDrainFixture(domain.GuestLivenessRefused)
			executor.Guest, vm.powerUnread = nil, true
			return executor, state, vm
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			executor, state, vm := test.build()
			err := executor.Execute(context.Background(), operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"})
			if err == nil || err.Error() != safeError(StageGuard).Error() {
				t.Fatalf("error = %v, want a retryable guard failure", err)
			}
			reads := func(call string) bool { return call == "power:trf-small-1" }
			if state.instance.State != operations.StateDraining || len(slices.DeleteFunc(*vm.calls, reads)) != 0 {
				t.Fatalf("nothing may be done without fresh evidence; state = %s calls = %v", state.instance.State, *vm.calls)
			}
		})
	}
}

// Issue #478: a release that no longer probes can inherit this reclaim from one that
// did. The VM's power decides it, or the drain would retry for hours.
func TestANodeWithoutAProbeSettlesAnInheritedReclaimByPower(t *testing.T) {
	for power, want := range map[domain.InstancePower]domain.InstanceState{
		domain.InstancePowerStopped: operations.StateDeleted,
		domain.InstancePowerRunning: operations.StateRunning,
	} {
		executor, state, vm, _ := guestDrainFixture(domain.GuestLivenessRefused)
		executor.Guest, vm.power = nil, power
		if err := executor.Execute(context.Background(), operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"}); err != nil {
			t.Fatalf("%s: %v", power, err)
		}
		if state.instance.State != want {
			t.Errorf("%s: state = %s, want %s", power, state.instance.State, want)
		}
	}
}

// GitHub calls the runner busy for as long as its own grace timer runs, and that
// is exactly the sixteen to eighteen minutes this reclaim exists to beat. A
// busy refusal must not abort it, or the reclaim is unreachable by construction.
func TestGitHubCallingTheDeadGuestBusyDoesNotAbortTheReclaim(t *testing.T) {
	executor, state, _, _ := guestDrainFixture(domain.GuestLivenessRefused)
	control := executor.Control.(*fakeDrainControl)
	control.busy = true
	control.deregisterErr = errors.New("runner is busy")
	err := executor.Execute(context.Background(), operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"})
	if err == nil {
		t.Fatal("a refused deregistration must still be a failure")
	}
	if state.instance.State != operations.StateDraining {
		t.Fatalf("state = %s, want the reclaim to keep retrying rather than abort to running", state.instance.State)
	}
}

// The stop that ends the job climbs ADR 0039's ladder like every other decided
// drain. Without it the reclaim can be refused forever by the same wedged guest
// it was created to remove, which is the wall issue #233 documented.
func TestADeadGuestReclaimClimbsTheStopLadder(t *testing.T) {
	executor, state, vm, _ := guestDrainFixture(domain.GuestLivenessRefused)
	vm.stopErr = errWedgedGuest
	operation := stopFailure()
	operation.Attempts = GracefulStopAttempts
	operation.LastError = (stageError{stage: StageStop, stopAttempts: operation.Attempts}).Error()
	if err := executor.Execute(context.Background(), operation); err != nil {
		t.Fatal(err)
	}
	if got := (*vm.calls)[0]; got != "terminate:trf-small-1" {
		t.Fatalf("first call = %q, want the reclaim to force the dead guest off", got)
	}
	if state.instance.State != operations.StateDeleted {
		t.Fatalf("state = %s, want the reclaim to complete", state.instance.State)
	}
}

// A dead guest can also be a wedged one — a panicked kernel is under no
// obligation to answer a power-off either. The reclaim then fails at the stop
// step and retries, holding its state, exactly as every other decided drain does
// while it climbs.
func TestADeadGuestThatAlsoRefusesToStopFailsAtTheStopStep(t *testing.T) {
	executor, state, vm, _ := guestDrainFixture(domain.GuestLivenessRefused)
	vm.stopErr, vm.terminateErr, vm.destroyErr = errWedgedGuest, errWedgedGuest, errWedgedGuest
	err := executor.Execute(context.Background(), stopFailure())
	if err == nil || FailureCode(err.Error()) != string(StageStop) {
		t.Fatalf("error = %v, want a bounded stop-stage failure", err)
	}
	if state.instance.State != operations.StateDraining {
		t.Fatalf("state = %s, want the reclaim to stay where it failed", state.instance.State)
	}
}

// A reclaim that has already powered its guest off completes on the retry, and
// never returns the instance to Running on the way.
//
// This is the composition the 2026-08-17 nightly sweep found violated -- in the
// SIMULATOR, not here. The harness answered the probe from a silent-guest flag
// that the reclaim's own stop cleared, so a guest read ALIVE one tick after being
// killed, the drain aborted, and the instance came back to Running holding a
// vector the scheduler had already committed to a replacement. That is a
// conservation violation and not merely an untidy state: the moment the stop
// lands, the instance is Draining with a powered-off VM, which is exactly what
// domain.ConsumesHostResources reads as the vector having come back.
//
// The fleet is safe because a stopped guest REFUSES the probe -- `exec <instance>
// true` fails against the control socket rather than against the probe's own
// deadline, which daemon.execGuestProbe classifies as Refused (pinned by
// TestTheGuestProbeClassifiesRefusalSeparatelyFromSlowness). That dependency is
// load-bearing and worth naming: the phase re-probes at the top of EVERY attempt
// and has no memory of having stopped the guest already, so it is the probe's
// answer, not an ordering guard, that keeps a retried reclaim from resurrecting
// its own corpse. The `stopsItsGuestFirst` withholding covers only the
// deregister-refusal abort further down.
func TestAReclaimThatAlreadyStoppedItsGuestCompletesOnRetry(t *testing.T) {
	executor, state, vm, probe := guestDrainFixture(domain.GuestLivenessRefused)
	// The first attempt stops the guest and is then refused at the deregister step,
	// exactly as GitHub refuses a runner it still calls busy. The operation retries.
	control := executor.Control.(*fakeDrainControl)
	control.busy = true
	control.deregisterErr = errors.New("runner is busy")
	operation := operations.Operation{Kind: OperationDrain, ResourceID: "trf-small-1"}
	if err := executor.Execute(context.Background(), operation); err == nil {
		t.Fatal("a refused deregistration must still be a failure")
	}
	stopped := false
	for _, call := range *vm.calls {
		if call == "stop:trf-small-1" {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("the first attempt must have stopped the guest; calls = %v", *vm.calls)
	}
	if state.instance.State != operations.StateDraining {
		t.Fatalf("state = %s, want the reclaim to hold its place for the retry", state.instance.State)
	}
	// The retry, with the guest now provably powered off. It re-probes, and because
	// a stopped guest refuses, it proceeds rather than returning to Running.
	control.deregisterErr = nil
	if err := executor.Execute(context.Background(), operation); err != nil {
		t.Fatal(err)
	}
	if state.instance.State != operations.StateDeleted {
		t.Fatalf("state = %s, want the retried reclaim to complete", state.instance.State)
	}
	if probe.asked != 2 {
		t.Fatalf("the drain must re-verify its premise once per attempt; asked %d", probe.asked)
	}
}

// Deletion confirmation must not wait for a job-completion event that will never
// arrive: the machine that would have reported it stopped executing minutes ago.
func TestTheReclaimedPhasesDeriveInactivityFromRunnerAbsence(t *testing.T) {
	for phase, want := range map[int]bool{
		operations.DrainPhaseStoppedRecovery:   true,
		operations.DrainPhaseStalledAssignment: true,
		operations.DrainPhaseLingeringRunner:   true,
		operations.DrainPhaseOccupancyBudget:   true,
		operations.DrainPhaseGuestUnresponsive: true,
		operations.DrainPhaseProvisionStalled:  true,
		operations.DrainPhaseInactiveRecovery:  false,
		1 /* the ordinary event drain */ :      false,
	} {
		if got := derivesInactivityFromRunnerAbsence(phase); got != want {
			t.Fatalf("derivesInactivityFromRunnerAbsence(%d) = %v, want %v", phase, got, want)
		}
	}
	for phase, want := range map[int]bool{
		operations.DrainPhaseOccupancyBudget:   true,
		operations.DrainPhaseGuestUnresponsive: true,
		operations.DrainPhaseLingeringRunner:   false,
		1:                                      false,
	} {
		if got := stopsItsGuestFirst(phase); got != want {
			t.Fatalf("stopsItsGuestFirst(%d) = %v, want %v", phase, got, want)
		}
	}
}
