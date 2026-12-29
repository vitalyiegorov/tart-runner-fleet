package lifecycle

import (
	"context"
	"fmt"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type ScaleSetControl interface {
	Registered(context.Context, string) (bool, error)
	AcquireAndGenerateJIT(context.Context, int64, string, string) (*githubscaleset.JITSecret, error)
	// Deregister removes the runner by GitHub's ID, or by name when the ID is zero.
	Deregister(context.Context, string, int64) error
}

type directJITControl interface {
	// GenerateJIT registers a runner in the given scale set, or in the source's own
	// one for zero.
	GenerateJIT(context.Context, int64, string, string) (*githubscaleset.JITSecret, error)
}

type DemandReader interface {
	DemandRecord(context.Context, int64, int64) (operations.DemandRecord, error)
	// RunnerActiveJob reports whether any durable demand in the scale set shows a
	// workflow job currently executing on the named runner. The runner name — not
	// the demand a VM was spawned for — is the only safe key for "is this runner
	// busy", because scale-set brokering may hand a runner a different job.
	RunnerActiveJob(context.Context, int64, string) (bool, error)
}

type SourceKey struct {
	Repo    string
	Profile domain.ProfileID
}

type SourceBinding struct {
	StoreKey int64
	Source   ScaleSetControl
}

// ControlRouter binds a durable instance to the exact GitHub registration
// scope/profile that emitted its demand. It is intentionally not keyed by the
// server's numeric scale-set ID, which may collide across installations.
type ControlRouter struct {
	State   StateStore
	Demand  DemandReader
	Sources map[SourceKey]SourceBinding
	Now     func() time.Time
}

func (r ControlRouter) AcquireAndGenerateJIT(ctx context.Context, requestID int64, name, workFolder string) (*githubscaleset.JITSecret, error) {
	instance, binding, err := r.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if requestID <= 0 || requestID != instance.Demand.JobID {
		return nil, operations.ErrConflict
	}
	if instance.HelpsSet != 0 || githubscaleset.IsPreassignedRequestID(requestID) {
		direct, ok := binding.Source.(directJITControl)
		if !ok {
			return nil, operations.ErrInvalid
		}
		return direct.GenerateJIT(ctx, instance.HelpsSet, name, workFolder)
	}
	return binding.Source.AcquireAndGenerateJIT(ctx, requestID, name, workFolder)
}

func (r ControlRouter) SafeToDeregister(ctx context.Context, instance operations.Instance) (bool, error) {
	binding, err := r.binding(instance)
	if err != nil {
		return false, err
	}
	if instance.DrainPhase == operations.DrainPhaseStoppedRecovery {
		registered, registrationErr := binding.Source.Registered(ctx, instance.ID)
		return !registered, registrationErr
	}
	if instance.DrainPhase == operations.DrainPhaseInactiveRecovery {
		registered, registrationErr := binding.Source.Registered(ctx, instance.ID)
		if registrationErr != nil || registered {
			return false, registrationErr
		}
	}
	record, err := r.demand(ctx, binding, instance)
	if err != nil {
		return false, err
	}
	return record.Status == operations.DemandJobCompleted, nil
}

func (r ControlRouter) RunnerRegistered(ctx context.Context, instance operations.Instance) (bool, error) {
	binding, err := r.binding(instance)
	if err != nil {
		return false, err
	}
	return binding.Source.Registered(ctx, instance.ID)
}

// JobActive reports whether the durable demand this instance was spawned for
// shows a workflow job executing right now — status exactly JobStarted. It is
// PLANNING evidence only: the inventory derives a lingering-runner candidate
// from its negation. No drain guard reads it; a guard re-verifies the runner
// itself through RunnerBusy, because the spawning demand may be executing on a
// sibling runner while this one is idle (issue #398, ADR 0074).
func (r ControlRouter) JobActive(ctx context.Context, instance operations.Instance) (bool, error) {
	record, err := r.spawningDemand(ctx, instance)
	return err == nil && record.Status == operations.DemandJobStarted, err
}

// JobElsewhere reports whether another runner started the demand this instance
// was spawned for: a sibling, or a guest of another node (ADR 0115).
func (r ControlRouter) JobElsewhere(ctx context.Context, instance operations.Instance) (bool, error) {
	record, err := r.spawningDemand(ctx, instance)
	return err == nil && record.RunnerName != "" && record.RunnerName != instance.ID, err
}

// StartUnattributed reports whether the spawning demand is executing (exactly
// JobStarted) with no runner name recorded: a start RunnerBusy cannot see and
// cannot rule out as this runner's. A start named for any runner, or a demand
// that is not executing, is not unattributed. An unreadable demand is an error,
// which the guard treats as uncertain (ADR 0074). A guest that helps another node
// has no demand here, and the removal that follows is its check (ADR 0115).
func (r ControlRouter) StartUnattributed(ctx context.Context, instance operations.Instance) (bool, error) {
	if instance.HelpsSet != 0 {
		return false, nil
	}
	record, err := r.spawningDemand(ctx, instance)
	return err == nil && record.Status == operations.DemandJobStarted && record.RunnerName == "", err
}

func (r ControlRouter) spawningDemand(ctx context.Context, instance operations.Instance) (operations.DemandRecord, error) {
	binding, err := r.binding(instance)
	if err != nil {
		return operations.DemandRecord{}, err
	}
	return r.demand(ctx, binding, instance)
}

// RunnerBusy reports whether fresh durable demand evidence shows a workflow job
// currently executing on this instance's runner, whichever demand GitHub
// brokered to it. JobActive reads the ONE demand the VM was spawned for; that is
// the wrong key once brokering is decoupled from spawning, because the runner
// may be executing a sibling job whose completion the fleet is not waiting on,
// or may be idle while a sibling executes the spawning demand. Scoping stays within the instance's own scale-set binding:
// GitHub only brokers a scale set's jobs to that scale set's runners.
func (r ControlRouter) RunnerBusy(ctx context.Context, instance operations.Instance) (bool, error) {
	binding, err := r.binding(instance)
	if err != nil {
		return false, err
	}
	if r.Demand == nil || instance.ID == "" {
		return false, operations.ErrUncertain
	}
	return r.Demand.RunnerActiveJob(ctx, binding.StoreKey, instance.ID)
}

func (r ControlRouter) Deregister(ctx context.Context, instance operations.Instance) error {
	binding, err := r.binding(instance)
	if err != nil {
		// An instance whose repo/profile pair is no longer a configured
		// registration scope cannot be deregistered at all. Name that so a
		// configuration gap is never triaged as a GitHub outage; the uncertainty
		// sentinel is preserved for existing callers.
		return fmt.Errorf("deregister %s: %w: %w", instance.Profile, githubscaleset.ErrRunnerScopeUnresolved, err)
	}
	return binding.Source.Deregister(ctx, instance.ID, instance.RunnerID)
}

// ConfirmDeletion only observes: the inventory asks it on every tick, without the
// authority to change anything. The runner itself is ended by Deregister, which a
// drain passes before any confirmation can count (ADR 0115).
func (r ControlRouter) ConfirmDeletion(ctx context.Context, name string) (operations.DeletionConfirmation, error) {
	instance, binding, err := r.resolve(ctx, name)
	if err != nil {
		return operations.DeletionConfirmation{}, err
	}
	registered, err := binding.Source.Registered(ctx, name)
	if err != nil {
		return operations.DeletionConfirmation{}, err
	}
	if derivesInactivityFromRunnerAbsence(instance.DrainPhase) {
		// Once the runner is deregistered the stalled/lingering runner is gone;
		// there is no fresh JobCompleted event to wait for (the job never started,
		// or its completion already passed without draining the instance). Derive
		// job inactivity from runner absence, exactly as stopped recovery does.
		// A budget reclaim joins them for the same reason from the other side: the
		// job it cut ends as a lost-communication failure GitHub reports against a
		// runner that no longer exists, so waiting for its completion event would
		// wait forever. A dead guest's job ends the same way, and has in fact already
		// ended — the machine executing it stopped minutes ago.
		return operations.DeletionConfirmation{Fresh: true, RunnerInactive: !registered,
			JobsInactive: !registered, ObservedAt: r.now()}, nil
	}
	record, err := r.demand(ctx, binding, instance)
	if err != nil {
		return operations.DeletionConfirmation{}, err
	}
	return operations.DeletionConfirmation{Fresh: true, RunnerInactive: !registered,
		JobsInactive: record.Status == operations.DemandJobCompleted, ObservedAt: r.now()}, nil
}

func (r ControlRouter) resolve(ctx context.Context, name string) (operations.Instance, SourceBinding, error) {
	if r.State == nil || name == "" {
		return operations.Instance{}, SourceBinding{}, operations.ErrInvalid
	}
	instance, err := r.State.Instance(ctx, name)
	if err != nil {
		return operations.Instance{}, SourceBinding{}, err
	}
	binding, err := r.binding(instance)
	return instance, binding, err
}

func (r ControlRouter) binding(instance operations.Instance) (SourceBinding, error) {
	binding, ok := r.Sources[SourceKey{Repo: instance.Repo, Profile: instance.Profile}]
	if !ok || binding.StoreKey <= 0 || binding.Source == nil {
		return SourceBinding{}, operations.ErrUncertain
	}
	return binding, nil
}

func (r ControlRouter) demand(ctx context.Context, binding SourceBinding, instance operations.Instance) (operations.DemandRecord, error) {
	if r.Demand == nil || instance.Demand.JobID <= 0 {
		return operations.DemandRecord{}, operations.ErrUncertain
	}
	return r.Demand.DemandRecord(ctx, binding.StoreKey, instance.Demand.JobID)
}

func (r ControlRouter) now() time.Time {
	if r.Now == nil {
		return time.Now().UTC()
	}
	return r.Now().UTC()
}
