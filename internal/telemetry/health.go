package telemetry

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultReadyTickTTL           = 30 * time.Second
	defaultLiveTickTTL            = 2 * time.Minute
	defaultCriticalObservationTTL = 45 * time.Second
	defaultQueueSLO               = 10 * time.Minute
	defaultQueueIncidentSLO       = 30 * time.Minute
	// defaultStalledAttempts is how many failed attempts a durable operation may
	// spend before it is worth waking someone for. A healthy lifecycle operation
	// succeeds on its first attempt; the stop ladder has stopped being polite by
	// its sixth, so six failures is the earliest point at which repetition has
	// provably not helped (ADR 0039).
	defaultStalledAttempts = 6
	// defaultDrainHold is how long an instance may sit in a cleanup state before
	// the same is true of it. A healthy drain takes seconds. The 2026-08-10
	// incident spent 82 minutes in `deregistering` with nothing naming it.
	defaultDrainHold = 10 * time.Minute
)

var (
	errClockRequired       = errors.New("telemetry: clock is required")
	errInvalidHealthConfig = errors.New("telemetry: invalid health configuration")
	errUnknownObservation  = errors.New("telemetry: unknown observation")
	errInvalidObservation  = errors.New("telemetry: invalid observation freshness")
	errUnknownProfile      = errors.New("telemetry: unknown profile")
	errInvalidMetric       = errors.New("telemetry: invalid metric value")
	errInvalidMode         = errors.New("telemetry: invalid host mode")
)

// Clock makes all health and metric calculations deterministic in tests.
type Clock interface {
	Now() time.Time
}

type ObservationFreshness string

const (
	ObservationFresh       ObservationFreshness = "fresh"
	ObservationStale       ObservationFreshness = "stale"
	ObservationUnavailable ObservationFreshness = "unavailable"
)

type Mode string

const (
	ModeIdle        Mode = "idle"
	ModeLinux       Mode = "linux"
	ModeMacOS       Mode = "macos"
	ModeMixed       Mode = "mixed"
	ModeMaintenance Mode = "maintenance"
)

type HealthConfig struct {
	ReadyTickTTL           time.Duration
	LiveTickTTL            time.Duration
	CriticalObservationTTL time.Duration
	QueueSLO               time.Duration
	QueueIncidentSLO       time.Duration
	// StalledAttempts and DrainHold are the two thresholds the progress check
	// judges against: how many failed attempts an operation may spend, and how
	// long an instance may be held in a cleanup state.
	StalledAttempts      int
	DrainHold            time.Duration
	Profiles             []string
	CriticalObservations []string
	// FailureComponents is the closed set of control-plane loops whose failures
	// may be counted. Naming them here rather than inside telemetry keeps the
	// loop inventory with the process that starts the loops, exactly as
	// CriticalObservations keeps the observation inventory with its wiring.
	FailureComponents []string
	// AdmissionFloors are the guardrail thresholds the host probe judges pressure
	// against. They are carried here for one reason: so the admission check can
	// say "58 GiB free, floor 60" instead of "disk reserve", which is the whole
	// difference between a finding an operator can act on and a category.
	AdmissionFloors AdmissionFloors
}

// AdmissionFloors mirrors the configured host guardrails. Zero means a floor the
// operator did not set, and an unset floor is never rendered as `0` — a node is
// not "0 GiB from its disk floor", it simply has no disk floor.
type AdmissionFloors struct {
	MinFreeDiskGiB        int
	MinFreeInodePercent   float64
	MinAvailableMemoryMiB int
	MaxSwapUsedMiB        int
	MinFreeSwapMiB        int
	MaxLoadAverage        float64
	MinCPUIdlePercent     float64
}

type QueueMetrics struct {
	Count            int
	OldestEnqueuedAt time.Time
}

// ScopeQueueMetrics is one binding's queue depth attributed to its scope, so the
// per-profile aggregate above never hides an idle scope behind a busy one.
type ScopeQueueMetrics struct {
	Scope            string
	Profile          string
	ScaleSetID       int64
	Count            int
	OldestEnqueuedAt time.Time
	// Tiers is the same depth broken down by the priority tier each waiting
	// demand was classified into (issue #224). It is empty for a fleet that
	// declares no tier.
	Tiers []QueueTierMetrics
	// Delivered is what this set's own broker session handed the node; Observed is
	// what GitHub's REST view says is queued for it. Count is the larger, which is
	// the right number to schedule against and the wrong one to diagnose with.
	//
	// The gap is issue #292's first ask. A scale set that stops being OFFERED jobs
	// reads healthy from every signal the node owns -- its session polls fine, its
	// queue is empty, so the queue SLO has nothing to breach -- and taking the
	// maximum is what makes the divergence invisible.
	Delivered int
	Observed  int
	// SharedLabels reports that this set is not alone on its labels, so work
	// GitHub shows queued here may legitimately be a sibling node's to run.
	SharedLabels bool
}

// ParkedScaleSetMetric is one runner scale set that exists on GitHub for a
// configured scope and that this node's configuration does not name.
//
// A parked set holding nothing is ordinary and informational: under ADR 0034 a
// set parked here is very often bound on a SIBLING node, and this node cannot
// read a sibling's configuration. A parked set HOLDING work is the finding
// regardless, because GitHub has already routed those jobs to it and will offer
// them to nobody else.
type ParkedScaleSetMetric struct {
	Scope      string
	ScaleSetID int
	Name       string
	// Labels are what the set advertises, which is what lets a node prove a
	// sibling's alias foreign without reading the sibling's configuration
	// (issue #410).
	Labels   []string
	Assigned int
	Busy     int
	// Registered is GitHub's own count of runners registered against the
	// set. A registered runner is proof of a listener, so a parked set with
	// one is a sibling's traffic, not a stranding.
	Registered int
	ObservedAt time.Time
	// UnassignedSince is the start of an earlier audit since which every one saw no
	// assigned job, for longer than GitHub needs to take a job back from a dead
	// runner (ADR 0115). It is zero while no such audit exists.
	UnassignedSince time.Time
}

// ScaleSetInstanceMetric is how many live instances this node holds for one
// scale set it serves. The per-profile InstanceMetrics beside it cannot answer
// this: every production node binds one profile to several scale sets, so a
// profile total would let one set's healthy instance refute another set's
// stranding (ADR 0056).
//
// The rows are published as a whole set each tick. A set with no instance is
// present with Count 0 -- an observation -- and a set that is missing was not
// observed at all, which is what a daemon that has not completed a tick, or
// one whose inventory is unavailable, publishes.
type ScaleSetInstanceMetric struct {
	Scope      string
	ScaleSetID int
	Profile    string
	Count      int
}

// StrandedScaleSetMetric is one scale set this node BINDS that GitHub has
// stopped delivering work for: its counters say the set holds assigned jobs and
// busy runners, no runner is registered against it, this node holds no instance
// for it, and that reading has stood longer than a boot takes (issue #336, ADR
// 0056).
//
// Unlike ParkedScaleSetMetric every term here is a fact about THIS node and the
// object it polls, so the row is a verdict rather than evidence, and a row
// published here fails the ingest-delivery check by construction. Reason is the
// detector's own sentence, carried rather than rebuilt so the command surface
// and the doctor row can never word the same fault differently.
type StrandedScaleSetMetric struct {
	Scope        string
	ScaleSetID   int
	Name         string
	Profile      string
	Assigned     int
	Busy         int
	HoldingSince time.Time
	ObservedAt   time.Time
	Reason       string
}

// QueueTierMetrics is one priority tier's share of one scope's queue. Rank
// travels with the name so a renderer orders tiers as the operator declared
// them without reading the configuration.
type QueueTierMetrics struct {
	Tier             string
	Rank             int
	Count            int
	OldestEnqueuedAt time.Time
}

type InstanceMetrics struct {
	Count     int
	CPU       int
	MemoryMiB int
}

// OccupancyMetric is one instance's hold on the resource vector its profile
// reserves. It is deliberately per-instance rather than per-profile: the
// condition it exists to make visible is a SINGLE instance holding a vector too
// long (issue #223), and a per-profile aggregate averages that away. The set is
// bounded by maxOccupancy for the same reason the dead-letter set is.
type OccupancyMetric struct {
	Instance   string
	Profile    string
	Repo       string
	CPU        int
	MemoryMiB  int
	Age        time.Duration
	Budget     time.Duration
	Warned     bool
	OverBudget bool
	// StarvesQueuedDemand reports that queued work would fit inside the vector
	// this instance is holding. An over-budget hold with nothing waiting is a
	// slow job; an over-budget hold with work that fits behind it is the fleet
	// incident, and only the second is worth waking anyone for.
	StarvesQueuedDemand bool
	HelpsSet            int64
}

