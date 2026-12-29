// Package adminapi defines the stable, read-only operator API shared by
// fleetd and fleetctl. These DTOs are compatibility contracts; persistence and
// domain structs must not leak into this package.
package adminapi

import "time"

const (
	APIVersion  = "fleet.v1"
	StatusPath  = "/v1/status"
	HealthPath  = "/healthz"
	ReadyPath   = "/readyz"
	MetricsPath = "/metrics"
)

type StatusEnvelope struct {
	APIVersion  string    `json:"apiVersion"`
	Kind        string    `json:"kind"`
	GeneratedAt time.Time `json:"generatedAt"`
	Revision    uint64    `json:"revision"`
	Data        Status    `json:"data"`
	Warnings    []Warning `json:"warnings"`
}

type Status struct {
	ControllerVersion  string    `json:"controllerVersion"`
	ControllerMode     string    `json:"controllerMode"`
	HostMode           string    `json:"hostMode"`
	LastLoopTick       time.Time `json:"lastLoopTick"`
	LastSuccessfulTick time.Time `json:"lastSuccessfulTick"`
	Live               Check     `json:"live"`
	Ready              Check     `json:"ready"`
	// Healthy is an additive fleet.v1 field: the process is live and ticking,
	// its store is writable, and every critical observation is fresh or stale
	// only because this node withdrew its sessions (ADR 0047). It is what a
	// release transaction proves, where Ready — healthy AND admitting — is what
	// the scheduler asks. A daemon older than ADR 0052 published only the
	// conflated field, which is why EffectiveHealthy exists.
	Healthy  *Check `json:"healthy,omitempty"`
	QueueSLO *Check `json:"queueSlo,omitempty"`
	// Occupancy is an additive fleet.v1 field: how long each live instance has
	// held its profile's resource vector, and whether that hold is past the
	// profile's ceiling while work that would fit it waits. An older daemon
	// omitted it entirely, which is why EffectiveOccupancy exists.
	Occupancy      []Occupancy `json:"occupancy,omitempty"`
	OccupancyCheck *Check      `json:"occupancyCheck,omitempty"`
	// Reservation is an additive fleet.v1 field: the vector the scheduler is
	// holding for its aged global-FIFO head, and WHICH of the two axes is
	// holding that head out of admission. Nil means no reservation is held; an
	// older daemon omitted it entirely, which is why EffectiveReservationCheck
	// exists. Issue #226 ran in production unobserved precisely because none of
	// this was published.
	Reservation *Reservation `json:"reservation,omitempty"`
	// Envelope is an additive fleet.v1 field: the admission capacity the last
	// tick computed (issue #263). Absent from a daemon that predates it.
	Envelope         *Envelope `json:"envelope,omitempty"`
	ReservationCheck *Check    `json:"reservationCheck,omitempty"`
	// Stalled is an additive fleet.v1 field: the durable operations that are
	// still retrying and the instances still held in a cleanup state, with the
	// step, the attempt count, and the elapsed time an operator needs to name a
	// wedge without reading the database. An older daemon published none of it,
	// which is why EffectiveProgress exists.
	Stalled       []Stalled `json:"stalled,omitempty"`
	ProgressCheck *Check    `json:"progressCheck,omitempty"`
	// GuestSilences is an additive fleet.v1 field: every instance whose guest has
	// stopped answering the node's liveness probe, with the probe timeline and the
	// job that dies with it. An older daemon asked its guests nothing and published
	// nothing, which is why EffectiveGuestLiveness exists — and why issue #236's
	// eight production deaths left no fleet artifact at all.
	GuestSilences      []GuestSilence `json:"guestSilences,omitempty"`
	GuestLivenessCheck *Check         `json:"guestLivenessCheck,omitempty"`
	// RunnerImages is an additive fleet.v1 field: the `actions/runner` version
	// each of this node's guest images carries, and the floor GitHub's minimum
	// version enforcement judges it against. It exists so the version in service
	// is readable without SSH-ing into a guest — until issue #206 the fleet could
	// not answer the question at all, on either node, and a runner too old to
	// register looks exactly like a healthy idle fleet. An older daemon published
	// none of it, which is why EffectiveRunnerVersionCheck exists.
	RunnerImages       []RunnerImage `json:"runnerImages,omitempty"`
	RunnerVersionCheck *Check        `json:"runnerVersionCheck,omitempty"`
	// ImageTools is an additive fleet.v1 field: the exact tool versions each of
	// this node's guest images declares it carries, and every version a scale
	// set routed to it pins that it does not. A gap is a download every such job
	// repeats over the node's uplink — 315 MB per Maestro shard in issue #414,
	// while every other check read healthy. ImageToolCheck is absent, not
	// passing, when the daemon has not published (EffectiveImageToolCheck).
	ImageTools     []ImageTools `json:"imageTools,omitempty"`
	ImageToolCheck *Check       `json:"imageToolCheck,omitempty"`
	// CacheGate is an additive fleet.v1 field: the latest answer to whether the
	// LAN cache gate this node's guests use proved it is ours (ADR 0078). A failed
	// proof is a roaming node working as designed, so it fails this doctor row and no
	// health check. CacheGateCheck is absent, not passing, when the daemon has not
	// published (EffectiveCacheGateCheck).
	CacheGate      *CacheGate `json:"cacheGate,omitempty"`
	CacheGateCheck *Check     `json:"cacheGateCheck,omitempty"`
	// GuestConsole is an additive fleet.v1 field: whether this node boots Linux
	// guests and whether their serial consoles are written somewhere durable.
	// It exists because #236, #258 and #259 each ended at *trigger unidentified*
	// for one reason: the dead guest's own console across the death did not
	// exist. An older daemon published none of it, which is why
	// EffectiveGuestConsoleCheck exists.
	GuestConsole      *GuestConsole `json:"guestConsole,omitempty"`
	GuestConsoleCheck *Check        `json:"guestConsoleCheck,omitempty"`
	// SessionYield is an additive fleet.v1 field: whether this node has released
	// the scale-set sessions GitHub binds jobs to, because it concluded it
	// cannot admit. A node that withdrew and a node that is merely idle are
	// otherwise identical from outside, which is what let one node hold a
	// sibling's work for eleven hours (#292, #297). An older daemon publishes
	// none of it, which is why EffectiveSessionYieldCheck exists.
	SessionYield      *SessionYield `json:"sessionYield,omitempty"`
	SessionYieldCheck *Check        `json:"sessionYieldCheck,omitempty"`
	// Membership is an additive fleet.v1 field (ADR 0063): the node's declared
	// membership mode, the worst stage of any scale set it serves, and the sets
	// that are not serving. Absent on a node that declared no membership and on
	// a daemon that predates it, which is why EffectiveMembershipCheck exists.
	Membership      *Membership `json:"membership,omitempty"`
	MembershipCheck *Check      `json:"membershipCheck,omitempty"`
	// AdmissionCheck is an additive fleet.v1 field: whether this node is taking
	// work at all, and which guardrail refused it when it is not (issue #286).
	// Absent from a daemon that predates it, which is why
	// EffectiveAdmissionCheck exists.
	AdmissionCheck *Check `json:"admissionCheck,omitempty"`
	// ParkedScaleSets is what this node's last parked-scale-set audit found: the
	// runner scale sets that exist on GitHub for a configured scope and that this
	// node's configuration does not name (issue #164). ParkedScaleSetsAuditedAt is
	// when that audit completed, and its ABSENCE is load-bearing -- it means no
	// audit has ever run here, which is not the same as nothing being parked.
	ParkedScaleSets          []ParkedScaleSet `json:"parkedScaleSets,omitempty"`
	ParkedScaleSetsAuditedAt *time.Time       `json:"parkedScaleSetsAuditedAt,omitempty"`
	// ParkedScaleSetCheck is informational and never fails (ADR 0054 amendment,
	// 2026-09-21): it is `ok` whenever an audit has run, and its reasons carry
	// the evidence -- each parked set holding work with no registered runner,
	// which one node cannot distinguish from a sibling's ordinary backlog.
	// Absent from a daemon that predates it, which is why
	// EffectiveParkedScaleSetCheck exists.
	ParkedScaleSetCheck *Check `json:"parkedScaleSetCheck,omitempty"`
	// StrandedScaleSets is the other half of the same audit: the sets this node
	// SERVES that GitHub has stopped delivering work for (issue #336, ADR 0056).
	// Unlike the parked rows these are verdicts -- every term is this node's own
	// reading of the object it polls -- and each one fails IngestCheck. Absent
	// from a daemon that predates the detector, and absent from a healthy one.
	StrandedScaleSets []StrandedScaleSet `json:"strandedScaleSets,omitempty"`
	// IngestCheck is an additive fleet.v1 field: a scale set GitHub has queued
	// work for that this node's own broker session has not delivered (issue
	// #292). Absent from a daemon that predates it.
	IngestCheck *Check `json:"ingestCheck,omitempty"`
	// UpdateDrain is an additive fleet.v1 field: whether this node is refusing
	// admission on purpose so the instances standing between it and a pending
	// generation can finish. Without it, a healthy node admitting nothing is
	// indistinguishable from a broken one — and before ADR 0011's 2026-08-29
	// amendment the state never arrived deliberately at all (#230, #282). An
	// older daemon publishes none of it, hence EffectiveUpdateDrainCheck.
	UpdateDrain      *UpdateDrain `json:"updateDrain,omitempty"`
	UpdateDrainCheck *Check       `json:"updateDrainCheck,omitempty"`
	// OOMProtection is an additive fleet.v1 field: the oom_score_adj this
	// node's container guests run at, and so whether the host OOM killer ranks
	// them below root-owned processes (issue #548, ADR 0104). An older daemon
	// publishes none of it, hence EffectiveOOMProtectionCheck.
	OOMProtection      *OOMProtection `json:"oomProtection,omitempty"`
	OOMProtectionCheck *Check         `json:"oomProtectionCheck,omitempty"`
	// EmptyExitBackoffs and EmptyExitCheck are additive fleet.v1 fields naming the
	// queued work the fleet stopped spending instances on back to back (ADR 0094).
	// An older daemon publishes neither, hence EffectiveEmptyExitCheck.
	EmptyExitBackoffs []EmptyExitBackoff `json:"emptyExitBackoffs,omitempty"`
	EmptyExitCheck    *Check             `json:"emptyExitCheck,omitempty"`
	// ImageSignals is an additive fleet.v1 field of display-only findings. It is
	// absent both on an older daemon and when there is nothing to say.
	ImageSignals []ImageSignal `json:"imageSignals,omitempty"`
	// Policy is an additive fleet.v1 field: the load-bearing subset of the
	// configuration this node is actually running with, plus a digest of it, so
	// "what is this node configured with" is answerable from the same document
	// that answers "what is this node doing" (ADR 0053). Nothing published it
	// before, which is how one node ran for weeks without
	// `macosBurst.mixedPlatformAdmission` while its peer had it and every
	// single-node check passed (issue #304) — and why EffectivePolicy exists.
	Policy       *Policy          `json:"policy,omitempty"`
	Queues       []Queue          `json:"queues"`
	Instances    []Instance       `json:"instances"`
	ScopeQueues  []ScopeQueue     `json:"scopeQueues,omitempty"`
	Observations []Observation    `json:"observations"`
	Operations   OperationSummary `json:"operations"`
	HostPressure HostPressure     `json:"hostPressure"`
}

