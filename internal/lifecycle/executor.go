// Package lifecycle executes one owned runner's external lifecycle while
// keeping state persistence and every external system behind narrow ports.
package lifecycle

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/guestbootstrap"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

const (
	// OperationProvision and OperationDrain intentionally match the durable
	// operation kinds emitted by reconcile.Controller today.
	OperationProvision = "clone"
	OperationDrain     = "deregister"
	defaultWorkFolder  = "_work"
	bootstrapHelper    = "/usr/local/libexec/tart-runner-fleet-bootstrap"
	maxJITBytes        = 1 << 20
)

// Stage is a bounded, non-secret failure code suitable for durable state and
// logs. Raw adapter errors must never be persisted because a child process may
// reflect credential material in its output.
type Stage string

const (
	StageClone      Stage = "clone"
	StageStart      Stage = "start"
	StageReady      Stage = "ready"
	StageAcquire    Stage = "acquire_jit"
	StageBootstrap  Stage = "bootstrap"
	StageRegister   Stage = "register"
	StageGuard      Stage = "drain_guard"
	StageDeregister Stage = "deregister"
	StageConfirm    Stage = "confirm_inactive"
	StageStop       Stage = "stop"
	StageDelete     Stage = "delete"
	StagePersist    Stage = "persist"
)

// stageError is the only failure shape a lifecycle operation persists. The
// optional reason is a closed-vocabulary runner-administration code, never
// upstream text: a durable operation row and the operator API both render it.
type stageError struct {
	stage        Stage
	reason       string
	stopAttempts int
	// exhausted marks a failure no further attempt can change. It travels as a Go
	// error, while FailureCode keeps the public closed vocabulary unchanged.
	// The bounded stop-attempt metadata is internal durable progress only.
	exhausted bool
}

func (e stageError) Error() string {
	if e.stage == StageStop && e.stopAttempts > 0 {
		return "runner lifecycle failed at stop (attempt " + strconv.Itoa(e.stopAttempts) + ")"
	}
	if e.reason == "" {
		return "runner lifecycle failed at " + string(e.stage)
	}
	return "runner lifecycle failed at " + string(e.stage) + " (" + e.reason + ")"
}

// Unwrap exposes an exhausted ladder as operations.ErrExhausted, which is what
// the durable worker parks on rather than retries.
func (e stageError) Unwrap() error {
	if e.exhausted {
		return operations.ErrExhausted
	}
	return nil
}

// FailureReason exposes the bounded diagnostic to programmatic callers, exactly
// as githubscaleset.SessionFailure does for the ingest path. An unrecognized
// reason is withheld rather than surfaced.
func (e stageError) FailureReason() string {
	if !githubscaleset.ValidRunnerFailureReason(e.reason) && !ValidBootstrapFailureReason(e.reason) {
		return ""
	}
	return e.reason
}

// CodeUnclassified is the withheld code for a durable failure string outside the
// closed vocabulary, so telemetry can aggregate failures without ever echoing
// stored text (an executor panic message, for instance).
const CodeUnclassified = "unclassified"

var failureStages = [...]Stage{StageClone, StageStart, StageReady, StageAcquire, StageBootstrap, StageRegister,
	StageGuard, StageDeregister, StageConfirm, StageStop, StageDelete, StagePersist}

// FailureCode maps a persisted lifecycle failure back to exactly one closed
// code, either "<stage>" or "<stage>:<reason>". It is total by exact match, so
// nothing an executor did not author can reach an operator surface.
func FailureCode(persisted string) string {
	for n := 1; n <= GracefulStopAttempts+ForcedStopAttempts+DestructiveStopAttempts; n++ {
		if persisted == (stageError{stage: StageStop, stopAttempts: n}).Error() {
			return string(StageStop)
		}
	}
	for _, stage := range failureStages {
		if persisted == (stageError{stage: stage}).Error() {
			return string(stage)
		}
		for _, reason := range append(githubscaleset.RunnerFailureReasons(), BootstrapFailureReasons()...) {
			if persisted == (stageError{stage: stage, reason: reason}).Error() {
				return string(stage) + ":" + reason
			}
		}
	}
	return CodeUnclassified
}

// StateChange is a compare-and-swap request. Implementations must atomically
// check both the state and version; the executor never assumes direct mutation
// is safe.
type StateChange struct {
	InstanceID      string
	ExpectedState   operations.State
	ExpectedVersion int64
	NextState       operations.State
	FailureCode     string
	// Settles is the claimed operation this change ends, with Outcome as its
	// closed-vocabulary result. The store completes it in the same transaction,
	// records no effect, and refuses the whole change unless the operation is
	// still claimed by its lease owner. A drain abort uses it: the rollback and
	// the end of the drain are one fact, and on 2026-10-28 a lost second write
	// left a drain retrying a state conflict against a running instance (#447).
	// A zero Settles ends nothing.
	Settles operations.Operation
	Outcome string
}

type StateStore interface {
	Instance(context.Context, string) (operations.Instance, error)
	Advance(context.Context, StateChange) (operations.Instance, error)
	// RecordRunner stores the ID of the runner GitHub registered for the instance,
	// or clears it with zero, if the instance is still in the given state and
	// version. It is no lifecycle change: neither the version nor the time the
	// provisioning deadline reads moves.
	RecordRunner(ctx context.Context, instance operations.Instance, runnerID int64) (operations.Instance, error)
}