// ReservationMetric is the vector the scheduler is holding for its aged
// global-FIFO head, and WHY it is holding it.
//
// It exists because issue #226 was invisible on a live fleet. A reserved head
// its own repository cap was holding sterilized the residual for the entire
// runtime of the blocking job, and nothing published named the reservation, its
// repository, or which axis held it -- so no artifact would have shown the
// wedge, and only a deterministic simulator found it. `grep reservation` over
// the authority log returned nothing at all, because there was nothing to find.
//
// Axis is the closed vocabulary scheduler.ReservationAxis defines: `vector`,
// `repository_cap`, `both`, `none`, or empty when the plan judged nothing. It is
// the operator's whole diagnosis. A `vector` hold ends when live instances
// release; a `repository_cap` hold ends only when one of the head's OWN
// repository's instances exits, and freeing CPU cannot hasten it by a tick.
type ReservationMetric struct {
	// Demand and Repo name the head. They travel in the status document, never
	// as metric labels: a demand key is unbounded cardinality.
	Demand    string
	Repo      string
	Profile   string
	CPU       int
	MemoryMiB int
	Slots     int
	Held      time.Duration
	Axis      string
}

// EnvelopeMetric is the admission capacity the scheduler's last tick computed:
// what it was willing to hand out to young work, and what it judged an aged head
// against.
//
// It is the companion to ReservationMetric and exists for the other half of the
// same question. The axis says WHY a head was refused; this says what it was
// refused AGAINST. Without it, "the head is 2 CPU / 4096 MiB and the box has 6"
// is not an argument an operator can finish: the real envelope is the host
// budget, the Linux-when-macOS-idle cap, the static-or-elastic model, the guard
// clamps and the live cohort folded together, and on 2026-08-23 reconstructing
// it by hand over SSH took hours and reached the wrong conclusion (issue #263).
//
// The two vectors differ in exactly one term — aged work escapes the advisory
// CPU-idle clamp — and that term is the one that makes the arithmetic look
// impossible from outside.
type EnvelopeMetric struct {
	CPU           int
	MemoryMiB     int
	Slots         int
	AgedCPU       int
	AgedMemoryMiB int
	AgedSlots     int
}

type ObservationMetric struct {
	Freshness  ObservationFreshness
	ObservedAt time.Time
	// Detail is a bounded, credential-free diagnostic (e.g. a scheduler plan
	// block reason). It is optional and empty for observations that carry none.
	Detail string
}

// SessionYieldedObservation is the one detail that turns a stale critical
// observation into a decision rather than a fault: this node released the
// scale-set session behind that binding under ADR 0047, so it observed nothing
// because it chose to observe nothing. Healthy excuses exactly this detail and
// nothing else; Ready excuses none of it, because a node that is not listening
// is not admitting. It is a constant so the daemon that writes it and the
// predicate that reads it cannot drift apart.
const SessionYieldedObservation = "session_yielded"

// RESTInventoryObservationPrefix names a scope's REST job inventory among the
// critical observations. Healthy excuses one that is stale — it answered at
// least once in this process and its loop is still writing it — because a
// slow, failing or budget-deferred GitHub listing is an external answer to a
// working loop, and the scale-set stream for the same scope is judged on its
// own (ADR 0088, issue #449). Ready excuses none of it. A constant so the
// daemon that names the observation and the predicate that reads it cannot
// drift apart.
const RESTInventoryObservationPrefix = "github-rest-"

type HostPressureMetric struct {
	AvailableMemoryMiB int64
	FreeDiskGiB        int64
	// FreeInodes and TotalInodes are the guest-storage filesystem's inode
	// counts (issue #423). TotalInodes zero is a filesystem with no fixed inode
	// limit, such as btrfs, for which the inode floor does not apply.
	FreeInodes  int64
	TotalInodes int64
	// DiskMount and InodeMount say which filesystem the figures are about, on a
	// node that measures more than one disk (issue #616).
	DiskMount   string
	InodeMount  string
	SwapUsedMiB int64
	// SwapTotalMiB is the host's configured swap, so the swap reserve can be
	// rendered as what is left of it (issue #546). Zero is a host with no fixed
	// swap total, to which the reserve does not apply.
	SwapTotalMiB int64
	SwapOuts     int64
	// SwapOutRatePerSecond and SwapOutRateObserved are the swap guardrail's
	// deciding signal: the level is refused only when the host is also paging
	// out (ADR 0018). An unobserved rate is a fail-closed fallback to the level,
	// not a measurement of a quiet host.
	SwapOutRatePerSecond float64
	SwapOutRateObserved  bool
	// MemoryStallPercent and MemoryStallObserved are the stall that
	// corroborates swap pressure (ADR 0102). An unobserved stall is a host that
	// does not report one, never a quiet host.
	MemoryStallPercent  float64
	MemoryStallObserved bool
	CPUIdlePercent      float64
	LoadAverage         float64
	AdmissionAllowed    bool
	AdmissionReason     string
	// AdmissionSince is when the current admission state began (issue #436).
	// Zero is a daemon that has not yet observed its gate.
	AdmissionSince time.Time
}

// Snapshot is an immutable point-in-time copy suitable for rendering.
type Snapshot struct {
	UndeliveredJobs    []string
	Revision           uint64
	Now                time.Time
	LastLoopTick       time.Time
	LastSuccessfulTick time.Time
	Mode               Mode
	Queues             map[string]QueueMetrics
	ScopeQueues        []ScopeQueueMetrics
	Instances          map[string]InstanceMetrics
	Observations       map[string]ObservationMetric
	OperationRetries   int
	DeadOperations     int
	OperationFailures  []OperationFailure
	ComponentFailures  []ComponentFailure
	DeadLetters        []DeadLetter
	Stalled            []Stalled
	Occupancy          []OccupancyMetric
	GuestSilences      []GuestSilenceMetric
	RunnerImages       []RunnerImageMetric
	EmptyExitBackoffs  []EmptyExitBackoffMetric
	ImageSignals       []ImageSignalMetric
	// ImageToolsPublished separates "published, nothing drifted" from "never
	// published", which ImageTools alone cannot (AGENTS.md rule 4).
	ImageTools          []ImageToolsMetric
	ImageToolsPublished bool
	// CacheGate is the latest verification of the LAN cache gate (ADR 0078), and
	// CacheGatePublished separates "no gate configured" from "never looked".
	CacheGate          CacheGateMetric
	CacheGatePublished bool
	GuestTraffic       []GuestTrafficSeries
	GuestConsole       *GuestConsoleMetric
	Policy             *PolicyMetric
	SessionYield       *SessionYieldMetric
	Membership         *MembershipMetric
	UpdateDrain        *UpdateDrainMetric
	OOMProtection      *OOMProtectionMetric
	Reservation        *ReservationMetric
	Envelope           EnvelopeMetric
	AdmissionFloors    AdmissionFloors
	// ParkedScaleSets is what the last completed parked-scale-set audit found,
	// and ParkedScaleSetsAuditedAt is when it completed. A zero time means no
	// audit has ever run on this node -- an observe-mode daemon never runs one --
	// which is reported as "not audited" and never as a pass.
	AuditedScaleSets         []ParkedScaleSetMetric
	ParkedScaleSets          []ParkedScaleSetMetric
	ParkedScaleSetsAuditedAt time.Time
	// ScaleSetInstances is the per-set instance count the stranded-set detector
	// reads. Nil is "not observed", never "no instance anywhere".
	ScaleSetInstances []ScaleSetInstanceMetric
	// StrandedScaleSets is what the last completed audit found on the sets this
	// node SERVES. It is empty on every healthy node and on every node that has
	// never audited; the audit timestamp beside the parked rows is what tells
	// those two apart, exactly as it does there.
	StrandedScaleSets []StrandedScaleSetMetric
	// QueueSLO is how long queued work may wait before it is a finding. It is
	// carried on the snapshot so a check that needs it stays a pure function of
	// one observation.
	QueueSLO       time.Duration
	HostPressure   HostPressureMetric
	ObservationTTL time.Duration
	// SuccessfulTickTTL is how old the last successful tick may be before this
	// daemon stops calling itself healthy. It rides on the snapshot so both
	// readiness predicates stay pure functions of one observation, exactly as
	// admissionResult is.
	SuccessfulTickTTL time.Duration
}

type HealthResult struct {
	OK      bool
	Reasons []string
}