// HostPressure is the host evidence behind the latest admission decision.
// SwapOutRatePerSecond and SwapOutRateObserved are additive fleet.v1 fields:
// the swap guardrail refuses admission only when SwapUsedMiB exceeds the
// configured ceiling AND the host is measurably paging out, so the level alone
// cannot reproduce the decision, and SwapOuts is cumulative and undifferenceable
// from a single document. Observed=false means the rate could not be measured
// (no prior sample, a non-advancing clock, or a counter reset by a reboot) and
// the guard fell back to the level; it never means a quiet host.
//
// MemoryStallPercent and MemoryStallObserved are additive fleet.v1 fields
// (issue #480, ADR 0102): Linux PSI `some avg10`, which must also reach the
// configured threshold before swap over the ceiling refuses admission.
// Observed=false is a host that does not report a stall (macOS, a kernel
// without PSI), on which the level and the rate decide alone.
type HostPressure struct {
	AvailableMemoryMiB int64 `json:"availableMemoryMiB"`
	FreeDiskGiB        int64 `json:"freeDiskGiB"`
	// FreeInodes and TotalInodes are additive fleet.v1 fields (issue #423): free
	// bytes cannot show a filesystem out of inodes. TotalInodes 0 is a
	// filesystem with no fixed inode limit (btrfs), not an unread value.
	FreeInodes  int64 `json:"freeInodes"`
	TotalInodes int64 `json:"totalInodes"`
	SwapUsedMiB int64 `json:"swapUsedMiB"`
	// SwapTotalMiB is an additive fleet.v1 field (issue #546, ADR 0103): the
	// host's configured swap, so swapTotalMiB-swapUsedMiB is the free swap the
	// swap reserve decides on. 0 is a host with no fixed swap total (macOS
	// grows swap on demand), to which the reserve does not apply.
	SwapTotalMiB         int64   `json:"swapTotalMiB"`
	SwapOuts             int64   `json:"swapOuts"`
	SwapOutRatePerSecond float64 `json:"swapOutRatePerSecond"`
	SwapOutRateObserved  bool    `json:"swapOutRateObserved"`
	MemoryStallPercent   float64 `json:"memoryStallPercent"`
	MemoryStallObserved  bool    `json:"memoryStallObserved"`
	CPUIdlePercent       float64 `json:"cpuIdlePercent"`
	LoadAverage          float64 `json:"loadAverage"`
	AdmissionAllowed     bool    `json:"admissionAllowed"`
	AdmissionReason      string  `json:"admissionReason"`
	// AdmissionSince is an additive fleet.v1 field (issue #436): when the
	// current admissionAllowed/admissionReason state began. A flapping gate
	// shows as a recent value; omitted until the gate has been observed.
	AdmissionSince time.Time `json:"admissionSince,omitzero"`
}