// VMControl is the slice of executor.Backend one runner's lifecycle needs: the
// mutating verbs and the power observation, and nothing that enumerates the
// host. Every executor.Backend satisfies it — tests/contract pins that — so the
// node's backend is chosen once in internal/daemon and never named here.
type VMControl interface {
	Create(context.Context, executor.InstanceSpec) error
	Start(context.Context, string, operations.Ownership) error
	Stop(context.Context, string, operations.Ownership) error
	// Terminate and Destroy are the second and third rungs of the stop ladder a
	// drain climbs when its guest will not power itself down (ADR 0039).
	Terminate(context.Context, string, operations.Ownership) error
	Destroy(context.Context, string, operations.Ownership) error
	Delete(context.Context, string, operations.Ownership) error
	// Power reports the VM's current power state. Recovery drains re-verify
	// their premise against this before every destructive step, which is why it
	// must be able to answer "I could not tell": on 2026-08-19 it answered
	// "powered off" thirty times for a VM whose configuration the backend could
	// not open, and every one of those answers was permission to deregister a
	// runner executing a job (issue #252).
	Power(context.Context, string) (domain.InstancePower, error)
}

type Readiness interface {
	Wait(context.Context, operations.Instance) error
}

type Registration interface {
	Deregister(context.Context, operations.Instance) error
	AcquireAndGenerateJIT(context.Context, int64, string, string) (*githubscaleset.JITSecret, error)
}

// Bootstrapper starts the preinstalled runner inside one guest. The final
// argument is what the assigned scale sets require of that guest's image; an
// empty list is every guest that predates issue #202 and produces exactly the
// argument vector it always did.
type Bootstrapper interface {
	Bootstrap(context.Context, string, *githubscaleset.JITSecret, []string) error
	// TookJob tells whether a runner in this guest ever took a job.
	TookJob(context.Context, string) (bool, error)
}

// DrainControl must derive both answers from fresh GitHub runner/job state.
// Deregister is required to be idempotent for an already absent runner.
type DrainControl interface {
	SafeToDeregister(context.Context, operations.Instance) (bool, error)
	Deregister(context.Context, operations.Instance) error
	ConfirmDeletion(context.Context, string) (operations.DeletionConfirmation, error)
	// RunnerRegistered reports whether the instance's runner is currently
	// registered on GitHub, without folding in demand state.
	RunnerRegistered(context.Context, operations.Instance) (bool, error)
	// RunnerBusy reports whether fresh evidence shows a workflow job executing on
	// this instance's RUNNER, whichever demand GitHub brokered to it. It is
	// deliberately not keyed by the demand the VM was spawned for: scale-set
	// brokering is decoupled from the fleet's demand-keyed spawning, so a runner
	// spawned for demand X may be executing a different matching job Y, and
	// "demand X completed" then says nothing about whether the runner is idle.
	RunnerBusy(context.Context, operations.Instance) (bool, error)
	// StartUnattributed reports whether the demand the VM was spawned for is
	// executing (exactly JobStarted) with no runner name recorded. RunnerBusy
	// keys on the runner name, so such a start is invisible to it, yet nothing
	// proves it is not on this runner. Recovery guards treat it as unreadable
	// evidence (ADR 0074).
	StartUnattributed(context.Context, operations.Instance) (bool, error)
}

// ProvisionExecutor is a restartable state machine. One durable outbox
// operation remains incomplete until the guest has its runner configuration;
// after a crash, the durable instance state selects the first effect that still
// needs observing.
type ProvisionExecutor struct {
	State        StateStore
	VM           VMControl
	Ready        Readiness
	Registration Registration
	Bootstrap    Bootstrapper
	Bases        map[domain.Platform]string
	DiskGiB      map[domain.ProfileID]int
	// Capabilities is what each profile's scale sets require of the guest image.
	// The instance carries its profile, not its scale set, and a profile may be
	// exposed by more than one scope, so this is the union over every scale set
	// routed to that profile — the conservative answer, and the only one derivable
	// from what an instance records.
	Capabilities map[domain.ProfileID][]string
	WorkFolder   string
}