// Health owns the small in-memory telemetry state. Every read and update is
// protected by one mutex so a rendered snapshot cannot combine two ticks.
type Health struct {
	mu sync.RWMutex

	clock                  Clock
	createdAt              time.Time
	readyTickTTL           time.Duration
	liveTickTTL            time.Duration
	criticalObservationTTL time.Duration
	queueSLO               time.Duration
	queueIncidentSLO       time.Duration
	stalledAttempts        int
	drainHold              time.Duration
	profiles               map[string]struct{}
	critical               map[string]struct{}
	failureComponents      map[string]struct{}

	lastLoopTick        time.Time
	lastSuccessfulTick  time.Time
	mode                Mode
	queues              map[string]QueueMetrics
	scopeQueues         []ScopeQueueMetrics
	undeliveredJobs     map[string][]string
	parkedScaleSets     []ParkedScaleSetMetric
	scaleSetInstances   []ScaleSetInstanceMetric
	strandedScaleSets   []StrandedScaleSetMetric
	auditedScaleSets    []ParkedScaleSetMetric
	parkedAuditedAt     time.Time
	instances           map[string]InstanceMetrics
	observations        map[string]ObservationMetric
	operationRetries    int
	deadOperations      int
	operationFailures   []OperationFailure
	componentFailures   map[componentFailureKey]int
	deadLetters         []DeadLetter
	stalled             []Stalled
	occupancy           []OccupancyMetric
	guestSilences       []GuestSilenceMetric
	runnerImages        []RunnerImageMetric
	emptyExitBackoffs   []EmptyExitBackoffMetric
	imageSignals        []ImageSignalMetric
	imageTools          []ImageToolsMetric
	imageToolsPublished bool
	cacheGate           CacheGateMetric
	cacheGatePublished  bool
	guestTraffic        map[guestTrafficKey]*GuestTrafficSeries
	guestConsole        *GuestConsoleMetric
	policy              *PolicyMetric
	sessionYield        *SessionYieldMetric
	membership          *MembershipMetric
	updateDrain         *UpdateDrainMetric
	oomProtection       *OOMProtectionMetric
	reservation         *ReservationMetric
	envelope            EnvelopeMetric
	admissionFloors     AdmissionFloors
	hostPressure        HostPressureMetric
	revision            uint64
}

func NewHealth(clock Clock, config HealthConfig) (*Health, error) {
	if clock == nil {
		return nil, errClockRequired
	}
	if config.ReadyTickTTL < 0 || config.LiveTickTTL < 0 || config.CriticalObservationTTL < 0 ||
		config.QueueSLO < 0 || config.QueueIncidentSLO < 0 || config.StalledAttempts < 0 || config.DrainHold < 0 {
		return nil, errInvalidHealthConfig
	}
	if config.StalledAttempts == 0 {
		config.StalledAttempts = defaultStalledAttempts
	}
	if config.DrainHold == 0 {
		config.DrainHold = defaultDrainHold
	}
	if config.ReadyTickTTL == 0 {
		config.ReadyTickTTL = defaultReadyTickTTL
	}
	if config.LiveTickTTL == 0 {
		config.LiveTickTTL = defaultLiveTickTTL
	}
	if config.CriticalObservationTTL == 0 {
		config.CriticalObservationTTL = defaultCriticalObservationTTL
	}
	if config.QueueSLO == 0 {
		config.QueueSLO = defaultQueueSLO
	}
	if config.QueueIncidentSLO == 0 {
		config.QueueIncidentSLO = defaultQueueIncidentSLO
	}
	if config.QueueIncidentSLO < config.QueueSLO {
		return nil, errInvalidHealthConfig
	}
	if config.LiveTickTTL <= config.ReadyTickTTL {
		return nil, errInvalidHealthConfig
	}
	profiles, ok := uniqueNames(config.Profiles)
	if !ok {
		return nil, errInvalidHealthConfig
	}
	critical, ok := uniqueNames(config.CriticalObservations)
	if !ok {
		return nil, errInvalidHealthConfig
	}
	failureComponents, ok := uniqueNames(config.FailureComponents)
	if !ok {
		return nil, errInvalidHealthConfig
	}

	now := clock.Now()
	h := &Health{
		clock: clock, createdAt: now,
		readyTickTTL: config.ReadyTickTTL, liveTickTTL: config.LiveTickTTL,
		criticalObservationTTL: config.CriticalObservationTTL,
		queueSLO:               config.QueueSLO, queueIncidentSLO: config.QueueIncidentSLO,
		stalledAttempts: config.StalledAttempts, drainHold: config.DrainHold,
		profiles: profiles, critical: critical, failureComponents: failureComponents, mode: ModeIdle,
		admissionFloors:   config.AdmissionFloors,
		componentFailures: make(map[componentFailureKey]int, len(failureComponents)),
		queues:            make(map[string]QueueMetrics, len(profiles)),
		instances:         make(map[string]InstanceMetrics, len(profiles)),
		observations:      make(map[string]ObservationMetric, len(critical)),
	}
	for name := range critical {
		h.observations[name] = ObservationMetric{Freshness: ObservationUnavailable}
	}
	return h, nil
}

func uniqueNames(names []string) (map[string]struct{}, bool) {
	result := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			return nil, false
		}
		if _, exists := result[name]; exists {
			return nil, false
		}
		result[name] = struct{}{}
	}
	return result, true
}

func (h *Health) RecordTick(successful bool) {
	now := h.clock.Now()
	h.mu.Lock()
	h.revision++
	h.lastLoopTick = now
	if successful {
		h.lastSuccessfulTick = now
	}
	h.mu.Unlock()
}

func (h *Health) RecordObservation(name string, freshness ObservationFreshness) error {
	return h.RecordObservationDetail(name, freshness, "")
}

// RecordObservationDetail records a critical observation together with a
// bounded, credential-free diagnostic detail. The detail is closed vocabulary
// (see scheduler.Plan.Reason) and must never carry wrapped error text.
func (h *Health) RecordObservationDetail(name string, freshness ObservationFreshness, detail string) error {
	if !validFreshness(freshness) {
		return errInvalidObservation
	}
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.critical[name]; !ok {
		return errUnknownObservation
	}
	h.observations[name] = ObservationMetric{Freshness: freshness, ObservedAt: now, Detail: detail}
	h.revision++
	return nil
}

func validFreshness(freshness ObservationFreshness) bool {
	return freshness == ObservationFresh || freshness == ObservationStale || freshness == ObservationUnavailable
}

func (h *Health) SetQueue(profile string, count int, oldestEnqueuedAt time.Time) error {
	if count < 0 {
		return errInvalidMetric
	}
	now := h.clock.Now()
	if oldestEnqueuedAt.After(now) || (count > 0 && oldestEnqueuedAt.IsZero()) {
		return errInvalidMetric
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.profiles[profile]; !ok {
		return errUnknownProfile
	}
	if count == 0 {
		oldestEnqueuedAt = time.Time{}
	}
	h.queues[profile] = QueueMetrics{Count: count, OldestEnqueuedAt: oldestEnqueuedAt}
	return nil
}

// SetScopeQueues replaces the per-scope breakdown. It is a whole-set replacement
// because a binding that disappears from configuration must stop being reported,
// and a partial update cannot express that.
func (h *Health) SetScopeQueues(rows []ScopeQueueMetrics) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, row := range rows {
		if row.Scope == "" || row.Profile == "" || row.Count < 0 {
			return errInvalidMetric
		}
		for _, tier := range row.Tiers {
			if tier.Tier == "" || tier.Count < 0 {
				return errInvalidMetric
			}
		}
	}
	h.scopeQueues = cloneScopeQueues(rows)
	h.revision++
	return nil
}

// cloneScopeQueues copies the rows AND the tier slice inside each one. A
// shallow copy would publish storage the caller still owns, which is exactly the
// data race a snapshot exists to prevent.
func cloneScopeQueues(rows []ScopeQueueMetrics) []ScopeQueueMetrics {
	out := append([]ScopeQueueMetrics(nil), rows...)
	for i := range out {
		out[i].Tiers = append([]QueueTierMetrics(nil), rows[i].Tiers...)
	}
	return out
}

// cloneParkedScaleSets copies the rows and each row's label slice, for the same
// reason cloneScopeQueues does.
func cloneParkedScaleSets(rows []ParkedScaleSetMetric) []ParkedScaleSetMetric {
	out := append([]ParkedScaleSetMetric(nil), rows...)
	for i := range out {
		out[i].Labels = append([]string(nil), rows[i].Labels...)
	}
	return out
}

// SetParkedScaleSets publishes one completed audit of the scale sets GitHub
// holds for this node's scopes.
//
// An audit that found nothing parked is still an audit and is published as an
// empty set, because "no parked set holds work" and "nobody looked" are
// different states and the second must never render as the first — that
// conflation is the whole of issue #164, where every signal read PASS while two
// jobs sat assigned to a set no daemon polled for 4.5 hours.
func (h *Health) SetParkedScaleSets(rows []ParkedScaleSetMetric, observedAt time.Time) error {
	return h.SetScaleSetAudit(nil, rows, observedAt)
}