type Check struct {
	OK      bool     `json:"ok"`
	Reasons []string `json:"reasons"`
}

// Occupancy is one instance's hold on the vector its profile reserves. It is the
// only per-instance row in the status document besides a dead letter, and it is
// per-instance for the reason ADR 0036 gives: the fault is one instance holding
// one vector too long, which no per-profile aggregate can express.
type Occupancy struct {
	Instance   string  `json:"instance"`
	Profile    string  `json:"profile"`
	Repo       string  `json:"repo,omitempty"`
	CPU        int     `json:"cpu"`
	MemoryMiB  int     `json:"memoryMiB"`
	AgeSeconds float64 `json:"ageSeconds"`
	// BudgetSeconds is zero for a profile with no ceiling. OverBudget and Warned
	// are then always false: an unbounded hold cannot be past a bound.
	BudgetSeconds       float64 `json:"budgetSeconds"`
	Warned              bool    `json:"warned"`
	OverBudget          bool    `json:"overBudget"`
	StarvesQueuedDemand bool    `json:"starvesQueuedDemand"`
	// HelpsSet is the scale set of another node whose waiting job the instance was
	// started for (ADR 0115). It is absent for this node's own work.
	HelpsSet int64 `json:"helpsSet,omitempty"`
}

// EffectiveQueueSLO keeps a new fleetctl compatible with an older fleet.v1
// daemon during atomic handoff. Older daemons did not emit queueSlo; their
// existing ready and queue fields remain authoritative until the new daemon is
// loaded.
func (s Status) EffectiveQueueSLO() Check {
	if s.QueueSLO == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.QueueSLO
}