func (e ProvisionExecutor) Execute(ctx context.Context, operation operations.Operation) error {
	if e.State == nil || operation.Kind != OperationProvision || operation.ResourceID == "" {
		return operations.ErrInvalid
	}
	instance, err := e.State.Instance(ctx, operation.ResourceID)
	if err != nil {
		return safeError(StagePersist)
	}
	if err := validateOwned(instance, operation.ResourceID); err != nil {
		return err
	}
	for range 8 { // six states plus a strict corruption guard
		if err := ctx.Err(); err != nil {
			return err
		}
		switch instance.State {
		case operations.StateAssigned, operations.StateRunning:
			return nil
		case operations.StateDraining, operations.StateDeregistering, operations.StateStopping, operations.StateDeleted:
			// A demand completion may supersede provisioning before the guest
			// registers. Completing the provision effect releases only its
			// explicitly dependent cleanup operation; it never resurrects work.
			return nil
		case operations.StateOnlineIdle:
			// Every provision operation owns one concrete GitHub job demand. A
			// registered JIT runner is therefore already reserved, never warm
			// idle capacity. Repair legacy persisted online_idle instances before
			// the scheduler can mistake them for drainable handoff capacity.
			instance, err = e.advance(ctx, instance, operations.StateAssigned)
		case operations.StateFailed:
			// A failed lifecycle must never complete its outbox effect: doing so
			// would release dependent operations as if provisioning succeeded.
			return safeError(StagePersist)
		case operations.StatePlanned:
			image := e.Bases[instance.Platform]
			// The image is validated by the neutral rule, not by the instance-name
			// grammar it used to share with Tart: on a container node it is an OCI
			// reference, whose slashes and colons an instance name forbids. What a
			// valid image *is* beyond that is the backend's own question, and
			// internal/lifecycle is not allowed to have an opinion about it
			// (ADR 0034, amendment for issue #139).
			if e.VM == nil || domain.ValidateImageReference(image) != nil {
				return e.fail(ctx, instance, StageClone)
			}
			if err := e.VM.Create(ctx, executor.InstanceSpec{
				Name: instance.ID, Image: image, CPU: instance.Resources.CPU, MemoryMB: instance.Resources.MemoryMB,
				DiskGB: e.DiskGiB[instance.Profile], Ownership: instance.Ownership,
			}); err != nil {
				return e.fail(ctx, instance, StageClone)
			}
			instance, err = e.advance(ctx, instance, operations.StateCloning)
		case operations.StateCloning:
			if e.VM == nil {
				return e.fail(ctx, instance, StageStart)
			}
			if err := e.VM.Start(ctx, instance.ID, instance.Ownership); err != nil {
				return e.fail(ctx, instance, StageStart)
			}
			instance, err = e.advance(ctx, instance, operations.StateBooting)
		case operations.StateBooting:
			if e.Ready == nil {
				return e.fail(ctx, instance, StageReady)
			}
			if err := e.Ready.Wait(ctx, instance); err != nil {
				return e.fail(ctx, instance, StageReady)
			}
			instance, err = e.advance(ctx, instance, operations.StateReachable)
		case operations.StateReachable:
			if e.Registration == nil || e.Bootstrap == nil {
				return e.fail(ctx, instance, StageAcquire)
			}
			// GenerateJIT creates a broker-side runner record before the guest
			// listener starts. A Reachable instance therefore cannot trust the
			// record of a crashed or failed bootstrap; it replaces it, unless GitHub
			// already gave that runner a job: then the bootstrap did succeed.
			if removeErr := e.Registration.Deregister(ctx, instance); removeErr != nil {
				if githubscaleset.RunnerFailureDetail(removeErr) != githubscaleset.ReasonRunnerBusy {
					return e.fail(ctx, instance, StageRegister)
				}
				instance, err = e.advance(ctx, instance, operations.StateRegistering)
				break
			}
			// The old runner takes no job from here on, but it may have finished one:
			// GitHub answers the removal of a gone runner like that of an idle one. A
			// guest serves one job (ADR 0010), so this one only waits for its end.
			//
			// Cleared before the next registration, so that a crash which loses the new
			// ID leaves a row that looks for its runner by name.
			if instance.RunnerID > 0 {
				tookJob, guestErr := e.Bootstrap.TookJob(ctx, instance.ID)
				if guestErr != nil {
					return e.fail(ctx, instance, StageBootstrap)
				}
				if tookJob {
					instance, err = e.advance(ctx, instance, operations.StateRegistering)
					break
				}
				if instance, err = e.State.RecordRunner(ctx, instance, 0); err != nil {
					return safeError(StagePersist)
				}
			}
			secret, acquireErr := e.Registration.AcquireAndGenerateJIT(ctx, instance.Demand.JobID, instance.ID, e.workFolder())
			if acquireErr != nil || secret == nil || secret.Reveal() == "" {
				if secret != nil {
					secret.Destroy()
				}
				return e.fail(ctx, instance, StageAcquire)
			}
			// The ID is durable before the guest can take a job, so from its first job
			// to its removal the runner is only ever ended by it (ADR 0115).
			if instance, err = e.State.RecordRunner(ctx, instance, secret.RunnerID); err != nil {
				secret.Destroy()
				return safeError(StagePersist)
			}
			bootstrapErr := e.Bootstrap.Bootstrap(ctx, instance.ID, secret, e.Capabilities[instance.Profile])
			secret.Destroy()
			if bootstrapErr != nil {
				return bootstrapFailure(bootstrapErr)
			}
			instance, err = e.advance(ctx, instance, operations.StateRegistering)
		case operations.StateRegistering:
			// GitHub registered the runner before the guest received its configuration,
			// so nothing is left to wait for. A lookup would only find nothing once a
			// quick job took its one-time runner with it.
			instance, err = e.advance(ctx, instance, operations.StateAssigned)
		default:
			return operations.ErrConflict
		}
		if err != nil {
			return safeError(StagePersist)
		}
	}
	return safeError(StagePersist)
}

func (e ProvisionExecutor) workFolder() string {
	if e.WorkFolder == "" {
		return defaultWorkFolder
	}
	return e.WorkFolder
}

func (e ProvisionExecutor) advance(ctx context.Context, instance operations.Instance, next operations.State) (operations.Instance, error) {
	return e.State.Advance(ctx, StateChange{InstanceID: instance.ID, ExpectedState: instance.State, ExpectedVersion: instance.Version, NextState: next})
}

func (e ProvisionExecutor) fail(_ context.Context, _ operations.Instance, stage Stage) error {
	return safeError(stage)
}

// bootstrapFailure keeps the one bounded diagnostic a failed bootstrap can carry
// and discards everything else. A guest that answered the capability question
// with "no" produced a closed-vocabulary reason, which travels into the durable
// operation row exactly as a runner-administration reason does; any other
// failure stays the bare stage it has always been, because the helper's output
// may reflect the JIT configuration it was given.
func bootstrapFailure(cause error) error {
	var staged stageError
	if errors.As(cause, &staged) && ValidBootstrapFailureReason(staged.reason) {
		return staged
	}
	return safeError(StageBootstrap)
}