// SetScaleSetAudit publishes the complete audit alongside its parked subset.
// Bound rows are needed to diagnose unassigned jobs across every matching set.
func (h *Health) SetScaleSetAudit(all, rows []ParkedScaleSetMetric, observedAt time.Time) error {
	for _, row := range append(append([]ParkedScaleSetMetric(nil), all...), rows...) {
		if row.Scope == "" || row.ScaleSetID <= 0 || row.Assigned < 0 || row.Busy < 0 {
			return errInvalidMetric
		}
	}
	if observedAt.IsZero() {
		return errInvalidMetric
	}
	h.mu.Lock()
	h.auditedScaleSets = cloneParkedScaleSets(all)
	h.parkedScaleSets = cloneParkedScaleSets(rows)
	h.parkedAuditedAt = observedAt.UTC()
	h.revision++
	h.mu.Unlock()
	return nil
}

// SetScaleSetInstances publishes this tick's per-set instance counts as a whole
// set, so a binding removed from configuration stops being reported and an
// unobservable inventory publishes nothing rather than a fleet of empty sets.
func (h *Health) SetScaleSetInstances(rows []ScaleSetInstanceMetric) error {
	for _, row := range rows {
		if row.Scope == "" || row.ScaleSetID <= 0 || row.Count < 0 {
			return errInvalidMetric
		}
	}
	h.mu.Lock()
	h.scaleSetInstances = append([]ScaleSetInstanceMetric(nil), rows...)
	h.revision++
	h.mu.Unlock()
	return nil
}

// SetStrandedScaleSets publishes the bound sets the last completed audit found
// GitHub has stopped delivering for. A later audit that found none clears them:
// the fault is a live reading, never a latch, and a set GitHub resumed
// delivering for must stop failing the node the moment it does.
//
// A row that names no scale set or carries no sentence is refused rather than
// published, because a row here fails the node's ingest-delivery check and a
// check must never fail on a malformed publication.
func (h *Health) SetStrandedScaleSets(rows []StrandedScaleSetMetric) error {
	for _, row := range rows {
		if row.Scope == "" || row.ScaleSetID <= 0 || row.Assigned < 0 || row.Busy < 0 ||
			strings.TrimSpace(row.Reason) == "" {
			return errInvalidMetric
		}
	}
	h.mu.Lock()
	h.strandedScaleSets = append([]StrandedScaleSetMetric(nil), rows...)
	h.revision++
	h.mu.Unlock()
	return nil
}

func (h *Health) SetInstances(profile string, count, cpu, memoryMiB int) error {
	if count < 0 || cpu < 0 || memoryMiB < 0 {
		return errInvalidMetric
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.profiles[profile]; !ok {
		return errUnknownProfile
	}
	h.instances[profile] = InstanceMetrics{Count: count, CPU: cpu, MemoryMiB: memoryMiB}
	h.revision++
	return nil
}

// OperationFailure is the bounded per-code view of durable operations that are
// not progressing.
type OperationFailure struct {
	Kind     string
	Code     string
	Count    int
	Attempts int
}

// UnclassifiedFailureReason stands in for a failure whose cause the classifier
// could not name. An empty label would still be a series, so it is better to
// name the gap: a rising unclassified count is itself the signal that a failure
// path is missing from the closed vocabulary.
const UnclassifiedFailureReason = "unclassified"

// ComponentFailure counts one control-plane loop's failures under one bounded
// reason. It is monotonic for the life of the process.
//
// The reporter that logs these failures rate-limits to one line per component
// and reason per minute, so the log records that a loop failed but never how
// often. During the 2026-08-02 wedge that turned roughly one failure per tick
// into eight log lines, and nothing in the metrics distinguished a loop that
// failed once from one that had not committed anything for half an hour: the
// only ingest-adjacent series, fleet_observation_fresh, is a gauge that
// self-heals faster than a scrape interval.
type ComponentFailure struct {
	Component string
	Reason    string
	Count     int
}

// maxOperationFailures bounds both the status document and the metric label
// cardinality. The producing vocabulary is closed and far smaller than this.
const maxOperationFailures = 32

// boundedFailureToken is the grammar every published kind and code must satisfy.
// The durable side already reduces stored text to a closed vocabulary; this is
// the independent boundary check that keeps upstream text, URLs, and credential
// material out of the operator API even if a future producer regresses.
var boundedFailureToken = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(:[a-z][a-z0-9_]{0,31})?$`)

// SetOperationFailures publishes why operations are retrying or dead. An empty
// aggregate is the healthy case; anything unbounded is rejected outright rather
// than truncated, so a rejected observation never masquerades as "no failures".
func (h *Health) SetOperationFailures(failures []OperationFailure) error {
	if len(failures) > maxOperationFailures {
		return errInvalidMetric
	}
	recorded := make([]OperationFailure, 0, len(failures))
	for _, failure := range failures {
		if failure.Count < 0 || failure.Attempts < 0 || !boundedFailureToken.MatchString(failure.Kind) ||
			!boundedFailureToken.MatchString(failure.Code) {
			return errInvalidMetric
		}
		recorded = append(recorded, failure)
	}
	h.mu.Lock()
	h.revision++
	h.operationFailures = recorded
	h.mu.Unlock()
	return nil
}

// DeadLetter is the identified view of one parked durable operation. It carries
// the identity the aggregate withholds, because an operator cannot discharge a
// count.
type DeadLetter struct {
	OperationID string
	Kind        string
	Code        string
	ResourceID  string
	Attempts    int
	Parked      bool
}

// maxDeadLetters bounds the published document. Dead-lettering takes 720 failed
// attempts, so a fleet with more parked operations than this has a systemic fault
// that the failure aggregate and the degraded observation already report.
const maxDeadLetters = 32

// boundedResourceID is the grammar a published resource identity must satisfy. It
// admits exactly the controller's own VM and operation identifiers, which keeps
// any future producer from routing arbitrary text through the operator API.
var boundedResourceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// SetDeadLetters publishes the parked operations an operator may discharge. An
// over-long or ungrammatical set is rejected outright rather than truncated, so a
// rejected observation can never masquerade as "nothing is parked" — the reading
// that would silently re-enable automatic updates on a fleet that is not parked
// at all.
func (h *Health) SetDeadLetters(letters []DeadLetter) error {
	if len(letters) > maxDeadLetters {
		return errInvalidMetric
	}
	recorded := make([]DeadLetter, 0, len(letters))
	for _, letter := range letters {
		if letter.Attempts < 0 || !boundedResourceID.MatchString(letter.OperationID) ||
			!boundedResourceID.MatchString(letter.ResourceID) ||
			!boundedFailureToken.MatchString(letter.Kind) || !boundedFailureToken.MatchString(letter.Code) {
			return errInvalidMetric
		}
		recorded = append(recorded, letter)
	}
	h.mu.Lock()
	h.revision++
	h.deadLetters = recorded
	h.mu.Unlock()
	return nil
}

// maxOccupancy bounds the published set. The fleet's physical envelope cannot
// hold this many instances at once on any node it runs on, so an over-long set
// is a producer fault rather than a busy host.
const maxOccupancy = 32

// SetOccupancy publishes how long each live instance has held its vector. It
// replaces the whole set rather than merging, because an instance that released
// its vector must disappear from the document; a merged map would keep
// reporting a hold that has ended. An over-long or ungrammatical set is rejected
// outright rather than truncated, so a rejected observation can never
// masquerade as "nothing is holding anything for too long".
func (h *Health) SetOccupancy(occupancy []OccupancyMetric) error {
	if len(occupancy) > maxOccupancy {
		return errInvalidMetric
	}
	recorded := make([]OccupancyMetric, 0, len(occupancy))
	for _, metric := range occupancy {
		if metric.Age < 0 || metric.Budget < 0 || metric.CPU < 0 || metric.MemoryMiB < 0 ||
			!boundedResourceID.MatchString(metric.Instance) {
			return errInvalidMetric
		}
		if _, ok := h.profiles[metric.Profile]; !ok {
			return errUnknownProfile
		}
		recorded = append(recorded, metric)
	}
	h.mu.Lock()
	h.revision++
	h.occupancy = recorded
	h.mu.Unlock()
	return nil
}

// Occupancy reports whether any instance is holding its vector past its
// profile's budget WHILE queued work that would fit it waits. Either half alone
// is not a fault: a long job is allowed to be long, and a queue is allowed to be
// deep. Together they are the 2026-08-09 incident, and they are what `fleet
// doctor` must name while it is happening rather than afterwards (ADR 0036).
func (h *Health) Occupancy() HealthResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	reasons := []string{}
	for _, metric := range h.occupancy {
		if !metric.OverBudget || !metric.StarvesQueuedDemand {
			continue
		}
		reasons = append(reasons, "instance "+metric.Instance+" of profile "+metric.Profile+
			" has held "+strconv.Itoa(metric.CPU)+" cpu / "+strconv.Itoa(metric.MemoryMiB)+
			" MiB for "+metric.Age.Round(time.Second).String()+" against a "+
			metric.Budget.Round(time.Second).String()+" budget, and queued work fits it")
	}
	return HealthResult{OK: len(reasons) == 0, Reasons: reasons}
}

