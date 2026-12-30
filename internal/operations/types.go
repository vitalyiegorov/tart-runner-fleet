package operations

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("state conflict")
	ErrLeaseHeld = errors.New("lease held")
	ErrLeaseLost = errors.New("lease lost")
	ErrInvalid   = errors.New("invalid operation")
	ErrUncertain = errors.New("observation uncertain")
	// ErrExhausted reports a failure that no further attempt can change, because
	// every remedy the executor has has already been tried and has already
	// failed. It is the executor's way of saying "park this now" rather than
	// waiting out an attempt or elapsed ceiling that was sized for a fault which
	// might still resolve itself.
	ErrExhausted = errors.New("operation exhausted")
	// ErrSchedulerStateMissing reports that the seeded scheduler_state singleton
	// is absent (e.g. an operator deleted it). Callers distinguish it from a
	// generic store failure to drive a bounded cold-start reseed.
	ErrSchedulerStateMissing = errors.New("scheduler state missing")
)

type State = domain.InstanceState

const (
	StatePlanned       = domain.InstancePlanned
	StateCloning       = domain.InstanceCloning
	StateBooting       = domain.InstanceBooting
	StateReachable     = domain.InstanceReachable
	StateRegistering   = domain.InstanceRegistering
	StateOnlineIdle    = domain.InstanceOnlineIdle
	StateAssigned      = domain.InstanceAssigned
	StateRunning       = domain.InstanceRunning
	StateDraining      = domain.InstanceDraining
	StateDeregistering = domain.InstanceDeregistering
	StateStopping      = domain.InstanceStopping
	StateDeleted       = domain.InstanceDeleted
	StateFailed        = domain.InstanceFailed
)

func ValidState(s State) bool {
	switch s {
	case StatePlanned, StateCloning, StateBooting, StateReachable, StateRegistering,
		StateOnlineIdle, StateAssigned, StateRunning, StateDraining, StateDeregistering,
		StateStopping, StateDeleted, StateFailed:
		return true
	default:
		return false
	}
}

type OperationStatus string

const (
	OperationPending   OperationStatus = "pending"
	OperationClaimed   OperationStatus = "claimed"
	OperationCompleted OperationStatus = "completed"
	OperationDead      OperationStatus = "dead"
	// OperationDischarged is terminal-by-operator: the effect never happened and
	// never will, and a human accepted that. It is deliberately not "completed",
	// which would tell dependents a prerequisite succeeded, and no longer "dead",
	// which would keep the resource parked forever. Nothing claims it: `Claim`
	// selects only pending and lease-expired claimed rows.
	OperationDischarged OperationStatus = "discharged"
)

type Ownership struct {
	ControllerID string `json:"controller_id"`
	ResourceID   string `json:"resource_id"`
	OperationID  string `json:"operation_id"`
}

func (o Ownership) Valid() bool {
	return o.ControllerID != "" && o.ResourceID != "" && o.OperationID != ""
}