// DrainExecutor completes GitHub deregistration and Tart destruction before
// its durable operation may be acknowledged. This preserves scheduler drain
// dependencies: a cross-platform spawn cannot start after mere deregistration
// while the old VM still exists.
type DrainExecutor struct {
	State                    StateStore
	VM                       VMControl
	Control                  DrainControl
	ConfirmationMaxAge       time.Duration
	ConfirmationTimeout      time.Duration
	ConfirmationPollInterval time.Duration
	// Guest re-verifies the one premise a guest-liveness reclaim rests on, at the
	// moment it is about to act: it must not proceed on the strength of an
	// observation the scheduler made a tick ago (ADR 0040). On a node without a
	// probe the VM's power decides instead (ADR 0111).
	Guest GuestLivenessProbe
	// OnAbort, when set, is told about every drain the executor cancelled because
	// fresh evidence disproved its premise. It is called only after the rollback
	// to Running is durable, so a report never describes an abort that did not
	// happen. Nil reports nothing.
	OnAbort func(DrainAbort)
	// OnStop, when set, is told about every stop rung that succeeded, so each
	// guest the fleet powers off is named with the phase that decided it
	// (knee-doctor#1352). A failed rung reports nothing. Nil reports nothing.
	OnStop func(GuestStop)
	// Traffic, when set, reads the guest's network counters once, just before
	// its first stop, which is the end of its one job (ADR 0080). Nil records
	// nothing. It cannot fail the drain: it returns nothing.
	Traffic GuestTrafficRecorder
	// Refusal reads the guest's own account of a refused runner (ADR 0094).
	Refusal RunnerRefusalReader
	Now     func() time.Time
	After   func(time.Duration) <-chan time.Time
}

// RunnerRefusalReader reads whether a guest's runner was refused by the broker. It
// runs once beside the first stop, while the guest can still answer, on a node where
// asking cannot harm one: a container. A Tart node has none, because `tart exec`
// rides the vsock device (ADR 0080, ADR 0094). Nil reads nothing.
type RunnerRefusalReader interface {
	ReadRunnerRefusal(context.Context, operations.Instance)
}

// GuestTrafficRecorder samples and stores one guest's network counters. An
// implementation bounds its own deadline and records an unreadable sample as
// unmeasured, never as zero bytes; teardown proceeds whatever it does.
type GuestTrafficRecorder interface {
	RecordGuestTraffic(context.Context, operations.Instance)
}

// GuestLivenessProbe is the drain executor's half of the guest-liveness port:
// one fresh answer about one guest, at the instant the drain is about to end its
// job. It is the same probe the inventory runs each tick; the executor holds it
// separately because a standing kill order must re-derive its premise from
// ground truth rather than trust the observation that planned it (ADR 0033).
type GuestLivenessProbe interface {
	Probe(context.Context, string) domain.GuestLiveness
}