// EffectiveHealthy reads the health predicate a daemon older than ADR 0052 does
// not publish. Absence is NOT a pass here, and that is the one place this
// accessor departs from every other Effective* rule: readiness was the older
// daemon's only word for the same question, and it is a strictly stronger claim,
// so reading it loses nothing and invents nothing. Reporting absence as a pass
// would let a release transaction swap a generation under a daemon that never
// said it was working.
func (s Status) EffectiveHealthy() Check {
	if s.Healthy == nil {
		reasons := s.Ready.Reasons
		if reasons == nil {
			reasons = []string{}
		}
		return Check{OK: s.Ready.OK, Reasons: reasons}
	}
	return *s.Healthy
}

// EffectiveOccupancy keeps a new fleet CLI compatible with an older fleet.v1
// daemon during atomic handoff, exactly as EffectiveQueueSLO does. An older
// daemon measured no occupancy at all, and a daemon that cannot see a condition
// must never be rendered as having found none: absence is reported as an
// unspecified check rather than as a pass.
func (s Status) EffectiveOccupancy() Check {
	if s.OccupancyCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.OccupancyCheck
}

// GuestSilence is one instance whose guest has refused an unbroken run of
// liveness probes. It is per-instance for the reason ADR 0040 gives: the fault
// is one guest that stopped executing, and the vector it is still holding.
type GuestSilence struct {
	Instance  string `json:"instance"`
	Profile   string `json:"profile"`
	Repo      string `json:"repo,omitempty"`
	CPU       int    `json:"cpu"`
	MemoryMiB int    `json:"memoryMiB"`
	// Refusals and SilenceSeconds are the measurement; RequiredRefusals and
	// WindowSeconds are the bound it is judged against. The bound travels with the
	// measurement because two refusals is a hiccup and five is a verdict only if
	// something says which. Both bounds are zero on a node that probes nothing.
	Refusals         int     `json:"refusals"`
	SilenceSeconds   float64 `json:"silenceSeconds"`
	RequiredRefusals int     `json:"requiredRefusals"`
	WindowSeconds    float64 `json:"windowSeconds"`
	// Unresponsive is the verdict: the fleet has called this guest dead and is
	// reclaiming its vector.
	Unresponsive bool `json:"unresponsive"`
	// RunID and JobID name the job that dies with the guest, so a reclaimed runner
	// is distinguishable from a flake without opening the daemon log.
	RunID int64 `json:"runId,omitempty"`
	JobID int64 `json:"jobId,omitempty"`
}

// EffectiveGuestLiveness keeps a new fleet CLI compatible with an older fleet.v1
// daemon during atomic handoff, exactly as EffectiveOccupancy does. An older
// daemon never probed a guest, and a daemon that cannot see a condition must
// never render as having found none.
func (s Status) EffectiveGuestLiveness() Check {
	if s.GuestLivenessCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.GuestLivenessCheck
}

// Stalled is one operation that will not finish, one instance that will not let
// go, or both. Operation and Kind are empty for an instance whose drain has
// already dead-lettered: there is no operation left to name, and that is exactly
// when the instance is most stuck.
type Stalled struct {
	Operation string `json:"operation,omitempty"`
	Kind      string `json:"kind,omitempty"`
	// Code is the closed lifecycle vocabulary naming the STEP that keeps failing.
	Code            string  `json:"code,omitempty"`
	Instance        string  `json:"instance"`
	Attempts        int     `json:"attempts"`
	RetryingSeconds float64 `json:"retryingSeconds"`
	// DrainState is empty for an instance that is not tearing down.
	DrainState  string  `json:"drainState,omitempty"`
	HeldSeconds float64 `json:"heldSeconds"`
}