// GuestSilenceMetric is one instance whose guest has refused an unbroken run of
// liveness probes: how many, for how long, against what bound, and whether the
// fleet has called it dead.
//
// It exists because issue #236's eight production deaths produced no fleet
// artifact at all. Every one of them was visible host-side within seconds — the
// guest agent stopped answering while `tart list` still said `running` — and
// nothing asked, so nothing could say. The set is per-instance and bounded by
// maxOccupancy for the same reason the occupancy set is: the fault is one
// instance, and an aggregate averages it away.
type GuestSilenceMetric struct {
	Instance string
	Profile  string
	Repo     string
	CPU      int
	MemoryMB int
	// Refusals is the length of the unbroken run and Silence is how long it has
	// lasted. RequiredRefusals and Window are the bound they are judged against,
	// published beside them because the measurement alone is unreadable.
	Refusals         int
	Silence          time.Duration
	RequiredRefusals int
	Window           time.Duration
	// Unresponsive is the verdict: both halves of the bound are satisfied and the
	// fleet is reclaiming this instance.
	Unresponsive bool
	// RunID and JobID name the job that dies with the guest. They are carried in
	// the status document rather than as metric labels, which are a closed
	// vocabulary by design.
	RunID int64
	JobID int64
}

// SetGuestSilences publishes every guest currently in a run of refusals. It
// replaces the whole set rather than merging: a guest that answered again must
// disappear from the document, and a merged map would keep reporting a silence
// that has ended. An over-long or ungrammatical set is rejected outright rather
// than truncated, so a rejected observation can never masquerade as "every guest
// is answering".
func (h *Health) SetGuestSilences(silences []GuestSilenceMetric) error {
	if len(silences) > maxOccupancy {
		return errInvalidMetric
	}
	recorded := make([]GuestSilenceMetric, 0, len(silences))
	for _, metric := range silences {
		if metric.Refusals < 0 || metric.Silence < 0 || metric.RequiredRefusals < 0 || metric.Window < 0 ||
			metric.CPU < 0 || metric.MemoryMB < 0 || !boundedResourceID.MatchString(metric.Instance) {
			return errInvalidMetric
		}
		if _, ok := h.profiles[metric.Profile]; !ok {
			return errUnknownProfile
		}
		recorded = append(recorded, metric)
	}
	h.mu.Lock()
	h.revision++
	h.guestSilences = recorded
	h.mu.Unlock()
	return nil
}

// GuestLiveness reports every instance the fleet has declared guest-dead. It
// fails only on the verdict, never on a partial run: a guest that has refused
// two of five probes is a guest the fleet is watching, and waking an operator
// for that would make the check unreadable within a week.
//
// Each reason names the instance, the job that died with it, and the probe
// timeline, because those are the three facts that were missing eight times.
func (h *Health) GuestLiveness() HealthResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	reasons := []string{}
	for _, metric := range h.guestSilences {
		if !metric.Unresponsive {
			continue
		}
		reasons = append(reasons, "instance "+metric.Instance+" of profile "+metric.Profile+
			" stopped answering its guest probe "+metric.Silence.Round(time.Second).String()+" ago ("+
			strconv.Itoa(metric.Refusals)+" consecutive refusals), holding "+strconv.Itoa(metric.CPU)+
			" cpu / "+strconv.Itoa(metric.MemoryMB)+" MiB for run "+strconv.FormatInt(metric.RunID, 10)+
			" job "+strconv.FormatInt(metric.JobID, 10))
	}
	return HealthResult{OK: len(reasons) == 0, Reasons: reasons}
}

// Stalled is one durable operation that is still retrying, one instance still
// held in a cleanup state, or both at once.
//
// It is the answer to "nothing named it". On 2026-08-10 `fleet doctor` reported
// the queue symptom and `PASS occupancy`, and the cause — a drain that had
// failed 67 times at the stop step for 82 minutes while holding the whole node —
// could only be read by copying the SQLite file off the host. Every field below
// was already durable; none of it was published.
type Stalled struct {
	// Operation and Kind are empty for an instance held in a cleanup state with no
	// operation still retrying on it, which is when it is most stuck.
	Operation string
	Kind      string
	// Code is the closed lifecycle failure vocabulary: the STEP that keeps
	// failing, which is the single most useful word in the diagnosis.
	Code     string
	Instance string
	Attempts int
	Retrying time.Duration
	// DrainState is the durable cleanup state, and Held how long the instance has
	// been in it.
	DrainState string
	Held       time.Duration
}

// maxStalled bounds the published set for the same reason maxDeadLetters does:
// no node this fleet runs on can hold this many instances at once, so an
// over-long set is a producer fault rather than a busy host.
const maxStalled = 32

// validDrainState is the closed set of durable cleanup states a published row
// may name. It is enforced rather than trusted because the state is rendered as
// a metric LABEL.
var validDrainState = map[string]bool{"": true, "draining": true, "deregistering": true, "stopping": true}

// SetStalled replaces the whole set. It is a replacement rather than a merge
// because an operation that finished must disappear from the document, and a
// merged map would go on reporting a wedge that has cleared. An over-long or
// ungrammatical set is rejected outright rather than truncated, so a rejected
// observation can never masquerade as "everything is progressing".
func (h *Health) SetStalled(stalled []Stalled) error {
	if len(stalled) > maxStalled {
		return errInvalidMetric
	}
	recorded := make([]Stalled, 0, len(stalled))
	for _, row := range stalled {
		if row.Attempts < 0 || row.Retrying < 0 || row.Held < 0 || !boundedResourceID.MatchString(row.Instance) ||
			!validDrainState[row.DrainState] {
			return errInvalidMetric
		}
		if row.Operation != "" && (!boundedResourceID.MatchString(row.Operation) ||
			!boundedFailureToken.MatchString(row.Kind) || !boundedFailureToken.MatchString(row.Code)) {
			return errInvalidMetric
		}
		recorded = append(recorded, row)
	}
	h.mu.Lock()
	h.revision++
	h.stalled = recorded
	h.mu.Unlock()
	return nil
}

// Progress reports the two conditions the 2026-08-10 incident presented and
// nothing published: an operation retrying far past the point where repetition
// could plausibly help, and an instance held in a cleanup state far past the
// point where a drain could plausibly still be working.
//
// Each reason names the instance, the step, the attempt count, and the elapsed
// time, because those four facts together are the diagnosis — and each of them
// had to be read out of a hand-copied database instead.
func (h *Health) Progress() HealthResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	reasons := []string{}
	for _, row := range h.stalled {
		if row.Operation != "" && row.Attempts >= h.stalledAttempts {
			reasons = append(reasons, "operation "+row.Operation+" ("+row.Kind+") has failed "+
				strconv.Itoa(row.Attempts)+" times at "+row.Code+" over "+row.Retrying.Round(time.Second).String()+
				", holding instance "+row.Instance)
		}
		if row.DrainState != "" && row.Held >= h.drainHold {
			reasons = append(reasons, "instance "+row.Instance+" has been held in "+row.DrainState+
				" for "+row.Held.Round(time.Second).String())
		}
	}
	return HealthResult{OK: len(reasons) == 0, Reasons: reasons}
}

// validReservationAxis is the closed vocabulary scheduler.ReservationAxis
// defines. It is enforced here rather than trusted, because the axis is rendered
// as a metric LABEL and an open vocabulary there is unbounded cardinality.
var validReservationAxis = map[string]bool{
	"": true, "vector": true, "repository_cap": true, "both": true, reservationAxisNone: true,
}

// reservationAxisNone is scheduler.ReservationAxisNone as a string: no axis
// refuses this head. It is named here because it is the one value this package
// makes a JUDGEMENT about rather than merely publishing.
const reservationAxisNone = "none"

// SetEnvelope publishes the admission capacity the last tick computed.
//
// A negative component is refused for the same reason SetReservation refuses
// one: a mangled envelope must never masquerade as a real reading, because the
// whole point of the field is that an operator can do arithmetic on it without
// checking it first.
func (h *Health) SetEnvelope(envelope EnvelopeMetric) error {
	if envelope.CPU < 0 || envelope.MemoryMiB < 0 || envelope.Slots < 0 ||
		envelope.AgedCPU < 0 || envelope.AgedMemoryMiB < 0 || envelope.AgedSlots < 0 {
		return errInvalidMetric
	}
	h.mu.Lock()
	h.revision++
	h.envelope = envelope
	h.mu.Unlock()
	return nil
}