func (e DrainExecutor) Execute(ctx context.Context, operation operations.Operation) error {
	if e.State == nil || operation.Kind != OperationDrain || operation.ResourceID == "" {
		return operations.ErrInvalid
	}
	instance, err := e.State.Instance(ctx, operation.ResourceID)
	if err != nil {
		return safeError(StagePersist)
	}
	if err := validateOwned(instance, operation.ResourceID); err != nil {
		return err
	}
	for range 6 {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch instance.State {
		case operations.StateDeleted:
			return nil
		case operations.StateFailed:
			// In particular, never release a cross-platform spawn that depends
			// on this drain while the failed VM may still exist.
			return safeError(StagePersist)
		case operations.StateDraining:
			if e.Control == nil {
				return e.fail(ctx, instance, StageGuard)
			}
			// A recovery drain is a standing kill order derived from a single
			// planning-time observation. Re-verify that premise against ground
			// truth on every attempt: one stale observation must never be able
			// to destroy a VM whose runner may be executing a job (2026-07-20
			// incident: a glitched power reading planned a stopped-recovery
			// drain of a busy runner; the registration guard refused 23 times,
			// then one transient runner-lookup miss released the kill).
			// Aborting on contrary evidence is always safe: if the instance is
			// genuinely reclaimable, the next inventory observation re-plans
			// the drain.
			phase := instance.DrainPhase
			if phase == operations.DrainPhaseGuestUnresponsive && e.Guest == nil {
				// A release that still probed this guest planned the reclaim, and this
				// node no longer can (ADR 0111). The VM's power is what it can still
				// check, by the rule below.
				phase = operations.DrainPhaseStoppedRecovery
			}
			switch phase {
			case operations.DrainPhaseStoppedRecovery:
				if e.VM == nil {
					return e.fail(ctx, instance, StageGuard)
				}
				power, powerErr := e.VM.Power(ctx, instance.ID)
				if powerErr != nil {
					return e.fail(ctx, instance, StageGuard)
				}
				switch power {
				case domain.InstancePowerRunning:
					return e.abort(ctx, operation, instance, AbortEvidenceVMRunning)
				case domain.InstancePowerStopped, domain.InstancePowerAbsent:
					// The premise holds. Proceed.
				default:
					// A power the backend could not read is not permission to end a
					// job, exactly as an inconclusive guest probe is not (the arm
					// below). This is the hole 2026-08-19 went through: the re-read is
					// the same enumeration the plan came from, so when that enumeration
					// could not open the VM's configuration BOTH readings said "off",
					// the guard agreed with the misreport, and all thirty drains of a
					// live runner reached the deregistration call. Only GitHub's
					// refusal to remove a busy runner stopped them (issue #252).
					return e.fail(ctx, instance, StageGuard)
				}
				// The VM is provably powered off, so deregistration cannot
				// interrupt work. Proceed without consulting the registration
				// lookup: a powered-off VM's lingering registration must not
				// delay reclaim, and a transient lookup miss must not gate it.
			case operations.DrainPhaseInactiveRecovery:
				registered, registeredErr := e.Control.RunnerRegistered(ctx, instance)
				if registeredErr != nil {
					return e.fail(ctx, instance, StageGuard)
				}
				if registered {
					return e.abort(ctx, operation, instance, AbortEvidenceRunnerRegistered)
				}
				safe, guardErr := e.Control.SafeToDeregister(ctx, instance)
				if guardErr != nil || !safe {
					return e.fail(ctx, instance, StageGuard)
				}
			case operations.DrainPhaseStalledAssignment, operations.DrainPhaseLingeringRunner:
				// Both deadlines planned this kill from a single observation that no
				// job was executing: an assignment that never started, or a running
				// instance whose bound demand carried no active job. Re-verify against
				// what THIS RUNNER is doing — never against the demand the VM was
				// spawned for — before deregistering it.
				//
				// The spawning demand is the wrong key because brokering is decoupled
				// from spawning. When two instances are bound to one demand and GitHub
				// hands the job to the sibling, that demand reads started/active while
				// this runner is idle; keyed on the demand, the guard aborted the idle
				// duplicate back to Running forever (issue #398). Conversely a job
				// GitHub brokered to this runner from another demand left the spawning
				// demand reading "not started", and the guard let the drain reach a
				// busy runner — only GitHub's refusal stopped it.
				//
				// A busy runner aborts to Running and normal completion drains it; an
				// idle one is deregistered, which is safe: GitHub re-queues any
				// assigned-but-unstarted job to another runner. Unreadable evidence
				// fails the guard and retries (ADR 0074).
				if proceed, result := e.verifyRunnerIdle(ctx, operation, instance); !proceed {
					return result
				}
				// Runner-keyed evidence cannot see a start GitHub did not attribute
				// to a runner. When that start is of this instance's OWN demand it
				// may well be on this runner, which the demand-keyed guard used to
				// abort on, so it is uncertain: retry, neither deregister nor abort.
				// An unnamed start of another demand is not consulted — it would
				// block every reclaim in the scale set — and GitHub's busy refusal
				// stays the backstop there.
				unattributed, unattributedErr := e.Control.StartUnattributed(ctx, instance)
				if unattributedErr != nil || unattributed {
					return e.fail(ctx, instance, StageGuard)
				}
			case operations.DrainPhaseGuestUnresponsive:
				// The scheduler planned this reclaim from an unbroken run of refused
				// probes. Unlike the occupancy budget, that premise IS re-verifiable
				// against ground truth, so it is re-verified here at the moment of
				// acting: only a guest that refuses the transport again may be cut.
				//
				// An answered probe aborts to Running — the guest came back, and the
				// next tick's accumulator has already been reset by the same answer.
				// An inconclusive probe fails the guard and retries, exactly as every
				// other phase treats evidence it could not read: a probe the fleet
				// could not run is not permission to end a job.
				//
				// The guest is then powered off BEFORE deregistration, for the reason
				// ADR 0036 established: GitHub refuses to remove a runner it considers
				// busy, and it will go on considering this one busy until its own grace
				// timer expires — the sixteen to eighteen minutes issue #236 measured
				// eight times. Deregistering first can only retry with the vector still
				// held. The stop climbs ADR 0039's ladder like every other decided
				// drain, so the vector comes back on a bound the fleet owns rather than
				// on GitHub's.
				switch e.Guest.Probe(ctx, instance.ID) {
				case domain.GuestLivenessAlive:
					return e.abort(ctx, operation, instance, AbortEvidenceGuestAnswered)
				case domain.GuestLivenessRefused:
					// The premise holds. Proceed.
				default:
					return e.fail(ctx, instance, StageGuard)
				}
				if err := e.stopGuest(ctx, instance, operation); err != nil {
					return err
				}
			case operations.DrainPhaseProvisionStalled:
				// The provisioning deadline planned this reclaim from a VM that never
				// became a runner, so there is no job to protect, and no Running state
				// to abort back to. The one thing a fresh observation could still show
				// is a runner the stalled provisioning started after all, executing a
				// job. That fails the guard and retries until the job is over; it never
				// aborts, because an abort would mark a VM that never registered as
				// busy (ADR 0067).
				busy, busyErr := e.Control.RunnerBusy(ctx, instance)
				if busyErr != nil || busy {
					return e.fail(ctx, instance, StageGuard)
				}
			case operations.DrainPhaseOccupancyBudget:
				// The occupancy budget planned this reclaim from a fact no fresh
				// evidence can disprove: the instance has held its profile's vector
				// past the ceiling configured for it. Every other phase re-verifies a
				// claim that no work is happening and aborts when work turns out to be
				// happening; here the work IS the premise, so an abort on busy evidence
				// would make the budget unenforceable by construction.
				//
				// That is also why the guest is powered off BEFORE deregistration
				// rather than after it. GitHub refuses to remove a runner it considers
				// to be executing a job, and it will go on considering this one busy
				// for as long as the hung job runs, so deregistering first can only
				// retry until the operation dead-letters with the vector still held.
				// Stopping the ephemeral guest is the same graceful `stop` every drain
				// already performs — no signal is sent to anything, the VM is asked to
				// power down — and it is what ends the job. GitHub then reports the
				// job as a lost-communication failure, which is what an operator sees
				// and what the drain's own operation record explains.
				//
				// The stop that ends the job climbs the same ladder every other
				// already-decided drain climbs. ADR 0036 bounds how long an instance
				// may hold its vector, but its only enforcement action is a drain, and
				// a drain whose stop cannot escalate is exactly the wall the budget
				// would enqueue itself into. The ladder is what gives the budget teeth
				// (ADR 0039).
				if err := e.stopGuest(ctx, instance, operation); err != nil {
					return err
				}
			default:
				// An event drain is issued when the demand this VM was spawned for
				// reaches JobCompleted. Because GitHub's scale-set brokering is
				// decoupled from the fleet's demand-keyed spawning, that premise does
				// NOT imply the runner is finished: GitHub may have handed this runner a
				// different matching job (2026-07-25 incident: a builder spawned for an
				// iOS App Store submission was given the Android job instead, and the
				// iOS completion then issued an event drain while the Android build was
				// still running). Re-verify against runner-scoped evidence before any
				// destructive step and abort when a job is executing; the guarded
				// lingering-runner recovery reclaims the instance once its runner is
				// genuinely idle.
				if proceed, result := e.verifyRunnerIdle(ctx, operation, instance); !proceed {
					return result
				}
				safe, guardErr := e.Control.SafeToDeregister(ctx, instance)
				if guardErr != nil || !safe {
					return e.fail(ctx, instance, StageGuard)
				}
			}
			if deregisterErr := e.Control.Deregister(ctx, instance); deregisterErr != nil {
				// GitHub refuses to deregister a runner that is executing a job. That
				// refusal is not a transient fault to retry: paired with fresh busy
				// evidence it disproves the drain's premise, so abort exactly as the
				// recovery phases do. Without busy evidence the refusal stays a
				// retryable deregister-stage failure. This is what bounds the incident's
				// 60+ attempt kill loop for every drain phase, not just the event drain.
				//
				// The two reclaims a busy runner does not disprove are the exception, for
				// the reason their phases exist: busy evidence is the premise, not a
				// refutation of it. Aborting there would return the instance to Running
				// with its vector still held and the next tick would plan the same reclaim
				// forever. For a dead guest the busy evidence is GitHub's, and GitHub is
				// describing a job whose machine stopped executing minutes ago.
				if abortsOnBusyRefusal(instance.DrainPhase) {
					if busy, busyErr := e.Control.RunnerBusy(ctx, instance); busyErr == nil && busy {
						return e.abort(ctx, operation, instance, AbortEvidenceDeregisterRefused)
					}
				}
				// ADR 0007 keeps owned cleanup retrying through a refusal rather than
				// abandoning an owned VM, so this failure may repeat for hours. It must
				// therefore say WHY: one closed-vocabulary runner-administration reason
				// travels with the stage into the durable operation row, which is what
				// the 2026-07-25 incident's 397 identical attempts could not do.
				return classifiedError(StageDeregister, deregisterErr)
			}
			if confirmErr := e.waitConfirmed(ctx, instance.ID); confirmErr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return e.fail(ctx, instance, StageConfirm)
			}
			instance, err = e.advance(ctx, instance, operations.StateDeregistering)
		case operations.StateDeregistering:
			// The runner is deregistered and its deletion confirmed: the work this
			// guest was spawned for is provably over, and all that remains is to make
			// it stop holding the host. That is the one place a drain may escalate,
			// and it is where the 2026-08-10 incident spent 90 minutes.
			if err := e.stopGuest(ctx, instance, operation); err != nil {
				return err
			}
			instance, err = e.advance(ctx, instance, operations.StateStopping)
		case operations.StateStopping:
			if e.VM == nil || e.Control == nil {
				return e.fail(ctx, instance, StageConfirm)
			}
			if instance.RunnerID == 0 {
				// The lookup before the stop may have missed this runner, and once a
				// lookup finds it no confirmation would ever succeed.
				if deregisterErr := e.Control.Deregister(ctx, instance); deregisterErr != nil {
					return classifiedError(StageDeregister, deregisterErr)
				}
			}
			if confirmErr := e.waitConfirmed(ctx, instance.ID); confirmErr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return e.fail(ctx, instance, StageConfirm)
			}
			if err := e.VM.Delete(ctx, instance.ID, instance.Ownership); err != nil {
				return e.fail(ctx, instance, StageDelete)
			}
			instance, err = e.advance(ctx, instance, operations.StateDeleted)
		default:
			// The instance is live and not draining, so this drain is not the
			// instance's drain any more. The only edge out of Draining to such a
			// state is an abort back to Running, which ends its drain in the same
			// transaction; a row still here was stranded by an abort that predates
			// that rule (#447). It resolves as the no-op it already is: nothing
			// destructive ran, nothing will, and retrying a state conflict can
			// never succeed. A later drain is a new operation with its own
			// re-verified premise.
			return nil
		}
		if err != nil {
			return safeError(StagePersist)
		}
	}
	return safeError(StagePersist)
}