type Instance struct {
	ID        string
	Repo      string
	Platform  domain.Platform
	Profile   domain.ProfileID
	Route     domain.Route
	Resources domain.Resources
	Demand    domain.DemandKey
	// Image is the generation this instance was launched from, empty on a row older
	// than the field. It is an opaque identity, used only to scope empty exits.
	Image string
	// RunnerID is GitHub's ID of the runner registered for this guest, zero before
	// the registration and on a row older than the field (ADR 0115).
	RunnerID int64
	// HelpsSet is the scale set of another node whose waiting job this guest was
	// started for, zero for a guest of one of this node's own sets (ADR 0115).
	HelpsSet   int64
	State      State
	Version    int64
	DrainPhase int
	Ownership  Ownership
	LastError  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (i Instance) SchedulingMetadataValid() bool {
	empty := i.Repo == "" && i.Platform == "" && i.Profile == "" && i.Route == "" && i.Resources == (domain.Resources{}) && i.Demand == (domain.DemandKey{})
	if empty {
		return true
	}
	if i.Repo == "" || (i.Platform != domain.PlatformLinux && i.Platform != domain.PlatformMacOS) || i.Profile == "" || i.Route == "" ||
		i.Resources.CPU <= 0 || i.Resources.MemoryMB <= 0 || i.Resources.Slots <= 0 || i.Demand.Validate() != nil {
		return false
	}
	return i.Demand.Repo == i.Repo
}

type Operation struct {
	ID             string
	IdempotencyKey string
	EffectKey      string
	Kind           string
	ResourceID     string
	Payload        json.RawMessage
	Status         OperationStatus
	Attempts       int
	AvailableAt    time.Time
	LeaseOwner     string
	LeaseUntil     time.Time
	LastError      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	DependsOn      []string
}

func (o Operation) Valid() bool {
	return o.ID != "" && o.IdempotencyKey != "" && o.EffectKey != "" &&
		o.Kind != "" && o.ResourceID != "" && !o.AvailableAt.IsZero() && o.DependenciesValid()
}

func (o Operation) DependenciesValid() bool {
	seen := make(map[string]struct{}, len(o.DependsOn))
	for _, dependency := range o.DependsOn {
		if dependency == "" || dependency == o.ID {
			return false
		}
		if _, duplicate := seen[dependency]; duplicate {
			return false
		}
		seen[dependency] = struct{}{}
	}
	return true
}

// OperationFailure is bounded aggregate telemetry for operations that are not
// making progress: one row per operation kind and closed failure code, with how
// many operations share it and the worst attempt count among them. Code is
// always a closed vocabulary value, never stored free-form text, so it is safe
// to render through the operator API.
type OperationFailure struct {
	Kind     string
	Code     string
	Count    int
	Attempts int
}

type Transition struct {
	InstanceID      string
	ExpectedState   State
	ExpectedVersion int64
	NextState       State
	DrainPhase      int
	LastError       string
	Operation       Operation
}

const (
	// DrainPhaseEvent is the drain the demand projection issues when the demand
	// the VM was spawned for reaches JobCompleted.
	DrainPhaseEvent            = 1
	DrainPhaseStoppedRecovery  = 2
	DrainPhaseInactiveRecovery = 3
	// DrainPhaseStalledAssignment recovers an instance stuck in Assigned past
	// the assignment deadline with no evidence a job ever started. Its
	// execution-time premise is re-verified against runner-keyed evidence — no
	// job executing on THIS runner, whichever demand GitHub brokered to it — never
	// against the demand the VM was spawned for (ADR 0074).
	DrainPhaseStalledAssignment = 4
	// DrainPhaseLingeringRunner recovers an instance stuck in Running past the
	// idle-runner deadline whose bound demand carries no active job (terminal or
	// cancelled before work began). Its execution-time premise is re-verified
	// against runner-keyed evidence — a job executing on this runner disproves it
	// (ADR 0074); job inactivity is derived from runner
	// absence after deregistration, so reclaim never blocks on a completion
	// event that will never arrive.
	DrainPhaseLingeringRunner = 5
	// DrainPhaseOccupancyBudget reclaims an instance that has held its profile's
	// resource vector past the wall-clock ceiling configured for that profile.
	// It is the only drain phase whose premise is not "no work is happening": the
	// job it ends is executing, GitHub calls it in_progress, and it is precisely
	// the work that has overstayed. Its premise is therefore re-verified against
	// a fact no fresh observation can disprove — the occupancy is still past the
	// budget — and it never aborts on busy evidence, because busy evidence is
	// what it acts on (ADR 0036).
	DrainPhaseOccupancyBudget = 6
	// DrainPhaseGuestUnresponsive reclaims an instance whose guest has stopped
	// answering the node's liveness probe altogether: a VM the backend still
	// enumerates as `running` whose kernel has stopped scheduling userspace, so no
	// runner agent, workflow step, `if: failure()` hook, or GitHub signal will ever
	// end the job it holds.
	//
	// Like the occupancy budget it does not claim the runner is idle — GitHub goes
	// on reporting the job in_progress for as long as its own grace timer allows —
	// so it never aborts on busy evidence and stops the guest before deregistering.
	// Unlike the occupancy budget its premise IS re-verifiable, and it is
	// re-verified: a fresh probe that the guest answers aborts the drain (ADR 0040).
	DrainPhaseGuestUnresponsive = 7
	// DrainPhaseProvisionStalled reclaims an instance whose provisioning has
	// failed to get past one step for longer than the provisioning deadline, or a
	// container whose failed bootstrap may have started a runner (ADR 0010). It
	// never became a runner, so there is no Running state to abort back to: busy
	// evidence on its runner name fails the guard and retries instead, and the
	// drain otherwise proceeds to a fresh clone for the same demand (ADR 0067).
	DrainPhaseProvisionStalled = 8
)

type Lease struct {
	Name      string
	Owner     string
	Token     int64
	ExpiresAt time.Time
}

type InstanceIntent struct {
	ExpectedVersion int64
	ExpectedState   State
	Instance        Instance
}

type SchedulerState struct {
	Version           int64
	Data              json.RawMessage
	Reservations      json.RawMessage
	DeficitRoundRobin json.RawMessage
	ObservationCursor string
}

type Plan struct {
	ID                       string
	ExpectedSchedulerVersion int64
	Scheduler                SchedulerState
	Instances                []InstanceIntent
	Operations               []Operation
	CreatedAt                time.Time
}

func (p Plan) Digest() ([32]byte, error) {
	encoded, err := json.Marshal(p)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func (p Plan) Valid() bool {
	if p.ID == "" || p.CreatedAt.IsZero() || p.Scheduler.Version != p.ExpectedSchedulerVersion+1 {
		return false
	}
	for _, intent := range p.Instances {
		if intent.Instance.ID == "" || !ValidState(intent.Instance.State) || !intent.Instance.Ownership.Valid() || !intent.Instance.SchedulingMetadataValid() {
			return false
		}
		if intent.ExpectedVersion >= 0 && (!ValidState(intent.ExpectedState) || !intent.ExpectedState.CanTransitionTo(intent.Instance.State)) {
			return false
		}
	}
	for _, operation := range p.Operations {
		if !operation.Valid() {
			return false
		}
	}
	return !p.hasDependencyCycleOrSelf()
}

func (p Plan) hasDependencyCycleOrSelf() bool {
	graph := make(map[string][]string, len(p.Operations))
	for _, operation := range p.Operations {
		seen := map[string]bool{}
		for _, dependency := range operation.DependsOn {
			if dependency == "" || dependency == operation.ID || seen[dependency] {
				return true
			}
			seen[dependency] = true
			graph[operation.ID] = append(graph[operation.ID], dependency)
		}
	}
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if visiting[id] {
			return true
		}
		if visited[id] {
			return false
		}
		visiting[id] = true
		for _, dependency := range graph[id] {
			if _, local := graph[dependency]; local && visit(dependency) {
				return true
			}
		}
		visiting[id] = false
		visited[id] = true
		return false
	}
	for id := range graph {
		if visit(id) {
			return true
		}
	}
	return false
}

type DeletionConfirmation struct {
	Fresh          bool
	RunnerInactive bool
	JobsInactive   bool
	ObservedAt     time.Time
}

type DemandEventKind string

const (
	DemandJobAvailable DemandEventKind = "JobAvailable"
	DemandJobAssigned  DemandEventKind = "JobAssigned"
	DemandJobStarted   DemandEventKind = "JobStarted"
	DemandJobCompleted DemandEventKind = "JobCompleted"
)

type DemandEvent struct {
	Kind            DemandEventKind `json:"kind"`
	RunnerRequestID int64           `json:"runner_request_id"`
	Owner           string          `json:"owner,omitempty"`
	Repository      string          `json:"repository,omitempty"`
	WorkflowRunID   int64           `json:"workflow_run_id,omitempty"`
	JobID           string          `json:"job_id,omitempty"`
	DisplayName     string          `json:"display_name,omitempty"`
	WorkflowRef     string          `json:"workflow_ref,omitempty"`
	EventName       string          `json:"event_name,omitempty"`
	Labels          []string        `json:"labels,omitempty"`
	QueueTime       time.Time       `json:"queue_time,omitempty"`
	RunnerID        int             `json:"runner_id,omitempty"`
	RunnerName      string          `json:"runner_name,omitempty"`
	Result          string          `json:"result,omitempty"`
}

// A broker message id identifies a message only within the sequence that issued
// it. GitHub restarts that sequence -- it did so for scale set
// 8077185082566234948 on 2026-08-01T18:32Z -- so the fleet stamps every inbox
// row with the generation it was ingested under, and the idempotency key is
// (scale_set_id, generation, message_id). A generation is adopted only on
// unambiguous evidence: the ledger already holds this id, in this generation,
// under different content. A redelivery of the same message is byte-identical
// by construction, so that divergence cannot be one -- and it is the exact
// moment the old key would have started refusing a job forever.
//
// DemandSequenceReset is what such a message proved. The zero value means the
// message belonged to the sequence already in use, which is the normal case.
type DemandSequenceReset struct {
	// Detected reports whether this message adopted a new inbox generation.
	Detected bool
	// Generation is the generation adopted.
	Generation int64
	// RetiredMessageID is the high-water mark the retired sequence left behind,
	// which is what the long poll was still asking the broker to continue from.
	RetiredMessageID int64
	// AdoptedMessageID is the id of the message that proved the restart.
	AdoptedMessageID int64
}

// DemandBatchResult is what one broker message did to the durable inbox.
// Applied is false for a recognized redelivery, which is the normal and safe
// outcome of at-least-once delivery.
type DemandBatchResult struct {
	Applied bool
	Reset   DemandSequenceReset
}

func (e DemandEvent) Valid() bool {
	if e.RunnerRequestID <= 0 {
		return false
	}
	switch e.Kind {
	case DemandJobAvailable, DemandJobAssigned, DemandJobStarted, DemandJobCompleted:
		return true
	default:
		return false
	}
}

type DemandRecord struct {
	ScaleSetID      int64
	RunnerRequestID int64
	Status          DemandEventKind
	Owner           string
	Repository      string
	WorkflowRunID   int64
	JobID           string
	DisplayName     string
	WorkflowRef     string
	LogicalKey      string
	EventName       string
	Labels          []string
	QueueTime       time.Time
	FirstQueueTime  time.Time
	WorkflowJobID   int64
	RunAttempt      int
	// KeyAttempt is the run attempt frozen into DemandKey at first projection
	// (#400); 0 means the row predates it and the key derives from RunAttempt.
	KeyAttempt int
	RunnerID   int
	RunnerName string
	Result     string
	UpdatedAt  time.Time
}

// Repo is the durable row's repository slug in the one form the scheduler and
// the instance row both use.
func (r DemandRecord) Repo() string { return r.Owner + "/" + r.Repository }

// DemandKey is the scheduling identity of this durable row. It is THE
// derivation: the queue the scheduler plans from and any instance bound to a
// demand must name the same key byte for byte, or a demand a live instance
// already incarnates is invisible to app.plannableDemands and gets admitted a
// second time. A missing run attempt normalizes to the first attempt, because
// GitHub omits the field for it.
//
// The attempt is therefore frozen when the row is first projected (#400): REST
// can learn a rerun's real attempt after a VM was already bound to the key, and
// a key that moved then named a demand no instance incarnated, so a second VM
// booted. RunAttempt stays the learned value for everything that needs GitHub's
// actual attempt; only rows that predate the frozen column derive from it.
//
// The key is only meaningful when Validate passes; callers that build a binding
// from it must check, since an incomplete row cannot name an incarnation.
func (r DemandRecord) DemandKey() domain.DemandKey {
	attempt := r.KeyAttempt
	if attempt <= 0 {
		attempt = r.RunAttempt
	}
	if attempt <= 0 {
		attempt = 1
	}
	return domain.DemandKey{Repo: r.Repo(), RunID: r.WorkflowRunID, Attempt: attempt, JobID: r.RunnerRequestID}
}

// DemandStatistics is GitHub's authoritative point-in-time view of one
// runner scale set. It bounds admission but never erases durable demand.
type DemandStatistics struct {
	MessageID  int64
	Available  int
	Acquired   int
	Assigned   int
	Running    int
	Registered int
	Busy       int
	Idle       int
	ObservedAt time.Time
}

func (s DemandStatistics) Valid() bool {
	return s.MessageID > 0 && s.Available >= 0 && s.Acquired >= 0 && s.Assigned >= 0 && s.Running >= 0 &&
		s.Registered >= 0 && s.Busy >= 0 && s.Idle >= 0
}

// GitHubJobObservation is the stable REST identity used to enrich broker
// events. A zero WorkflowJobID is never accepted, preventing guessed joins.
type GitHubJobObservation struct {
	WorkflowJobID  int64
	Owner          string
	Repository     string
	WorkflowRunID  int64
	RunAttempt     int
	DisplayName    string
	WorkflowRef    string
	Labels         []string
	Status         string
	CreatedAt      time.Time
	QueueTimeExact bool
}

func (j GitHubJobObservation) Valid() bool {
	return j.WorkflowJobID > 0 && j.Owner != "" && j.Repository != "" && j.WorkflowRunID > 0 &&
		j.RunAttempt > 0 && j.DisplayName != "" && !j.CreatedAt.IsZero()
}

// GhostDemandCriteria bounds the one demand fact GitHub never retracts: a
// queued job the broker still advertises after the job itself was cancelled or
// superseded. Absence is only ever proven by complete REST snapshots, so every
// field is evidence rather than a timer. ObservedAt is the snapshot that proves
// the demand is still missing, AbsentBefore is the instant absence must already
// have started at, and MinObservations is how many distinct complete snapshots
// had to miss it. All three must hold, which is why a single unlucky poll can
// never expire live demand.
type GhostDemandCriteria struct {
	ObservedAt      time.Time
	AbsentBefore    time.Time
	MinObservations int
}

// OverdueDemandCriteria retires queued demand whose job GitHub itself has
// already failed. GitHub fails any workflow job that has not started within 24
// hours of queueing, so a JobAvailable row older than that is not a judgement
// call about staleness -- it describes a job that no longer exists to run. TTL
// carries the bound (production uses double GitHub's contract) so the store
// stays policy-free.
//
// It exists because ghost expiry (above) deliberately requires positive REST
// corroboration, and a node without a REST observer can never satisfy it: three
// times a daemon outage on such a node left rows that outlived their jobs
// forever, breached the queue SLO on return, and were retired by hand with raw
// SQL against a stopped daemon (issue #315).
type OverdueDemandCriteria struct {
	Now time.Time
	TTL time.Duration
}

func (c OverdueDemandCriteria) Valid() bool {
	return !c.Now.IsZero() && c.TTL > 0
}

func (c GhostDemandCriteria) Valid() bool {
	return !c.ObservedAt.IsZero() && !c.AbsentBefore.IsZero() && !c.AbsentBefore.After(c.ObservedAt) &&
		c.MinObservations > 0
}

func (c DeletionConfirmation) Safe(now time.Time, maxAge time.Duration) bool {
	return c.Fresh && c.RunnerInactive && c.JobsInactive && !c.ObservedAt.IsZero() &&
		!c.ObservedAt.After(now) && now.Sub(c.ObservedAt) <= maxAge
}