// EffectiveProgress keeps a new fleet CLI compatible with an older fleet.v1
// daemon during atomic handoff, exactly as EffectiveOccupancy does. An older
// daemon could not see a stalled drain at all — which is the condition issue
// #233 ran in production unnamed — so its absence is an unspecified check rather
// than a measured pass.
func (s Status) EffectiveProgress() Check {
	if s.ProgressCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.ProgressCheck
}

// EffectiveRunnerVersionCheck is the handoff accessor for the runner-version
// floor judgement. Its absence means the daemon predates issue #206 and never
// looked, which is reported as an unspecified pass rather than as a measured
// "every image is current" — the CLI must not invent a compliance answer an old
// daemon never gave.
//
// Note the deliberate asymmetry with the check itself: absence of the whole
// FIELD is a pass, because that is a version-handoff fact about the daemon.
// Absence of a declared VERSION on a published row is a failure, because that is
// a fact about an image nobody can vouch for.
func (s Status) EffectiveRunnerVersionCheck() Check {
	if s.RunnerVersionCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.RunnerVersionCheck
}

// RunnerImage is one guest image's `actions/runner` version and the floor it is
// judged against. Platform is a closed vocabulary (`linux`, `macOS`): a node has
// exactly one image per platform, and each answers only for the profiles it
// boots.
type RunnerImage struct {
	Platform string `json:"platform"`
	VM       string `json:"vm"`
	// Version is empty when the node declares none for this image, which is a
	// failing state and carries a Reason.
	Version string `json:"version,omitempty"`
	Floor   string `json:"floor"`
	// BelowFloor is the floor verdict, published beside the two versions because a
	// reader comparing them by eye is a reader who will eventually compare 2.9.0
	// against 2.10.0 and be wrong.
	BelowFloor bool `json:"belowFloor"`
	// Reason is empty when the image is compliant.
	Reason string `json:"reason,omitempty"`
}

// EmptyExitBackoff is one queued demand whose instances keep exiting without its job
// (issue #493, ADR 0094). Exits is how many; RetryAt is when it may next launch, which has
// already passed while an attempt is running. No other demand is affected.
type EmptyExitBackoff struct {
	Demand     string    `json:"demand"`
	Scope      string    `json:"scope"`
	Profile    string    `json:"profile"`
	Exits      int       `json:"exits"`
	LastExitAt time.Time `json:"lastExitAt"`
	RetryAt    time.Time `json:"retryAt"`
}

// ImageSignal is one display-only finding about an image generation: Name is
// `runner_version_refused` or `image_generation_not_receiving_jobs`. It fails no check
// and changes no launch decision (ADR 0094).
type ImageSignal struct {
	Name   string `json:"name"`
	Image  string `json:"image"`
	Detail string `json:"detail"`
}

// EffectiveImageToolCheck is the handoff accessor for the tool-drift judgement
// (ADR 0079). Its absence means the daemon predates it or has not published,
// which is reported as an unspecified pass rather than a measured one; the CLI
// says "not reported" rather than inventing coverage.
func (s Status) EffectiveImageToolCheck() Check {
	if s.ImageToolCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.ImageToolCheck
}

// EffectiveCacheGateCheck is the handoff accessor for the cache gate judgement.
// Its absence means the daemon predates it; the CLI says "not reported".
func (s Status) EffectiveCacheGateCheck() Check {
	if s.CacheGateCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.CacheGateCheck
}

// CacheGate is the latest verification of a node's LAN cache gate. An empty URL
// means the node configures none. ProbedAt is when the identity proof was last asked.
// NPMRegistry, NPMReady and NPMProbedAt are additive fleet.v1 fields (ADR 0093): the
// configured candidate a guest may be given, the host's last probe of the gate's npm
// route, and when it asked. None says what a guest received, because a guest also asks
// from its own network and can stay direct while NPMReady is true. All three are absent
// on a node that configures no npm cache.
type CacheGate struct {
	URL         string    `json:"url,omitempty"`
	Verified    bool      `json:"verified"`
	ProbedAt    time.Time `json:"probedAt,omitzero"`
	NPMRegistry string    `json:"npmRegistry,omitempty"`
	NPMReady    *bool     `json:"npmReady,omitempty"`
	NPMProbedAt time.Time `json:"npmProbedAt,omitzero"`
}

// ImageTools is one guest image's declared tool versions and the required ones
// it lacks. Platform is the closed `linux`/`macOS` vocabulary.
type ImageTools struct {
	Platform string   `json:"platform"`
	VM       string   `json:"vm"`
	Declared []string `json:"declared"`
	// Missing is every exact `tool@version` a scale set routed to this image
	// pins and the image does not declare, sorted.
	Missing []string `json:"missing,omitempty"`
	// Drift is the verdict: at least one job on this image is expected to
	// download a tool the image could have carried.
	Drift  bool   `json:"drift"`
	Reason string `json:"reason,omitempty"`
}