// stopGuest performs one rung of the stop ladder, chosen from what this drain's
// own durable record says it has already tried (ADR 0039).
//
// It is deliberately reachable only from a drain that is already decided: the
// deregistering arm, where the runner is gone and its deletion confirmed, and
// the occupancy-budget arm, where an operator-configured ceiling has already
// judged the hold. No rung is ever applied to a guest whose job the fleet
// believes is still running — every other phase aborts on busy evidence before
// it can get here.
func (e DrainExecutor) stopGuest(ctx context.Context, instance operations.Instance, operation operations.Operation) error {
	if e.VM == nil {
		return e.fail(ctx, instance, StageStop)
	}
	// Sample on the first stop only: an escalated stop is a guest that would not
	// power down, and asking it again only delays the vector. A guest proved
	// unresponsive cannot answer an exec, so it is not asked at all.
	if StopAttempts(operation) == 0 && instance.DrainPhase != operations.DrainPhaseGuestUnresponsive {
		if e.Traffic != nil {
			e.Traffic.RecordGuestTraffic(ctx, instance)
		}
		if e.Refusal != nil {
			e.Refusal.ReadRunnerRefusal(ctx, instance)
		}
	}
	var stopErr error
	force := StopEscalation(StopAttempts(operation))
	switch force {
	case StopGraceful:
		stopErr = e.VM.Stop(ctx, instance.ID, instance.Ownership)
	case StopForced:
		stopErr = e.VM.Terminate(ctx, instance.ID, instance.Ownership)
	case StopDestructive:
		stopErr = e.VM.Destroy(ctx, instance.ID, instance.Ownership)
	default:
		// Every rung has been tried and every rung has failed. Retrying is now
		// superstition, and an operation that retries forever is one an operator
		// cannot discharge, so the drain reports a failure the worker must park
		// rather than repeat.
		// A destructive rung can power the guest off and still fail its delete,
		// so a guest found idle here was ended by this drain and is reported
		// under the exhausted rung.
		power, err := e.VM.Power(ctx, instance.ID)
		if err != nil || !power.ProvenIdle() {
			return exhaustedError(StageStop)
		}
	}
	if stopErr != nil {
		return stageError{stage: StageStop, stopAttempts: StopAttempts(operation) + 1}
	}
	if e.OnStop != nil {
		e.OnStop(GuestStop{Instance: instance, Phase: DrainPhaseName(instance.DrainPhase), Rung: force.String()})
	}
	return nil
}