// SetReservation publishes the vector the scheduler is holding for its aged
// head, or clears it when no reservation is held. Nil is the "nothing held"
// value and is published as an ABSENCE rather than as a zero row, so a fleet
// holding nothing cannot be read as a fleet holding an unnamed something.
//
// An ungrammatical metric is rejected outright rather than clamped, for the same
// reason SetOccupancy rejects one: a mangled reservation must never masquerade
// as "no vector is standing idle".
func (h *Health) SetReservation(reservation *ReservationMetric) error {
	if reservation != nil {
		if reservation.Held < 0 || reservation.CPU < 0 || reservation.MemoryMiB < 0 || reservation.Slots < 0 {
			return errInvalidMetric
		}
		if !validReservationAxis[reservation.Axis] {
			return errInvalidMetric
		}
		if _, ok := h.profiles[reservation.Profile]; !ok {
			return errUnknownProfile
		}
	}
	h.mu.Lock()
	h.revision++
	h.reservation = cloneReservation(reservation)
	h.mu.Unlock()
	return nil
}

// cloneReservation keeps the published document from aliasing the caller's
// struct, exactly as the occupancy and dead-letter slices are copied.
func cloneReservation(reservation *ReservationMetric) *ReservationMetric {
	if reservation == nil {
		return nil
	}
	copied := *reservation
	return &copied
}

// Reservation reports a reservation held for a head the fleet could have
// started.
//
// It used to report a reservation that did not LEND its vector, and that check
// could not survive its own record. ADR 0017 released the vector on one axis,
// ADR 0038 on the other, and ADR 0045 finished the argument: a reservation
// withholds ORDER and one repository slot, never a vector, so "does not lend"
// stopped being a state the planner can reach. What the check actually fired on
// was the one plan that published no judgement at all — and on the mac studio it
// reported "has withheld 2 cpu / 4096 MiB for 1h5m0s on the unjudged axis" for a
// head whose vector fit the free envelope exactly (issue #235).
//
// The true finding is the `none` axis: no axis refuses this head, so the fleet
// is holding a turn for work it could have admitted. That is issue #125's wedge
// wearing a reservation. A single such tick is ordinary — the tick planned the
// other platform and the next Linux tick admits the head — so the bound is the
// one the fleet already uses to say queued work has waited too long. No new knob
// is introduced to ask a question the queue SLO already answers.
func (h *Health) Reservation() HealthResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	reasons := []string{}
	if reservation := h.reservation; reservation != nil &&
		reservation.Axis == reservationAxisNone && reservation.Held >= h.queueSLO {
		reasons = append(reasons, "reservation for "+reservation.Demand+" of profile "+reservation.Profile+
			" has stood for "+reservation.Held.Round(time.Second).String()+
			" for a head no axis refuses: "+strconv.Itoa(reservation.CPU)+" cpu / "+
			strconv.Itoa(reservation.MemoryMiB)+" MiB the fleet could have started")
	}
	return HealthResult{OK: len(reasons) == 0, Reasons: reasons}
}

func (h *Health) SetOperations(retries, dead int) error {
	if retries < 0 || dead < 0 {
		return errInvalidMetric
	}
	h.mu.Lock()
	h.revision++
	h.operationRetries = retries
	h.deadOperations = dead
	h.mu.Unlock()
	return nil
}

func (h *Health) SetHostPressure(metric HostPressureMetric) error {
	if metric.AvailableMemoryMiB < 0 || metric.FreeDiskGiB < 0 || metric.SwapUsedMiB < 0 || metric.SwapTotalMiB < 0 ||
		metric.SwapOuts < 0 ||
		metric.FreeInodes < 0 || metric.TotalInodes < 0 || metric.FreeInodes > metric.TotalInodes ||
		metric.CPUIdlePercent < 0 || metric.CPUIdlePercent > 100 || metric.LoadAverage < 0 ||
		metric.SwapOutRatePerSecond < 0 || math.IsNaN(metric.SwapOutRatePerSecond) ||
		math.IsInf(metric.SwapOutRatePerSecond, 0) ||
		!(metric.MemoryStallPercent >= 0 && metric.MemoryStallPercent <= 100) ||
		math.IsNaN(metric.CPUIdlePercent) || math.IsInf(metric.CPUIdlePercent, 0) ||
		math.IsNaN(metric.LoadAverage) || math.IsInf(metric.LoadAverage, 0) || !validAdmissionReason(metric.AdmissionReason) {
		return errInvalidMetric
	}
	h.mu.Lock()
	h.revision++
	h.hostPressure = metric
	h.mu.Unlock()
	return nil
}

func validAdmissionReason(reason string) bool {
	switch reason {
	case "capacity available", "disk reserve", "inode reserve", "memory reserve", "swap pressure", "swap reserve",
		"cpu pressure", "stalled assignments":
		return true
	default:
		return false
	}
}

func (h *Health) SetMode(mode Mode) error {
	if mode != ModeIdle && mode != ModeLinux && mode != ModeMacOS && mode != ModeMixed && mode != ModeMaintenance {
		return errInvalidMode
	}
	h.mu.Lock()
	h.revision++
	h.mode = mode
	h.mu.Unlock()
	return nil
}

func (h *Health) Snapshot() Snapshot {
	now := h.clock.Now()
	h.mu.RLock()
	defer h.mu.RUnlock()
	return Snapshot{
		Revision: h.revision, Now: now, LastLoopTick: h.lastLoopTick, LastSuccessfulTick: h.lastSuccessfulTick,
		Mode: h.mode, Queues: cloneMap(h.queues), UndeliveredJobs: h.undeliveredJobFindings(now),
		ScopeQueues:  cloneScopeQueues(h.scopeQueues),
		Instances:    cloneMap(h.instances),
		Observations: cloneMap(h.observations), OperationRetries: h.operationRetries,
		DeadOperations: h.deadOperations, OperationFailures: append([]OperationFailure(nil), h.operationFailures...),
		ComponentFailures:        h.sortedComponentFailures(),
		DeadLetters:              append([]DeadLetter(nil), h.deadLetters...),
		Stalled:                  append([]Stalled(nil), h.stalled...),
		Occupancy:                append([]OccupancyMetric(nil), h.occupancy...),
		GuestSilences:            append([]GuestSilenceMetric(nil), h.guestSilences...),
		RunnerImages:             append([]RunnerImageMetric(nil), h.runnerImages...),
		EmptyExitBackoffs:        append([]EmptyExitBackoffMetric(nil), h.emptyExitBackoffs...),
		ImageSignals:             append([]ImageSignalMetric(nil), h.imageSignals...),
		GuestTraffic:             h.guestTrafficSeries(),
		ImageTools:               append([]ImageToolsMetric(nil), h.imageTools...),
		ImageToolsPublished:      h.imageToolsPublished,
		CacheGate:                h.cacheGate,
		CacheGatePublished:       h.cacheGatePublished,
		GuestConsole:             h.guestConsole,
		Policy:                   h.policy,
		SessionYield:             h.sessionYield,
		Membership:               h.membership,
		UpdateDrain:              h.updateDrain,
		OOMProtection:            h.oomProtection,
		Reservation:              cloneReservation(h.reservation),
		Envelope:                 h.envelope,
		AdmissionFloors:          h.admissionFloors,
		QueueSLO:                 h.queueSLO,
		AuditedScaleSets:         cloneParkedScaleSets(h.auditedScaleSets),
		ParkedScaleSets:          cloneParkedScaleSets(h.parkedScaleSets),
		ParkedScaleSetsAuditedAt: h.parkedAuditedAt,
		StrandedScaleSets:        append([]StrandedScaleSetMetric(nil), h.strandedScaleSets...),
		ScaleSetInstances:        append([]ScaleSetInstanceMetric(nil), h.scaleSetInstances...),
		HostPressure:             h.hostPressure, ObservationTTL: h.criticalObservationTTL,
		SuccessfulTickTTL: h.readyTickTTL,
	}
}

type componentFailureKey struct{ component, reason string }

// RecordComponentFailure counts one loop failure. It admits only components the
// process declared, so a mistyped or upstream-derived name can never open a new
// time series, and it never rate-limits: undercounting is the deficiency this
// exists to repair.
func (h *Health) RecordComponentFailure(component, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.failureComponents[component]; !ok {
		return
	}
	if reason == "" {
		reason = UnclassifiedFailureReason
	}
	h.componentFailures[componentFailureKey{component: component, reason: reason}]++
}

// sortedComponentFailures renders the counters in a deterministic order so
// operators, JSON consumers, and metric diffs never depend on map iteration.
func (h *Health) sortedComponentFailures() []ComponentFailure {
	if len(h.componentFailures) == 0 {
		return nil
	}
	result := make([]ComponentFailure, 0, len(h.componentFailures))
	for key, count := range h.componentFailures {
		result = append(result, ComponentFailure{Component: key.component, Reason: key.reason, Count: count})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Component != result[j].Component {
			return result[i].Component < result[j].Component
		}
		return result[i].Reason < result[j].Reason
	})
	return result
}