// EffectiveReservationCheck is the same handoff accessor for the reservation
// judgement. An older daemon published no reservation at all — which is the
// condition issue #226 exploited — so its absence is reported as an unspecified
// pass rather than as a measured "nothing is held".
func (s Status) EffectiveReservationCheck() Check {
	if s.ReservationCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.ReservationCheck
}

// EffectiveGuestConsoleCheck is the handoff accessor for the guest-console
// judgement, on the same terms as every Effective accessor above: an older
// daemon that never published the field never looked, and an unspecified fact
// must not render as a measured failure.
func (s Status) EffectiveGuestConsoleCheck() Check {
	if s.GuestConsoleCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.GuestConsoleCheck
}

// EffectiveAdmissionCheck reads the admission check an older daemon does not
// publish. Absent is reported as passing: a daemon that cannot say whether it is
// admitting has not said that it is refusing, and inventing a failure from
// silence would fail every node during a rolling update.
func (s Status) EffectiveAdmissionCheck() Check {
	if s.AdmissionCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.AdmissionCheck
}

// EffectiveIngestCheck reads the ingest-delivery check an older daemon does not
// publish. Absent is passing, for the reason every other additive check treats
// it so: silence is not a report of a fault, and failing on absence would fail
// every node during a rolling update.
func (s Status) EffectiveIngestCheck() Check {
	if s.IngestCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.IngestCheck
}

// EffectiveParkedScaleSetCheck reads the parked-scale-set check an older daemon
// does not publish. Absence is a pass for the reason every additive check treats
// it so: a controller that cannot audit has not reported anything. The
// distinct state -- a daemon that publishes the check and has never run an audit
// -- is carried by ParkedScaleSetsAuditedAt, which is nil until one completes,
// and is rendered as "not audited" rather than as health.
func (s Status) EffectiveParkedScaleSetCheck() Check {
	if s.ParkedScaleSetCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.ParkedScaleSetCheck
}

// EffectiveSessionYieldCheck reads the yield check an older daemon does not
// publish. Absence is a pass: a controller that cannot withdraw has not.
func (s Status) EffectiveSessionYieldCheck() Check {
	if s.SessionYieldCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.SessionYieldCheck
}

// EffectiveMembershipCheck reads the membership check an older daemon does not
// publish. Absence is a pass: a controller that runs no watchdog has excluded
// nothing.
func (s Status) EffectiveMembershipCheck() Check {
	if s.MembershipCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.MembershipCheck
}

// EffectiveEmptyExitCheck is the handoff accessor for the empty-exit judgement, on
// the same terms as every Effective accessor: an older daemon judged nothing.
func (s Status) EffectiveEmptyExitCheck() Check {
	if s.EmptyExitCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.EmptyExitCheck
}

// EffectiveOOMProtectionCheck reads the OOM-protection check an older daemon
// does not publish. Absent passes: a daemon that never looked has not measured
// a missing protection.
func (s Status) EffectiveOOMProtectionCheck() Check {
	if s.OOMProtectionCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.OOMProtectionCheck
}

// EffectiveUpdateDrainCheck reads the drain check an older daemon does not
// publish. Absence is a pass: a controller that cannot drain has not.
func (s Status) EffectiveUpdateDrainCheck() Check {
	if s.UpdateDrainCheck == nil {
		return Check{OK: true, Reasons: []string{}}
	}
	return *s.UpdateDrainCheck
}

// GuestConsole is this node's answer to one question: when a Linux guest's
// kernel dies mid-job, will there be anything to read afterwards? BootsLinuxGuests
// is false on a node whose backend boots nothing of the kind, and the pair is
// then trivially satisfied. SerialLogConfigured is the whole point: false means
// the node is silent by construction about exactly the class #236 and #258 and
// #259 died in.
type GuestConsole struct {
	BootsLinuxGuests    bool `json:"bootsLinuxGuests"`
	SerialLogConfigured bool `json:"serialLogConfigured"`
}