// verifyRunnerIdle re-verifies the premise every drain of a live runner
// registration shares: no workflow job is executing on the runner itself.
// proceed=false means Execute must return the accompanying result — an
// acknowledged abort when fresh evidence shows a job running, or a guard-stage
// retry when that evidence cannot be read. It stays fail-closed: an unreadable
// observation neither kills nor aborts on a guess.
func (e DrainExecutor) verifyRunnerIdle(ctx context.Context, operation operations.Operation, instance operations.Instance) (bool, error) {
	busy, err := e.Control.RunnerBusy(ctx, instance)
	if err != nil {
		return false, e.fail(ctx, instance, StageGuard)
	}
	if busy {
		return false, e.abort(ctx, operation, instance, AbortEvidenceRunnerBusy)
	}
	return true, nil
}

// abort cancels a recovery drain whose premise fresh evidence has disproven.
// The instance returns to Running — the conservative busy state; demand
// projections advance it as real events arrive — and the drain operation is
// completed as an aborted no-op in the same transaction, so it can neither be
// retried nor block the instance's next drain (#447). A durable abort is then
// reported with the evidence that caused it: an abort is the fleet catching
// itself about to end a live job, and one nobody can see is how an idle
// duplicate held a host for two hours in silence (issue #398).
func (e DrainExecutor) abort(ctx context.Context, operation operations.Operation, instance operations.Instance, evidence AbortEvidence) error {
	if _, err := e.State.Advance(ctx, StateChange{InstanceID: instance.ID, ExpectedState: instance.State, ExpectedVersion: instance.Version,
		NextState: operations.StateRunning, Settles: operation, Outcome: AbortOutcome(evidence)}); err != nil {
		return safeError(StagePersist)
	}
	if e.OnAbort != nil {
		e.OnAbort(DrainAbort{Instance: instance, Phase: DrainPhaseName(instance.DrainPhase), Evidence: evidence})
	}
	return nil
}

func (e DrainExecutor) waitConfirmed(ctx context.Context, id string) error {
	if e.Control == nil {
		return operations.ErrInvalid
	}
	waitCtx, cancel := context.WithTimeout(ctx, e.confirmationTimeout())
	defer cancel()
	for {
		confirmation, err := e.Control.ConfirmDeletion(waitCtx, id)
		if err != nil {
			return err
		}
		if confirmation.Safe(e.now(), e.confirmationMaxAge()) {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-e.after(e.confirmationPollInterval()):
		}
	}
}

func (e DrainExecutor) advance(ctx context.Context, instance operations.Instance, next operations.State) (operations.Instance, error) {
	return e.State.Advance(ctx, StateChange{InstanceID: instance.ID, ExpectedState: instance.State, ExpectedVersion: instance.Version, NextState: next})
}

func (e DrainExecutor) fail(_ context.Context, _ operations.Instance, stage Stage) error {
	return safeError(stage)
}

// classifiedError records a stage failure together with the closed-vocabulary
// reason classified from the adapter error. RunnerFailureDetail is total, so the
// cause itself is never persisted and never has to be.
func classifiedError(stage Stage, cause error) error {
	return stageError{stage: stage, reason: githubscaleset.RunnerFailureDetail(cause)}
}

func (e DrainExecutor) now() time.Time {
	if e.Now == nil {
		return time.Now().UTC()
	}
	return e.Now().UTC()
}

func (e DrainExecutor) confirmationMaxAge() time.Duration {
	if e.ConfirmationMaxAge <= 0 {
		return 30 * time.Second
	}
	return e.ConfirmationMaxAge
}