func cloneMap[K comparable, V any](source map[K]V) map[K]V {
	result := make(map[K]V, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func (h *Health) Live() HealthResult {
	now := h.clock.Now()
	h.mu.RLock()
	last := h.lastLoopTick
	if last.IsZero() {
		last = h.createdAt
	}
	ttl := h.liveTickTTL
	h.mu.RUnlock()
	if now.Sub(last) > ttl {
		return HealthResult{Reasons: []string{"event_loop_expired"}}
	}
	return HealthResult{OK: true}
}

func (h *Health) Ready() HealthResult { return h.readiness(false) }

// Healthy is the weaker of the two predicates ADR 0052 split readiness into:
// this process is live and ticking, its store is writable, and every critical
// observation is either fresh or stale for one of two reasons that are not a
// fault of this process: the node withdrew the sessions behind it under ADR
// 0047 because it could not admit, or a scope's REST inventory that has
// answered before is now slow, refused or deferred on GitHub's budget (ADR
// 0088).
//
// It exists because a release transaction and the scheduler ask different
// questions of the same daemon. The transaction asks whether the daemon is a
// working thing to swap a generation under; the scheduler asks whether it is
// taking work. A node below its disk reserve answers yes to the first and no to
// the second, and conflating them left the mac studio unable to install any
// release for as long as it stayed withdrawn (issue #320): the one state in
// which nothing is running was the one state the quiescence gate refused.
//
// Store writability is not a separate term. The `operations` observation is the
// durable store's own tick — it is recorded by the pass that reads and writes
// SQLite, and no yield ever excuses it — so a node that cannot write its store
// reports that observation unavailable and is not healthy.
func (h *Health) Healthy() HealthResult { return h.readiness(true) }

// readiness computes both predicates from one body, so ready can never drift
// from healthy. excuseStale is the whole difference between them: a critical
// observation that is stale because this node released the session behind it
// records a decision, and a stale REST inventory records GitHub's answer to a
// working loop; neither is a failed observation of this process.
func (h *Health) readiness(excuseStale bool) HealthResult {
	return readinessResult(h.Snapshot(), excuseStale)
}

// readinessResult is the judgement as a pure function of one snapshot, so the
// status document and the health accessors can never disagree about whether
// this node is working — the property admissionResult already holds.
func readinessResult(snapshot Snapshot, excuseStale bool) HealthResult {
	now := snapshot.Now
	reasons := make(map[string]struct{})
	if snapshot.LastSuccessfulTick.IsZero() {
		reasons["successful_tick_missing"] = struct{}{}
	} else if now.Sub(snapshot.LastSuccessfulTick) > snapshot.SuccessfulTickTTL {
		reasons["successful_tick_expired"] = struct{}{}
	}
	for name := range snapshot.Observations {
		observation := snapshot.Observations[name]
		switch observation.Freshness {
		case ObservationFresh:
			if observation.ObservedAt.IsZero() || now.Sub(observation.ObservedAt) > snapshot.ObservationTTL {
				reasons["critical_observation_expired"] = struct{}{}
			}
		case ObservationStale:
			// A yielded binding and a REST inventory are still written every tick
			// or refresh. The excuse holds only while that keeps being true: a
			// record that has expired is evidence the loop stopped, which is the
			// fault healthiness exists to catch.
			if excuseStale && (observation.Detail == SessionYieldedObservation ||
				strings.HasPrefix(name, RESTInventoryObservationPrefix)) {
				if observation.ObservedAt.IsZero() || now.Sub(observation.ObservedAt) > snapshot.ObservationTTL {
					reasons["critical_observation_expired"] = struct{}{}
				}
				continue
			}
			reasons["critical_observation_stale"] = struct{}{}
		default:
			reasons["critical_observation_unavailable"] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(reasons))
	for reason := range reasons {
		ordered = append(ordered, reason)
	}
	sort.Strings(ordered)
	return HealthResult{OK: len(ordered) == 0, Reasons: ordered}
}

// QueueHealth reports service SLO degradation independently from authority
// readiness. Capacity backlog must page operators, but it must not make a
// healthy authority daemon fail updater verification or restart in a loop.
// Admission reports whether this node is taking work at all, and when it is not,
// says which guardrail refused it and by how much.
//
// It exists because on 2026-08-25 the mac studio starved the whole fleet for
// about two and a half hours with `admissionAllowed: false` and
// `admissionReason: "disk reserve"` sitting in `fleet status`, while
// `fleet doctor` reported 10 of 11 checks OK and named only the downstream
// symptom — a breached queue SLO (issue #286). The operator learned that jobs
// were slow. What was true is that the node was refusing every job, and why.
//
// A refusal is a FINDING, not a status field. The distinction matters because a
// queue SLO breach has a dozen causes and this has exactly one, so reporting the
// symptom sends an operator to the scheduler for a host-pressure condition.
//
// The check also names the measurement against its floor when it passes. The
// studio's free disk slid 72 -> 54 GiB over about six hours, which was obvious
// in hindsight and invisible at the time; a margin an operator reads on every
// doctor run is the cheapest form of the warning this issue asked for, and it
// costs no threshold nobody would agree on.
func (h *Health) Admission() HealthResult { return admissionResult(h.Snapshot()) }

// admissionResult is the check as a pure function of one snapshot, so the status
// document and the health accessor can never disagree about whether this node is
// taking work.
func admissionResult(snapshot Snapshot) HealthResult {
	pressure, floors := snapshot.HostPressure, snapshot.AdmissionFloors
	// A pressure reading always carries a reason -- SetHostPressure refuses one
	// that does not -- so an empty reason is the zero value: the host has not
	// been observed yet. That is not a refusal. A fresh observe-mode daemon sits
	// in exactly this state, and reading it as "admitting no work" failed the
	// observe smoke on every run of the gate before this branch was told apart
	// from a real refusal. Silence is not a fault; it is reported as silence.
	if pressure.AdmissionReason == "" {
		return HealthResult{OK: true, Reasons: []string{"host pressure not yet observed"}}
	}
	margin := admissionMargin(pressure, floors)
	if pressure.AdmissionAllowed {
		if margin == "" {
			return HealthResult{OK: true}
		}
		return HealthResult{OK: true, Reasons: []string{margin}}
	}
	reason := pressure.AdmissionReason
	if !validAdmissionReason(reason) || reason == "" {
		reason = "admission refused"
	}
	if margin == "" {
		return HealthResult{Reasons: []string{"node is admitting no work: " + reason}}
	}
	return HealthResult{Reasons: []string{"node is admitting no work: " + reason + " (" + margin + ")"}}
}

// admissionMargin renders the guardrail nearest to refusing this node, measured
// against its configured floor.
//
// A blocked node reports the guard its own reason names, because that is the one
// that refused it. An admitting node reports whichever guard has the least
// headroom, so the slide toward a floor is visible before it arrives. A floor the
// operator never configured is not rendered at all: a node with no disk floor is
// not zero GiB away from one.
func admissionMargin(pressure HostPressureMetric, floors AdmissionFloors) string {
	type guard struct {
		reason  string
		text    string
		nearest float64
	}
	// Headroom is always a FRACTION OF THE LIMIT, never a raw distance, so guards
	// measured in gibibytes, mebibytes and load average are comparable at all. A
	// first draft mixed `measured/floor` for minimums with
	// `(ceiling-measured)/ceiling` for maximums and reported a load average of 4
	// against a ceiling of 24 as tighter than 72 GiB of disk against a floor of
	// 60, which is the opposite of true.
	var guards []guard
	if floors.MinFreeDiskGiB > 0 {
		guards = append(guards, guard{"disk reserve",
			fmt.Sprintf("disk %d GiB free%s, floor %d", pressure.FreeDiskGiB, onMount(pressure.DiskMount), floors.MinFreeDiskGiB),
			float64(pressure.FreeDiskGiB-int64(floors.MinFreeDiskGiB)) / float64(floors.MinFreeDiskGiB)})
	}
	// A filesystem with no fixed inode limit has no inode floor to be near.
	if floors.MinFreeInodePercent > 0 && pressure.TotalInodes > 0 {
		freePercent := float64(pressure.FreeInodes) * 100 / float64(pressure.TotalInodes)
		guards = append(guards, guard{"inode reserve",
			fmt.Sprintf("inodes %d free of %d (%.1f%%)%s, floor %s%%", pressure.FreeInodes, pressure.TotalInodes,
				freePercent, onMount(pressure.InodeMount), strconv.FormatFloat(floors.MinFreeInodePercent, 'f', -1, 64)),
			(freePercent - floors.MinFreeInodePercent) / floors.MinFreeInodePercent})
	}
	if floors.MinAvailableMemoryMiB > 0 {
		guards = append(guards, guard{"memory reserve",
			fmt.Sprintf("memory %d MiB available, floor %d", pressure.AvailableMemoryMiB, floors.MinAvailableMemoryMiB),
			float64(pressure.AvailableMemoryMiB-int64(floors.MinAvailableMemoryMiB)) / float64(floors.MinAvailableMemoryMiB)})
	}
	if floors.MaxSwapUsedMiB > 0 {
		guards = append(guards, guard{"swap pressure",
			fmt.Sprintf("swap %d MiB used, ceiling %d", pressure.SwapUsedMiB, floors.MaxSwapUsedMiB),
			float64(int64(floors.MaxSwapUsedMiB)-pressure.SwapUsedMiB) / float64(floors.MaxSwapUsedMiB)})
	}
	// A host with no fixed swap total, or less swap than the floor, has no
	// reserve to be near (ADR 0103).
	if floors.MinFreeSwapMiB > 0 && pressure.SwapTotalMiB >= int64(floors.MinFreeSwapMiB) {
		free := pressure.SwapTotalMiB - pressure.SwapUsedMiB
		guards = append(guards, guard{"swap reserve",
			fmt.Sprintf("swap %d MiB free, floor %d", free, floors.MinFreeSwapMiB),
			float64(free-int64(floors.MinFreeSwapMiB)) / float64(floors.MinFreeSwapMiB)})
	}
	if floors.MaxLoadAverage > 0 {
		guards = append(guards, guard{"cpu pressure",
			fmt.Sprintf("load %.2f, ceiling %.2f", pressure.LoadAverage, floors.MaxLoadAverage),
			(floors.MaxLoadAverage - pressure.LoadAverage) / floors.MaxLoadAverage})
	}
	if len(guards) == 0 {
		return ""
	}
	if !pressure.AdmissionAllowed {
		for _, candidate := range guards {
			if candidate.reason == pressure.AdmissionReason {
				return candidate.text
			}
		}
	}
	nearest := guards[0]
	for _, candidate := range guards[1:] {
		if candidate.nearest < nearest.nearest {
			nearest = candidate
		}
	}
	return "nearest floor: " + nearest.text
}

func onMount(mount string) string {
	if mount == "" {
		return ""
	}
	return " on " + mount
}

// Ingest reports a scale set GitHub has queued work for that this node's own
// broker session has not delivered.
//
// It is issue #292's first ask, and it exists because every other signal reads
// healthy from the node's own chair. On 2026-08-26 `trf-fleet-small` received no
// job for four hours while a matching job sat `queued` on GitHub the whole time:
// the session's observations were `fresh` (it polled fine, it simply got
// nothing), the node's queue for the profile was `0` so the queue SLO had
// nothing to breach, and `fleet doctor` returned PASS. The only observer who
// could notice was on GitHub's side -- a human, hours later.
//
// The fleet already knew. `QueueSummary` takes the LARGER of what the session
// delivered and what REST observed, which is the right number to schedule
// against and is exactly what hides this: the divergence is absorbed into a
// correct-looking count. Both terms are now carried, and this reports the
// difference.
//
// Two things keep it honest.
//
// A set whose labels are SHARED with a sibling node is named as such rather than
// blamed. Under ADR 0034 GitHub may bind a job matching these labels to either
// node, so undelivered work here is not evidence of a fault here -- but work no
// node has taken for longer than the queue SLO is still a fleet-level fact worth
// a line, which is why it is reported rather than suppressed.
//
// It waits for the queue SLO before saying anything. A set that is mid-delivery
// diverges for seconds on every ordinary tick, and a check that fired on that
// would be noise in the artifact this issue exists to make readable.
func (h *Health) Ingest() HealthResult { return ingestResult(h.Snapshot()) }

// ingestResult is the check as a pure function of one snapshot, so the status
// document and the health accessor can never disagree.
func ingestResult(snapshot Snapshot) HealthResult {
	var reasons []string
	// A set this node binds that GitHub has stopped delivering for is the same
	// fault as an undelivered queue and is reported on the same row, even when
	// the queue SLO is disabled: the node's own queue for such a set is EMPTY --
	// that is the shape of issue #336 -- so no queue-derived rule could see it.
	for _, row := range snapshot.StrandedScaleSets {
		reasons = append(reasons, row.Reason)
	}
	if snapshot.QueueSLO <= 0 {
		return ingestCandidateVerdict(reasons, snapshot.UndeliveredJobs)
	}
	for _, row := range snapshot.ScopeQueues {
		undelivered := row.Observed - row.Delivered
		if undelivered <= 0 || row.OldestEnqueuedAt.IsZero() {
			continue
		}
		waited := snapshot.Now.Sub(row.OldestEnqueuedAt)
		if waited < snapshot.QueueSLO {
			continue
		}
		reason := fmt.Sprintf("%s %s: GitHub has %d queued for %s that this node's session has not delivered (delivered %d of %d)",
			row.Scope, row.Profile, undelivered, waited.Round(time.Second), row.Delivered, row.Observed)
		if row.SharedLabels {
			reason += "; labels are shared with another node, which may be serving them"
		}
		reasons = append(reasons, reason)
	}
	return ingestCandidateVerdict(reasons, snapshot.UndeliveredJobs)
}

func ingestCandidateVerdict(reasons, candidates []string) HealthResult {
	result := ingestVerdict(reasons)
	result.Reasons = append(result.Reasons, candidates...)
	sort.Strings(result.Reasons)
	return result
}

func ingestVerdict(reasons []string) HealthResult {
	if len(reasons) == 0 {
		return HealthResult{OK: true}
	}
	sort.Strings(reasons)
	return HealthResult{Reasons: reasons}
}

// parkedScaleSetResult reports a scale set GitHub is holding work for that this
// node does not serve.
//
// It is issue #164. On 2026-08-04 `trf-sudoku-builder-studio` (id 7) held two
// assigned jobs and two busy runners for 4.5 hours while no daemon polled it;
// the identically-labelled set on the other node sat idle, because GitHub had
// already routed the work and offers an assigned job to nobody else. `fleet
// queues` read 0, `fleet doctor` read PASS, and every observation read fresh.
//
// The wording is exact about what this node can know, and since the 2026-09-21
// amendment to ADR 0054 the check NEVER fails. Shared-label federation is the
// ordinary case (ADR 0034), so a set parked HERE may well be bound on a sibling;
// the audit cannot read a sibling's configuration, a sibling's queue, or the
// freshness of GitHub's per-set counters. On 2026-09-21 three sets bound on the
// mac mini read `assigned>0 busy>0 registered=0` from the Linux node while their
// jobs were merely queued behind the mini's capacity, and node-b's own bound set
// 16 read `assigned=4 busy=4 registered=0` with an empty local queue. A genuine
// stranding and that backlog are the same reading from one chair.
//
// So a parked set holding work with no registered runner is published as
// EVIDENCE: the check stays OK and carries the reading in its reasons, and the
// verdict belongs to a fleet-wide view (the hub, issues #175/#218).
func parkedScaleSetResult(snapshot Snapshot) HealthResult {
	// Never audited is not a pass and not a failure: it is the absence of a
	// reading. An observe-mode daemon has no authority to audit and always reads
	// this way, which the surfaces render as "not audited".
	if snapshot.ParkedScaleSetsAuditedAt.IsZero() {
		return HealthResult{OK: true}
	}
	var reasons []string
	for _, row := range snapshot.ParkedScaleSets {
		if (row.Assigned <= 0 && row.Busy <= 0) || row.Registered > 0 {
			continue
		}
		reasons = append(reasons, fmt.Sprintf(
			"%s scale set %d (%s) is parked here and holds %d assigned job(s) and %d busy runner(s) "+
				"with no runner registered: it may be stranded, or a sibling may be serving it; "+
				"audit every node before cancelling a run or binding the set",
			row.Scope, row.ScaleSetID, row.Name, row.Assigned, row.Busy))
	}
	sort.Strings(reasons)
	return HealthResult{OK: true, Reasons: reasons}
}

func (h *Health) QueueHealth() HealthResult {
	now := h.clock.Now()
	h.mu.RLock()
	defer h.mu.RUnlock()
	reasons := make(map[string]struct{})
	for _, queue := range h.queues {
		if queue.Count <= 0 || queue.OldestEnqueuedAt.IsZero() {
			continue
		}
		age := now.Sub(queue.OldestEnqueuedAt)
		if age > h.queueSLO {
			reasons["queue_slo_breached"] = struct{}{}
		}
		if age > h.queueIncidentSLO {
			reasons["queue_incident"] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(reasons))
	for reason := range reasons {
		ordered = append(ordered, reason)
	}
	sort.Strings(ordered)
	return HealthResult{OK: len(ordered) == 0, Reasons: ordered}
}