// SessionYield reports whether this node currently holds the sessions behind
// its scale sets. Bindings and Withdrawn differ only while a release GitHub
// refused is being retried.
type SessionYield struct {
	Yielded   bool      `json:"yielded"`
	Reason    string    `json:"reason,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Bindings  int       `json:"bindings,omitempty"`
	Withdrawn int       `json:"withdrawn,omitempty"`
}

// Membership is this node's place in the fleet under ADR 0063. Mode is
// `stationary` or `roaming`; State is `serving`, `healing`, `probation` or
// `excluded` -- the worst stage of any bound set; Bindings lists only the sets
// that are not serving.
type Membership struct {
	Mode     string              `json:"mode"`
	State    string              `json:"state"`
	Bindings []MembershipBinding `json:"bindings"`
}

// MembershipBinding is one bound scale set that is not serving.
type MembershipBinding struct {
	Scope      string    `json:"scope"`
	ScaleSetID int       `json:"scaleSetId"`
	Stage      string    `json:"stage"`
	Since      time.Time `json:"since,omitzero"`
	Attempts   int       `json:"attempts,omitempty"`
	Exclusions int       `json:"exclusions,omitempty"`
}

// OOMProtection is the oom_score_adj a Linux node's container guests inherit
// from the daemon, and the value they need. RunsContainerGuests is false on a
// node with no such guest (macOS, or a Linux node with no backend), where
// nothing applies. GuestOOMScoreAdj is absent when the daemon could not read
// its own value, and RequiredOOMScoreAdj when the target is unknown.
type OOMProtection struct {
	RunsContainerGuests bool `json:"runsContainerGuests"`
	GuestOOMScoreAdj    *int `json:"guestOomScoreAdj,omitempty"`
	RequiredOOMScoreAdj *int `json:"requiredOomScoreAdj,omitempty"`
}

// UpdateDrain reports whether this node is draining toward a pending
// generation. PendingSince and Since separate "waiting to start" from
// "draining", which is the difference between a node that is fine and one an
// operator may want to look at.
type UpdateDrain struct {
	Draining     bool      `json:"draining"`
	Candidate    string    `json:"candidate,omitempty"`
	PendingSince time.Time `json:"pendingSince,omitzero"`
	Since        time.Time `json:"since,omitzero"`
}

// Reservation is the aged head the fleet is standing capacity by for.
//
// Axis is a closed vocabulary: `vector` (the head's resource vector does not fit
// the starvation envelope, so it waits on live instances to release),
// `repository_cap` (the vector fits and the head's own repository is at its cap,
// so it waits on one of that repository's instances to exit and freeing CPU
// cannot hasten it), `both`, `none` (neither term refuses the head — a fleet
// reserving a vector for work it could have started), or empty when the plan
// judged nothing.
type Reservation struct {
	Demand      string  `json:"demand"`
	Repo        string  `json:"repo"`
	Profile     string  `json:"profile"`
	CPU         int     `json:"cpu"`
	MemoryMiB   int     `json:"memoryMiB"`
	Slots       int     `json:"slots"`
	HeldSeconds float64 `json:"heldSeconds"`
	// Axis names why the head is not admitted: `vector`, `repository_cap`,
	// `both`, `none`, or empty for a plan that judged nothing because its
	// observation was unusable. `none` is the expensive one — a reservation held
	// for a head the fleet could have started (issue #235).
	//
	// `lendsVector` was published here until ADR 0045 and is gone rather than
	// pinned to true: a reservation withholds ORDER and one repository slot, on
	// every axis, so there is no longer a state for it to distinguish.
	Axis string `json:"axis"`
}

// Envelope is the admission capacity the scheduler's last tick computed.
//
// It is the companion to Reservation: the axis names WHY a head was refused, and
// this names what it was refused AGAINST. `cpu`/`memoryMiB`/`slots` is what
// young work is offered; `agedCpu`/`agedMemoryMiB`/`agedSlots` is what a demand
// past the fairness age is judged against, which is larger by exactly the
// advisory CPU-idle clamp that aged work does not pay. A `vector` hold is read
// against the aged vector, never the young one.
//
// Additive fleet.v1 field: a daemon that predates it omits it, and the zero
// value is indistinguishable from a genuinely empty envelope — which is why the
// field is a pointer.
type Envelope struct {
	CPU           int `json:"cpu"`
	MemoryMiB     int `json:"memoryMiB"`
	Slots         int `json:"slots"`
	AgedCPU       int `json:"agedCpu"`
	AgedMemoryMiB int `json:"agedMemoryMiB"`
	AgedSlots     int `json:"agedSlots"`
}

type Queue struct {
	Profile          string    `json:"profile"`
	Jobs             int       `json:"jobs"`
	OldestEnqueuedAt time.Time `json:"oldestEnqueuedAt"`
	OldestAgeSeconds float64   `json:"oldestAgeSeconds"`
}

// ScopeQueue attributes queue depth to the scope and scale set that own it. The
// aggregated Queue rows above cannot distinguish an idle scope from a busy one
// sharing a profile, which is the question an incident asks first.
type ScopeQueue struct {
	Scope            string    `json:"scope"`
	Profile          string    `json:"profile"`
	ScaleSetID       int64     `json:"scaleSetId"`
	Jobs             int       `json:"jobs"`
	OldestEnqueuedAt time.Time `json:"oldestEnqueuedAt"`
	OldestAgeSeconds float64   `json:"ageSeconds"`
	// Tiers is the same queue broken down by the priority tier each waiting
	// demand was classified into (issue #224). It is additive and absent both on
	// daemons older than the feature and on a fleet that declares no tier, so a
	// consumer must treat its absence as "no policy", never as "no demand".
	Tiers []QueueTier `json:"tiers,omitempty"`
	// Delivered is what this set's own broker session handed the node; Observed
	// is what GitHub's REST view says is queued for it. `jobs` is the larger of
	// the two, which is the right number to schedule against and the wrong number
	// to diagnose with -- taking the maximum is what made a starved session
	// invisible for four hours (issue #292).
	//
	// Additive: both are absent on a daemon that predates them, and zero on a
	// node with no REST observation of that scope.
	Delivered int `json:"delivered,omitempty"`
	Observed  int `json:"observed,omitempty"`
	// SharedLabels reports that another node advertises these labels too, so work
	// GitHub shows queued here may legitimately be the sibling's to run
	// (ADR 0034).
	SharedLabels bool `json:"sharedLabels,omitempty"`
}

// ParkedScaleSet is one runner scale set that exists on GitHub for a configured
// scope and that this node does not serve.
//
// Parked here does not mean parked everywhere: under ADR 0034 a sibling node may
// legitimately own it, and this node cannot read a sibling's configuration. The
// counts are what make a row actionable -- a parked set holding assigned jobs or
// busy runners is work GitHub will offer to nobody else.
type ParkedScaleSet struct {
	Scope      string    `json:"scope"`
	ScaleSetID int       `json:"id"`
	Name       string    `json:"name,omitempty"`
	Assigned   int       `json:"assigned"`
	Busy       int       `json:"busy"`
	Registered int       `json:"registered"`
	ObservedAt time.Time `json:"observedAt"`
}

// StrandedScaleSet is one runner scale set this node binds that GitHub has
// stopped delivering for: GitHub reports assigned jobs and busy runners on it,
// no runner is registered, this node holds no instance for it, and the reading
// has stood longer than the node's boot timeout. HoldingSince is when the
// reading was first seen, and the remedy is to recreate the set
// (`fleet scale-sets recreate`), because the counters are GitHub's own.
type StrandedScaleSet struct {
	Scope        string    `json:"scope"`
	ScaleSetID   int       `json:"id"`
	Name         string    `json:"name,omitempty"`
	Profile      string    `json:"profile,omitempty"`
	Assigned     int       `json:"assigned"`
	Busy         int       `json:"busy"`
	HoldingSince time.Time `json:"holdingSince"`
	ObservedAt   time.Time `json:"observedAt"`
	Reason       string    `json:"reason,omitempty"`
}

// QueueTier is one priority tier's share of a scope queue. `tier` is the
// declared tier name, or `default` for the tier every unmatched demand lands in.
type QueueTier struct {
	Tier             string    `json:"tier"`
	Jobs             int       `json:"jobs"`
	OldestEnqueuedAt time.Time `json:"oldestEnqueuedAt"`
	OldestAgeSeconds float64   `json:"ageSeconds"`
}

type Instance struct {
	Profile   string `json:"profile"`
	Count     int    `json:"count"`
	CPU       int    `json:"cpu"`
	MemoryMiB int    `json:"memoryMiB"`
}

type Observation struct {
	Name       string    `json:"name"`
	Freshness  string    `json:"freshness"`
	ObservedAt time.Time `json:"observedAt"`
	AgeSeconds float64   `json:"ageSeconds"`
	// Detail is an optional bounded, credential-free diagnostic (e.g. the
	// scheduler plan block reason) so `fleetctl status`/`doctor` can explain a
	// non-fresh observation without exposing free-form error text.
	Detail string `json:"detail,omitempty"`
}

type OperationSummary struct {
	Retrying int `json:"retrying"`
	Dead     int `json:"dead"`
	// Failures explains the retrying and dead counts. Each entry pairs an
	// operation kind with one closed-vocabulary failure code — never stored
	// upstream text — so an operator can tell a busy-runner refusal from a
	// permission regression without opening the database. Absent on older
	// daemons, which published only the counts.
	Failures []OperationFailure `json:"failures,omitempty"`
	// DeadLetters names the individual parked operations behind the dead count, so
	// an operator can discharge one by identity instead of guessing it from logs.
	// Absent on older daemons and on a fleet with no dead letters.
	DeadLetters []DeadLetter `json:"deadLetters,omitempty"`
}

// OperationFailure is the bounded per-code view of operations that are not
// progressing. Attempts is the worst attempt count in the group, which is what
// distinguishes a momentary retry from a cleanup that has been stuck for hours.
type OperationFailure struct {
	Kind     string `json:"kind"`
	Code     string `json:"code"`
	Count    int    `json:"count"`
	Attempts int    `json:"attempts"`
}

type Warning struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Remediation string `json:"remediation"`
}