func (e DrainExecutor) confirmationTimeout() time.Duration {
	if e.ConfirmationTimeout <= 0 {
		return 30 * time.Second
	}
	return e.ConfirmationTimeout
}

func (e DrainExecutor) confirmationPollInterval() time.Duration {
	if e.ConfirmationPollInterval <= 0 {
		return 250 * time.Millisecond
	}
	return e.ConfirmationPollInterval
}

func (e DrainExecutor) after(delay time.Duration) <-chan time.Time {
	if e.After == nil {
		return time.After(delay)
	}
	return e.After(delay)
}

func validateOwned(instance operations.Instance, resourceID string) error {
	if instance.ID == "" || instance.ID != resourceID || !instance.Ownership.Valid() || !instance.SchedulingMetadataValid() ||
		domain.ValidateInstanceName(instance.ID) != nil {
		return operations.ErrInvalid
	}
	return nil
}

func safeError(stage Stage) error { return stageError{stage: stage} }

// exhaustedError is the same bounded stage failure, marked as one no further
// retry can change, so the durable operation parks and becomes dischargeable.
func exhaustedError(stage Stage) error { return stageError{stage: stage, exhausted: true} }

// StdinRunner is the only process boundary used for JIT bootstrap. The secret
// is supplied on standard input and never appears in argv or environment.
type StdinRunner interface {
	Run(context.Context, io.Reader, ...string) error
}

type ExecStdinRunner struct{ Binary string }

func (r ExecStdinRunner) Run(ctx context.Context, stdin io.Reader, args ...string) error {
	if r.Binary == "" {
		return operations.ErrInvalid
	}
	// #nosec G204 -- Binary is a trusted dependency and all external names are
	// validated before reaching this fixed argument vector.
	command := exec.CommandContext(ctx, r.Binary, args...)
	command.Stdin = stdin
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	return command.Run()
}

type StdinBootstrapper struct {
	Runner  StdinRunner
	Timeout time.Duration
	// ContainerGuest states what the node's execution technology makes: false is a
	// virtual machine, which has an init system to place the runner under and a
	// power switch to press when it exits (ADR 0010), and true is a container,
	// which has neither. It is set in internal/daemon, the one package allowed to
	// know which backend it wired (ADR 0034), and this package only forwards it —
	// the guest cannot be left to infer it, because a container image can carry
	// both binaries and still have no init system (issue #273).
	ContainerGuest bool
	// Gate is asked before each launch whether the guest's LAN cache gate is really
	// ours; anything else moves the guest to GitHub (ADR 0078).
	Gate GateVerifier
	// NPM is the gate's npm cache, which a guest uses only on that launch's proof
	// (ADR 0093). Nil is the default: no guest is given a registry.
	NPM *NPMRoute
	// Roaming is where a guest whose Gate did not prove itself sends its results,
	// artifacts included (ADR 0097), and Home is the Gate's URL, where a proven launch
	// returns a guest an earlier attempt sent there. Empty Roaming, the default, sends
	// such a guest to GitHub.
	Roaming, Home string
}

// tookJobScript looks for the log that GitHub's runner opens for each job it takes,
// and for nothing else: the image already holds a log of the runner itself. A
// directory that find can't read is an error, never "no job".
const (
	tookJobScript = `logs=$(find "$HOME/actions-runner" -maxdepth 2 -path '*/_diag/Worker_*') || exit 1; [ -z "$logs" ] || exit 3`
	exitTookJob   = 3
)

// TookJob asks a container only. A virtual machine powers off when its runner exits
// (ADR 0010), so it is never there to be used again.
func (b StdinBootstrapper) TookJob(ctx context.Context, name string) (bool, error) {
	if !b.ContainerGuest {
		return false, nil
	}
	if domain.ValidateInstanceName(name) != nil || b.Runner == nil {
		return false, operations.ErrInvalid
	}
	ctx, cancel := b.limit(ctx)
	defer cancel()
	err := b.Runner.Run(ctx, strings.NewReader(""), "exec", name, "bash", "-c", tookJobScript)
	var status exitStatus
	if errors.As(err, &status) && status.ExitCode() == exitTookJob {
		return true, nil
	}
	return false, err
}

func (b StdinBootstrapper) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func (b StdinBootstrapper) Bootstrap(ctx context.Context, name string, secret *githubscaleset.JITSecret,
	capabilities []string) error {
	if domain.ValidateInstanceName(name) != nil || secret == nil || b.Runner == nil {
		return operations.ErrInvalid
	}
	encoded := secret.Reveal()
	defer secret.Destroy()
	if encoded == "" || len(encoded) > maxJITBytes {
		return operations.ErrInvalid
	}
	args, err := capabilityArguments([]string{"exec", "-i", name, bootstrapHelper}, capabilities)
	if err != nil {
		return operations.ErrInvalid
	}
	if b.ContainerGuest {
		args = append(args, guestbootstrap.ContainerFlag)
	}
	commandCtx, cancel := b.limit(ctx)
	defer cancel()
	if err := b.selectGate(commandCtx, name); err != nil {
		return err
	}
	if err := b.Runner.Run(commandCtx, strings.NewReader(encoded+"\n"), args...); err != nil {
		if commandCtx.Err() != nil {
			return commandCtx.Err()
		}
		// The guest's own account of a failed capability check, carried by exit
		// status alone so no child output ever reaches a durable row.
		if reason := guestCapabilityReason(err); reason != "" {
			return stageError{stage: StageBootstrap, reason: reason}
		}
		return errors.New("runner bootstrap failed")
	}
	return nil
}
