// Package scheduler implements the deterministic, side-effect-free fleet
// planner. Adapters provide immutable observations and execute its operations.
package scheduler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

type Config struct {
	LinuxCapacity         domain.Resources
	FairnessAge           time.Duration
	AssignedTimeout       time.Duration
	RepoCaps              map[string]int
	RepoSchedulingClasses map[string]domain.SchedulingClass
	Profiles              map[domain.ProfileID]domain.Profile
	MacOSExclusive        bool
	// MixedPlatformAdmission relaxes the per-tick platform-exclusive choice so
	// Linux runners fill the residual host envelope beside a live macOS cohort
	// (and a compatible macOS profile fills it beside live Linux), within the
	// same capacity, MaxActive, single-cohort, and drain-safety invariants.
	// Default false preserves the platform-exclusive behavior byte-for-byte.
	MixedPlatformAdmission bool
	// MixedProfileCohorts lets two macOS profiles run side by side when their
	// exact vectors fit, under the same law as everything else: the physical
	// bound, profile MaxActive, repository caps, and drain safety. It completes
	// what ADR 0012 did for platforms -- profile identity, like platform
	// identity, is not itself a resource. Default false preserves the
	// single-cohort behavior byte-for-byte: one macOS profile at a time, with
	// drain-and-switch between them.
	MixedProfileCohorts bool
	// ElasticHostEnvelope makes the fleet a second pilot on its own host: the
	// fleet-wide bound becomes the observed physical host (Host.Capacity minus
	// live instances, clamped by the measured Host.Available residual) instead of
	// a static configured constant, and LinuxCapacity reverts to what its name
	// says -- a Linux-only cap that only Linux instances consume.
	//
	// This lets the fleet expand into an idle host and yield as the host's own
	// tenant gets busy, which a static envelope cannot do in either direction.
	// Default false keeps LinuxCapacity as the shared cross-platform envelope
	// and preserves ADR 0012 behavior byte-for-byte.
	ElasticHostEnvelope bool
	// HostBudget is an explicit operator ceiling on the TOTAL admission envelope
	// of this node, every platform charged against it together. It exists for a
	// machine the fleet shares with work it does not own and cannot measure: the
	// pressure guardrails narrow admission as a co-tenant gets busy, but nothing
	// stops the fleet taking the whole machine while the co-tenant is quiet, and
	// a co-tenant that is quiet now is not a co-tenant that has gone away.
	//
	// It composes with every other bound by minimum and can only ever narrow one.
	// The zero vector is unset and imposes no bound, so an omitted setting is
	// today's behavior byte-for-byte.
	HostBudget domain.Resources
	// PriorityEscalation is how long a demand waits before it climbs one
	// priority tier (issue #224). It is the mandatory other half of tiers: a
	// declared tier is a way for one class of work to overtake another, and
	// without escalation a stream of high-tier arrivals would starve the default
	// tier forever. With it, a waiting demand outranks anything of tier rank N
	// once it is N*PriorityEscalation older, so the extra wait a tier can impose
	// is bounded by configuration rather than by luck.
	//
	// Zero disables escalation, which is only ever correct when no tier is
	// declared -- every demand is then rank zero and the order is aged FIFO.
	// `fleet config validate` refuses tiers without a threshold.
	PriorityEscalation time.Duration
	// GuestLiveness is how much consecutive, hard probe refusal — over how long —
	// the fleet requires before it will call a running guest dead and reclaim its
	// vector (ADR 0040). The zero value is disabled, and a disabled policy can
	// never declare anything dead, so an omitted setting is today's behaviour
	// byte-for-byte.
	GuestLiveness domain.GuestLivenessPolicy
}

type State struct {
	// Reservation is deliberately singular: aged global FIFO permits only its
	// head to reserve a vector. Backfill may use only the vector remainder.
	Reservation  *domain.Reservation
	DRRCursor    string
	MacHandoff   *MacHandoff
	LinuxHandoff *LinuxHandoff
}

// MacHandoff durably bounds residual-capacity admission while Linux prevents
// a selected macOS demand from starting. BackfillAdmitted is monotonic for one
// selected demand: the Linux backfill is one-shot, so newly arriving Linux work
// cannot form an unbounded stream ahead of macOS. macOS backfill waves never
// overlap: the next starts only once no other-profile macOS instance is live
// (ADR 0100, #529).
type MacHandoff struct {
	Demand           domain.DemandKey
	Profile          domain.ProfileID
	Since            time.Time
	BackfillAdmitted bool
}

// LinuxHandoff durably bounds work-conserving admission while a busy macOS
// instance prevents an older selected Linux demand from starting. Exactly one
// compatible same-profile macOS backfill wave may use otherwise stranded host
// capacity; subsequent ticks preserve the Linux handoff instead of admitting
// an unbounded stream.
type LinuxHandoff struct {
	Demand           domain.DemandKey
	Since            time.Time
	BackfillAdmitted bool
}

type Input struct {
	Now       time.Time
	Config    Config
	Demands   domain.Observation[[]domain.Demand]
	Instances domain.Observation[[]domain.Instance]
	Host      domain.Observation[domain.Host]
	Prior     State
}

type OperationKind string

const (
	OperationSpawn OperationKind = "spawn"
	OperationDrain OperationKind = "drain"
)

type Operation struct {
	ID                string
	Kind              OperationKind
	Demand            domain.DemandKey
	Instance          string
	Profile           domain.ProfileID
	Route             domain.Route
	DependsOn         []string
	Recovery          bool `json:"recovery,omitempty"`
	ConfirmedInactive bool `json:"confirmedInactive,omitempty"`
	StalledAssignment bool `json:"stalledAssignment,omitempty"`
	LingeringRunner   bool `json:"lingeringRunner,omitempty"`
	// OccupancyExceeded marks the one reclaim whose premise is not that the
	// runner is idle but that it has held its profile's vector too long. It is
	// part of the content address like every other cause, so a budget reap and a
	// lingering-runner reap of one instance are distinct attempts (ADR 0028).
	OccupancyExceeded bool `json:"occupancyExceeded,omitempty"`
	// GuestUnresponsive marks the reclaim whose premise is that the guest itself
	// is gone: a VM the backend still enumerates as running whose kernel has
	// stopped executing userspace, so no runner agent, workflow step, or GitHub
	// signal will ever end the job it holds (ADR 0040). Like every other cause it
	// is part of the content address, so a guest-death reclaim and a budget reap
	// of one instance are distinct attempts (ADR 0028).
	GuestUnresponsive bool `json:"guestUnresponsive,omitempty"`
	// ProvisionStalled marks the reclaim of an instance whose provisioning has
	// failed to get past one step for longer than the provisioning deadline: a
	// VM that exists but never became a runner, so no job, completion event, or
	// other recovery will ever release it (ADR 0067).
	ProvisionStalled bool `json:"provisionStalled,omitempty"`
	// HelpsSet and OwnSet mark the spawn of a guest for another node's job (ADR
	// 0115). They are part of the content address, so neither two nodes nor two
	// sets that hold one job derive the same guest name.
	HelpsSet int64 `json:"helpsSet,omitempty"`
	OwnSet   int64 `json:"ownSet,omitempty"`
}

type PlanStatus string

const (
	PlanReady              PlanStatus = "ready"
	PlanBlockedObservation PlanStatus = "blocked_observation"
	PlanInvalidObservation PlanStatus = "invalid_observation"
)

type Plan struct {
	ID         string
	Status     PlanStatus
	Operations []Operation
	Next       State
	// Reason carries a bounded, credential-free diagnostic for non-ready plans.
	// It is composed only from observation reasons (adapter-authored safe
	// strings) and static scheduler error text, never from wrapped errors.
	Reason string
	// ReservationAxis names WHY this plan is holding Next.Reservation, at the
	// moment and in the envelope the decision was made. It is empty when the plan
	// holds no reservation, and empty when a reservation is merely carried
	// through a plan that decided nothing (a blocked observation, for instance):
	// a plan that did not judge the head must not publish a judgement.
	//
	// This exists because issue #226 was invisible on a live fleet. Nothing
	// published named the held reservation, its repository, or which of the two
	// axes was holding it, so a defect that strands a vector for the whole
	// runtime of a blocking job left no artifact at all and only a simulator
	// found it. The axis is the diagnostic: a `vector` hold is waiting on live
	// instances to release, and a `repository_cap` hold is waiting on one of its
	// own repository's instances to exit, which no amount of freed CPU can
	// shorten.
	ReservationAxis ReservationAxis
	// Envelope is the admission capacity this tick actually computed. It is
	// diagnostic only: nothing reads it back, and it is excluded from the plan
	// identity `finish` derives, so publishing it moves no digest.
	//
	// It exists because "why did nothing fit" was six config knobs of archaeology
	// over SSH. On 2026-08-23 the mac studio held a reservation on the `vector`
	// axis for 75 minutes while, by arithmetic on every published field, the
	// head's 2 CPU / 4096 MiB fitted the free envelope exactly. Reconstructing
	// the real envelope needed hostBudget, maxLinuxWhenMacosIdle, the static vs
	// elastic model, the guard clamps and the live cohort — and the answer, when
	// it finally came, was that the tick had never been asked the question,
	// because a setting the node lacked sent it down another lane entirely
	// (issue #263). The axis says why the head was refused; this says what it was
	// refused against.
	Envelope Envelope
}

// Envelope is what one tick judged admission against, on both of the envelopes
// this scheduler distinguishes.
//
// The two differ in exactly one term and it is the term that confuses operators:
// aged work escapes the advisory CPU-idle clamp (`linuxFreeAged`), so a head
// past the fairness age is judged against capacity that young work is not
// offered. Publishing only one of them would answer the question wrongly half
// the time.
type Envelope struct {
	// Free is the young-admission envelope: `linuxFree`, every clamp applied.
	Free domain.Resources
	// AgedFree is what a demand past the fairness age is judged against:
	// `linuxFreeAged`, the advisory CPU-idle clamp lifted. It is the envelope a
	// reservation's axis is decided in, so it is the one that explains a
	// `vector` hold.
	AgedFree domain.Resources
}

// ReservationAxis is the closed vocabulary of reasons a reserved head is not
// admitted. It is closed deliberately: it is published as a metric label, and an
// open vocabulary there is unbounded cardinality.
type ReservationAxis string

const (
	// ReservationAxisVector is ADR 0017's axis: the head's vector does not fit
	// the starvation envelope, so it is waiting on live instances to release.
	ReservationAxisVector ReservationAxis = "vector"
	// ReservationAxisRepositoryCap is ADR 0038's axis: the vector fits and the
	// head's own repository is at its cap, so it is waiting on one of that
	// repository's instances to exit and nothing else.
	ReservationAxisRepositoryCap ReservationAxis = "repository_cap"
	// ReservationAxisBoth is both at once.
	ReservationAxisBoth ReservationAxis = "both"
	// ReservationAxisNone is the admissible answer: no axis refuses this head.
	//
	// `planLinux` never MINTS a reservation on it — it admits such a head — but a
	// tick that plans another platform carries the reservation it inherited, and
	// this is what that reservation is worth once judged. It is issue #235's own
	// value, and issue #125's wedge wearing a reservation: a fleet holding a
	// vector for work it could have started.
	ReservationAxisNone ReservationAxis = "none"
)

// PlanTick computes a complete plan without performing side effects.
//
// The envelope is attached here rather than inside `planTick` so that every
// return path carries it by construction — there are eleven, and a diagnostic
// that is present on ten of them is worse than none, because the tick an
// operator wants is always the unusual one.
func PlanTick(in Input) Plan {
	plan := planTick(in)
	if in.Demands.Usable() && in.Instances.Usable() && in.Host.Usable() {
		plan.Envelope = Envelope{Free: linuxFree(in), AgedFree: linuxFreeAged(in)}
	}
	return plan
}

func planTick(in Input) Plan {
	if !in.Demands.Usable() || !in.Instances.Usable() || !in.Host.Usable() {
		return finish(Plan{Status: PlanBlockedObservation, Next: in.Prior, Reason: blockedReason(in)})
	}
	mode, err := domain.DeriveHostMode(in.Instances.Value)
	if err != nil {
		return finish(Plan{Status: PlanInvalidObservation, Next: in.Prior, Reason: err.Error()})
	}

	demands := normalizedDemands(in)
	plan := Plan{Status: PlanReady, Next: in.Prior}
	if recoveries := assignmentRecoveries(in.Now, in.Config, in.Instances.Value); len(recoveries) > 0 {
		plan.Operations = recoveries
		return finish(judgeCarriedReservation(in, plan))
	}
	if len(demands) == 0 {
		plan.Next.Reservation = nil
		plan.Next.MacHandoff = nil
		plan.Next.LinuxHandoff = nil
		return finish(plan)
	}

	ordered := priorityOrder(in, demands)
	linux, macos := partition(ordered)
	if in.Config.MacOSExclusive {
		return finish(judgeCarriedReservation(in, planExclusiveAdmission(in, plan, linux, macos)))
	}
	switch ordered[0].Platform {
	case domain.PlatformMacOS:
		plan.Next.LinuxHandoff = nil
		if mode == domain.HostLinux || mode == domain.HostMixed {
			plan = planMacWithCoexistence(in, plan, linux, macos)
			plan = fillLinuxRemainder(in, plan, linux, macos)
		} else {
			plan.Next.MacHandoff = nil
			attempted := planMacOS(in, plan, macos)
			switch {
			case containsSpawn(attempted.Operations):
				plan = fillLinuxRemainder(in, attempted, linux, macos)
			case mode == domain.HostIdle, len(linux) == 0, in.Config.MixedPlatformAdmission:
				// One rule, three ways of arriving at it: the macOS head will not
				// spawn and there is no Linux work this tick that draining could hand
				// the host to. So the head is not waiting on drainable work, and the
				// bounded one-shot handoff latch is wrong — it drains the queue by a
				// single job and re-wedges. Admit feasible work behind the head in the
				// residual envelope, every tick, without latching or draining.
				//
				//   - HostIdle: nothing is live to drain at all.
				//   - len(linux) == 0: nothing Linux is QUEUED, so there is no handoff
				//     to perform. This arm used to return the attempted plan unchanged,
				//     which admitted nothing. It was unreachable in practice while every
				//     node carried Linux profiles; ADR 0055 retires them from the Macs
				//     and makes it a macOS-only node's steady state, wedging exactly the
				//     builder-beside-maestro arrangement ADR 0055 exists to enable.
				//   - MixedPlatformAdmission: a live macOS cohort blocks the head and
				//     nothing Linux is live to drain; the head simply does not fit
				//     beside the cohort.
				//
				// The remainder planner admits feasible Linux, and a feasible macOS
				// profile behind the head when no Linux fits, under the same envelope,
				// MaxActive, repository-cap, and cohort rules as everything else.
				plan = planBehindInfeasibleMacHead(in, plan, linux, macos)
			default:
				// A busy macOS instance (a live foreign cohort) blocks the head while
				// Linux waits. Bounded-drain one aged Linux job so the drain is not
				// starved by an unbounded backfill stream.
				plan = planMacHandoff(in, plan, linux, macos)
			}
		}
	case domain.PlatformLinux:
		plan.Next.MacHandoff = retainedMacHandoff(in.Prior.MacHandoff, macos)
		if mode == domain.HostMacOS || mode == domain.HostMixed {
			plan = planLinuxWithCoexistence(in, plan, linux, macos)
		} else {
			plan.Next.LinuxHandoff = nil
			plan = planLinux(in, plan, linux)
		}
		plan = fillMacRemainder(in, plan, macos, linux)
	}
	return finish(judgeCarriedReservation(in, plan))
}

// judgeCarriedReservation names the axis for a reservation this plan CARRIED
// without judging, which is the whole of issue #235.
//
// A reservation is Linux-authored, and only `planLinux` judges one. Every other
// exit of a usable tick — the macOS lane with an older macOS head, a
// recovery-only tick, exclusive admission — carried `in.Prior` verbatim and
// published an EMPTY axis, which `fleet doctor` rendered as "unjudged". On the
// mac studio that silence was read as a withheld vector and reported as
// "has withheld 2 cpu / 4096 MiB for 1h5m0s on the unjudged axis", for a head
// whose vector fit the free envelope exactly and whose repository was one
// instance into a cap of four — a head any tick that judged it would have
// admitted.
//
// The judgement uses the same envelope and the same occupancy `planLinux` uses,
// through the same predicate, so a carried reservation and a minted one cannot
// be described differently. It stays a diagnostic and never a decision: nothing
// in the planner reads the axis, so a wrong answer here can misinform an
// operator but can never misplan a tick.
//
// "Unjudged" survives, and now means exactly one thing: the observation was not
// usable, so the tick could not judge anything at all. That state has its own
// checks and does not need this one to speak for it.
func judgeCarriedReservation(in Input, plan Plan) Plan {
	reservation := plan.Next.Reservation
	if reservation == nil || plan.ReservationAxis != "" {
		return plan
	}
	plan.ReservationAxis = admissionAxis(in.Config.Profiles[reservation.Profile].Resources,
		linuxFreeAged(in), reservation.Demand.Repo, activeRepoCounts(in.Instances.Value),
		spawnedDemands(plan.Operations), in.Config.RepoCaps)
	return plan
}

// blockedReason names which observations are unusable and their adapter
// authored reasons. Every input is a closed safe-vocabulary string: the
// observation name is static, the state is an enum, and the reason is written
// by adapters from a credential-free set. No wrapped error text can enter here.
func blockedReason(in Input) string {
	parts := make([]string, 0, 3)
	for _, observation := range []struct {
		name   string
		state  domain.ObservationState
		reason string
	}{
		{"demands", in.Demands.State, in.Demands.Reason},
		{"instances", in.Instances.State, in.Instances.Reason},
		{"host", in.Host.State, in.Host.Reason},
	} {
		if observation.state == domain.ObservationFresh {
			continue
		}
		part := observation.name + " " + string(observation.state)
		if observation.reason != "" {
			part += ": " + observation.reason
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func planExclusiveAdmission(in Input, plan Plan, linuxDemands, macDemands []domain.Demand) Plan {
	activeProfile, activeProfileOK := activeMacProfile(in.Instances.Value)
	hasActiveMac := hasConsumingPlatform(in.Instances.Value, domain.PlatformMacOS)
	if hasActiveMac && !activeProfileOK {
		// Multiple live macOS profiles violate the single-cohort invariant. Do
		// not guess which profile to drain or admit; observation must converge.
		return plan
	}
	if len(macDemands) > 0 {
		plan.Next.LinuxHandoff = nil
		target := chosenMacProfile(in, macDemands)
		if hasActiveMac && len(demandsForProfile(macDemands, activeProfile)) > 0 {
			target = activeProfile
		}
		macDemands = macProfileFirst(in, macDemands, target)
		return planExclusiveMacHandoff(in, plan, macDemands)
	}
	plan.Next.MacHandoff = nil
	if hasActiveMac {
		return planLinuxHandoff(in, plan, linuxDemands, nil)
	}
	plan.Next.LinuxHandoff = nil
	return planLinux(in, plan, linuxDemands)
}

func planExclusiveMacHandoff(in Input, plan Plan, macDemands []domain.Demand) Plan {
	target := macDemands[0].Profile
	if in.Prior.MacHandoff != nil && in.Prior.MacHandoff.Profile == target {
		macDemands = stableMacHandoffOrder(in.Prior.MacHandoff, macDemands)
	}
	handoff := macHandoffFor(in.Prior.MacHandoff, macDemands[0], in.Now)
	var drains []Operation
	allForeignIdle := true
	filtered := append([]domain.Instance(nil), in.Instances.Value...)
	for _, instance := range sortedInstances(in.Instances.Value) {
		if !instance.ConsumesHostResources() || (instance.Platform == domain.PlatformMacOS && instance.Profile == target) {
			continue
		}
		if instance.State != domain.InstanceOnlineIdle {
			allForeignIdle = false
			continue
		}
		drains = append(drains, drainOperation(instance))
		filtered = removeInstance(filtered, instance.ID)
	}
	plan.Operations = append(plan.Operations, drains...)
	if !allForeignIdle {
		plan.Next.MacHandoff = &handoff
		return plan
	}
	plan.Next.MacHandoff = nil
	nextInput := in
	nextInput.Instances = domain.Fresh(filtered, in.Instances.ObservedAt)
	return appendMacSpawns(nextInput, plan, demandsForProfile(macDemands, target), operationIDs(drains))
}

func macProfileFirst(in Input, demands []domain.Demand, profile domain.ProfileID) []domain.Demand {
	selected := priorityOrder(in, demandsForProfile(demands, profile))
	for _, demand := range priorityOrder(in, demands) {
		if demand.Profile != profile {
			selected = append(selected, demand)
		}
	}
	return selected
}

func hasConsumingPlatform(instances []domain.Instance, platform domain.Platform) bool {
	for _, instance := range instances {
		if instance.Platform == platform && instance.ConsumesHostResources() {
			return true
		}
	}
	return false
}

// hasConsumingForeignMacProfile reports live macOS work of a profile other than
// the given one: what a spent ADR 0100 latch waits on.
func hasConsumingForeignMacProfile(instances []domain.Instance, profile domain.ProfileID) bool {
	for _, instance := range instances {
		if instance.Platform == domain.PlatformMacOS && instance.Profile != profile && instance.ConsumesHostResources() {
			return true
		}
	}
	return false
}

func assignmentRecoveries(now time.Time, config Config, instances []domain.Instance) []Operation {
	var recoveries []Operation
	for _, instance := range sortedInstances(instances) {
		if provisionStalled(now, config.AssignedTimeout, instance) {
			// It never became a runner, so it holds no job and has nothing the
			// other causes could judge; it is its own cause and the only one.
			operation := Operation{Kind: OperationDrain, Instance: instance.ID, Profile: instance.Profile, Route: instance.Route,
				Demand: instance.Demand, Recovery: true, ProvisionStalled: true}
			operation.ID = stableID("op", operation)
			recoveries = append(recoveries, operation)
			continue
		}
		if instance.State != domain.InstanceAssigned && instance.State != domain.InstanceRunning {
			continue
		}
		confirmedInactive := instance.Power == domain.InstancePowerRunning && instance.RecoveryReady
		stalled := stalledAssignment(now, config.AssignedTimeout, instance)
		lingering := lingeringRunner(now, config.AssignedTimeout, instance)
		overBudget := occupancyExceeded(now, config.Profiles, instance)
		guestDead := guestUnresponsive(now, config.GuestLiveness, instance)
		// The stopped gate is an exact power comparison, not domain.ProvenIdle: an
		// owned VM merely missing from a Tart enumeration must never plan a kill.
		// Absence cannot even reach here for an assigned or running instance — that
		// observation is still host-wide unavailable (internal/app/inventory.go) — and
		// if it ever could, no destructive operation may be derived from it.
		//
		// The reading it compares is already corroborated: internal/app/inventory.go
		// reports an uncorroborated `stopped` as Unknown, so one glitched enumeration
		// cannot reach any consumer of power at all — not this gate, and not
		// ConsumesHostResources (issue #246, domain/corroboration.go).
		stopped := instance.Power == domain.InstancePowerStopped
		if !stopped && !confirmedInactive && !stalled && !lingering &&
			!overBudget && !guestDead {
			continue
		}
		// The causes are mutually exclusive in the durable phase they select, and
		// the two that a busy runner does not disprove come last: every other cause
		// is evidence that no work is happening, and each re-verifies that at
		// execution time. Between those two, a dead guest outranks a long hold. Both
		// end a job GitHub still believes is running, but a budget breach claims
		// only that the hold is long, while a refused transport is fresh evidence
		// that the guest executing the job is gone — and the reclaim an operator
		// reads must be the true one (ADR 0040).
		safer := confirmedInactive || stalled || lingering || stopped
		guestDead = guestDead && !safer
		overBudget = overBudget && !safer && !guestDead
		operation := Operation{Kind: OperationDrain, Instance: instance.ID, Profile: instance.Profile, Route: instance.Route,
			Recovery: true, ConfirmedInactive: confirmedInactive, StalledAssignment: stalled, LingeringRunner: lingering,
			OccupancyExceeded: overBudget, GuestUnresponsive: guestDead}
		if overBudget || guestDead {
			// These two reclaims end a job that GitHub still believes is running, so
			// the durable operation must name that job. Every other drain cause implies
			// there is no job left to name (ADR 0036, ADR 0040).
			operation.Demand = instance.Demand
		}
		operation.ID = stableID("op", operation)
		recoveries = append(recoveries, operation)
	}
	return recoveries
}

// surplusGrace is how long a guest whose job another runner started stays for
// the next job of its set, which GitHub hands over within seconds (ADR 0115).
const surplusGrace = time.Minute

// stalledAssignment reports whether an assigned instance has exceeded the
// assignment deadline with no evidence a job ever started. The instance FSM is
// the evidence: only a JobStarted demand event advances Assigned -> Running, so
// an instance still Assigned past the deadline provably never began a job. It
// deliberately narrows to a powered-on, unconfirmed assignment — a stopped or
// already-confirmed-inactive instance is handled by the pre-existing recovery
// gates — and stays fail-closed when the entry time or deadline is unknown, so
// it can only open the guarded recovery path, never bypass its evidence check.
func stalledAssignment(now time.Time, assignedTimeout time.Duration, instance domain.Instance) bool {
	if instance.JobElsewhere {
		assignedTimeout = min(assignedTimeout, surplusGrace)
	}
	return instance.State == domain.InstanceAssigned && instance.Power == domain.InstancePowerRunning &&
		!instance.RecoveryReady && assignedTimeout > 0 && !instance.AssignedSince.IsZero() &&
		now.Sub(instance.AssignedSince) >= assignedTimeout
}

// provisionStalled reports whether an instance whose VM already exists has
// spent longer than the provisioning deadline in one provisioning step.
//
// It exists for 2026-10-11: on the Mac Studio, `tart exec` into a booted guest
// began hanging at bootstrap, and the provisioning operation retried that step
// against the same VM 395 times over seven hours. Every other recovery is
// scoped to Assigned or Running, so nothing could release the instance, and the
// macOS handoff reserved behind it stalled the node's whole macOS queue.
//
// Retrying the step on the same guest cannot succeed when the guest itself is
// the fault; a fresh clone can. It is narrow and fail-closed: Cloning, Booting,
// and Reachable only, a configured deadline, and a known entry time. Planned
// is left out because its VM does not exist yet and it may legitimately wait on
// another operation; Registering is left out because the instance FSM does not
// let it drain. The deadline is the assignment deadline: an instance that has
// not got past one provisioning step in that long would have missed it anyway.
func provisionStalled(now time.Time, deadline time.Duration, instance domain.Instance) bool {
	switch instance.State {
	case domain.InstanceCloning, domain.InstanceBooting, domain.InstanceReachable:
	default:
		return false
	}
	return deadline > 0 && !instance.ProvisioningSince.IsZero() && now.Sub(instance.ProvisioningSince) >= deadline
}

// lingeringRunner reports whether a Running instance has exceeded the
// idle-runner deadline while its bound demand shows no active job. Unlike a
// stalled assignment — whose FSM state alone proves no job started — a Running
// instance's state is ambiguous, so JobInactive (demand status is not
// JobStarted: terminal, cancelled-before-start, or completed) is the evidence
// that no work is executing. It narrows to a powered-on, unconfirmed runner —
// a stopped or already-confirmed-inactive instance is handled by the
// pre-existing recovery gates — and stays fail-closed when the entry time or
// deadline is unknown, so it can only open the guarded recovery path (whose
// execution-time runner-keyed RunnerBusy re-check is the real gate, ADR 0074),
// never bypass it. The
// deadline is deliberately generous so a job completing normally drains through
// the ordinary completion path long before this fires. The busy-drain
// invariant is preserved: an instance with an active job has JobInactive false
// and is never a candidate, regardless of age.
func lingeringRunner(now time.Time, idleTimeout time.Duration, instance domain.Instance) bool {
	return instance.State == domain.InstanceRunning && instance.Power == domain.InstancePowerRunning &&
		!instance.RecoveryReady && instance.JobInactive && idleTimeout > 0 && !instance.RunningSince.IsZero() &&
		now.Sub(instance.RunningSince) >= idleTimeout
}

// OccupancyWarnFraction is the share of a profile's occupancy budget at which a
// hold becomes worth saying out loud. It exists so the condition is visible
// while it is happening rather than in the post-mortem that produced ADR 0036:
// three quarters of the budget leaves an operator a quarter of it to look, and
// is late enough that an ordinary long job does not cry wolf on every tick.
const OccupancyWarnFraction = 0.75

// occupancyExceeded reports whether an instance has held its profile's resource
// vector past that profile's wall-clock ceiling. Unlike stalledAssignment and
// lingeringRunner it does NOT claim the runner is idle — the incident it exists
// for was a genuinely executing job — so it is deliberately narrow: it needs a
// configured ceiling, a VM that is not proven idle, and a measurable occupancy,
// and it stays fail-closed on every one of them. An unconfigured ceiling is no
// ceiling, never a zero one.
//
// The VM condition is "not proven idle" rather than "powered on" since issue
// #252. The narrowing to a powered-on VM was written for the reason every gate
// beside it states — a stopped or absent instance is reclaimed by a cheaper gate
// that needs no ceiling — and that reasoning does not survive a third answer. An
// instance whose power the backend cannot read has NO cheaper gate: the stopped
// recovery may not act on it, by construction. Leaving it out here made an
// unreadable reading a way to hold a vector forever, which is the exact condition
// ADR 0036 exists to bound, and the sweep found it the first time the fault was
// drawn.
func occupancyExceeded(now time.Time, profiles map[domain.ProfileID]domain.Profile, instance domain.Instance) bool {
	profile, known := profiles[instance.Profile]
	if !known || profile.OccupancyBudget <= 0 || instance.Power.ProvenIdle() {
		return false
	}
	age, measured := instance.Occupancy(now)
	return measured && age >= profile.OccupancyBudget
}

// guestUnresponsive reports whether a Running instance's guest has stopped
// answering the node's liveness probe for long enough, and hard enough, to be
// called dead.
//
// Like the occupancy budget it does NOT claim the runner is idle — the incident
// it exists for was a job GitHub reported in_progress for another eleven minutes
// after its kernel panicked — so it is deliberately narrow and fail-closed on
// every input: it needs a configured bound, a Running instance, a powered-on VM,
// and an accumulator that satisfies both halves of the bound.
//
// It is restricted to Running rather than also Assigned on purpose. An instance
// that never reached Running has never had a guest worth probing for this
// reason, and the assignment deadline already owns that ground.
//
// The VM condition is "not proven idle" rather than "powered on" for the reason
// the occupancy budget's is (issue #252), and here it also does something better
// than restore a bound: the guest probe is an INDEPENDENT source. When the
// backend enumeration cannot say whether the machine is running, the guest itself
// still can, and a verdict built on five refused probes over ninety seconds rests
// on evidence the unreadable enumeration never provided.
func guestUnresponsive(now time.Time, policy domain.GuestLivenessPolicy, instance domain.Instance) bool {
	if instance.State != domain.InstanceRunning || instance.Power.ProvenIdle() {
		return false
	}
	return policy.Confirmed(instance.Guest, now)
}

// GuestSilence is one instance whose guest has refused an unbroken run of
// liveness probes, with everything an operator needs to judge it: how many
// probes, for how long, against what bound, and which job dies with it.
//
// It exists because issue #236's eight production deaths left no daemon log line
// at all. The fleet's only record of any of them was a drain that followed
// GitHub's failure by minutes, and nothing anywhere named the instance, the job,
// or the moment the guest went quiet.
type GuestSilence struct {
	Instance  string
	Profile   domain.ProfileID
	Repo      string
	Demand    domain.DemandKey
	Resources domain.Resources
	// Refusals is the length of the current unbroken run of hard refusals, and
	// Silence is how long it has lasted.
	Refusals int
	Silence  time.Duration
	// LastAlive is the last instant the guest executed a probe, zero when it never
	// did within this daemon's memory.
	LastAlive time.Time
	// RequiredRefusals and Window are the bound this silence was judged against,
	// both zero when no bound is configured. They travel beside the measurement
	// because the measurement alone is unreadable: two refusals is a hiccup and
	// five is a verdict only if something says which.
	RequiredRefusals int
	Window           time.Duration
	// Unresponsive is the verdict: this guest has satisfied both halves of the
	// configured bound and the fleet has called it dead.
	Unresponsive bool
}

// GuestSilences reports every live instance whose guest is in an unbroken run of
// refusals, ordered by instance identity so a rendering, a metric, and a log line
// are stable. A guest that answered its last probe is not silent and is not
// reported; an unmeasurable silence is not reported either, because a silence
// nobody can time is not a measurement.
func GuestSilences(now time.Time, config Config, instances []domain.Instance) []GuestSilence {
	reports := make([]GuestSilence, 0, len(instances))
	for _, instance := range sortedInstances(instances) {
		if !instance.Live() {
			continue
		}
		silence, measured := instance.Guest.Silence(now)
		if !measured {
			continue
		}
		reports = append(reports, GuestSilence{Instance: instance.ID, Profile: instance.Profile, Repo: instance.Repo,
			Demand: instance.Demand, Resources: instance.Resources, Refusals: instance.Guest.Refusals,
			Silence: silence, LastAlive: instance.Guest.LastAlive,
			RequiredRefusals: config.GuestLiveness.ConsecutiveRefusals, Window: config.GuestLiveness.Window,
			Unresponsive: guestUnresponsive(now, config.GuestLiveness, instance)})
	}
	return reports
}

// Occupancy is one instance's hold on the resource vector its profile reserves,
// with everything an operator needs to judge it: how long, against what ceiling,
// and whether work is waiting that the held vector would fit. It is a pure
// projection of the same inputs the scheduler plans from, so the warning, the
// metric, the doctor finding, and the reap can never disagree about a hold.
type Occupancy struct {
	Instance  string
	Profile   domain.ProfileID
	Repo      string
	Demand    domain.DemandKey
	Resources domain.Resources
	Age       time.Duration
	// Budget is the profile's ceiling, or zero when the profile sets none. Warned
	// and OverBudget are always false in that case: an unbounded hold cannot be
	// past a bound.
	Budget     time.Duration
	Warned     bool
	OverBudget bool
	// StarvesQueuedDemand reports that at least one demand the fleet has queued
	// and not yet incarnated would fit inside this instance's vector. It is what
	// separates a slow job from a fleet incident, and it is the condition
	// `fleet doctor` names.
	StarvesQueuedDemand bool
	// HelpsSet is the instance's own field: the set of another node it helps.
	HelpsSet int64
}

// Occupancies reports every live instance that is holding a vector, ordered by
// instance identity so a rendering, a metric, and a log line are stable.
func Occupancies(now time.Time, config Config, instances []domain.Instance, demands []domain.Demand) []Occupancy {
	waiting := queuedVectors(config, instances, demands)
	reports := make([]Occupancy, 0, len(instances))
	for _, instance := range sortedInstances(instances) {
		age, measured := instance.Occupancy(now)
		if !measured {
			continue
		}
		report := Occupancy{Instance: instance.ID, Profile: instance.Profile, Repo: instance.Repo, HelpsSet: instance.HelpsSet,
			Demand: instance.Demand, Resources: instance.Resources, Age: age,
			Budget: config.Profiles[instance.Profile].OccupancyBudget}
		if report.Budget > 0 {
			report.Warned = age >= time.Duration(float64(report.Budget)*OccupancyWarnFraction)
			report.OverBudget = age >= report.Budget
		}
		for _, required := range waiting {
			if instance.Resources.CanFit(required) {
				report.StarvesQueuedDemand = true
				break
			}
		}
		reports = append(reports, report)
	}
	return reports
}

// queuedVectors is the resource vector of every demand that is waiting: queued,
// configured, and not already incarnated by a live instance. A demand whose own
// instance exists is not waiting on anybody's vector.
func queuedVectors(config Config, instances []domain.Instance, demands []domain.Demand) []domain.Resources {
	incarnated := make(map[domain.DemandKey]bool, len(instances))
	for _, instance := range instances {
		if instance.IncarnatesDemand() {
			incarnated[instance.Demand] = true
		}
	}
	vectors := make([]domain.Resources, 0, len(demands))
	for _, demand := range demands {
		profile, known := config.Profiles[demand.Profile]
		if !known || incarnated[demand.Key] {
			continue
		}
		vectors = append(vectors, profile.Resources)
	}
	return vectors
}

func normalizedDemands(in Input) []domain.Demand {
	seen := make(map[domain.DemandKey]bool)
	result := make([]domain.Demand, 0, len(in.Demands.Value))
	for _, demand := range in.Demands.Value {
		profile, ok := in.Config.Profiles[demand.Profile]
		if seen[demand.Key] || demand.Key.Validate() != nil || !ok || profile.Platform != demand.Platform || profile.Route != demand.Route {
			continue
		}
		if !demand.NotBefore.IsZero() && demand.NotBefore.After(in.Now) {
			continue
		}
		seen[demand.Key] = true
		result = append(result, demand)
	}
	sort.Slice(result, func(i, j int) bool { return demandLess(result[i], result[j]) })
	return result
}

func demandLess(a, b domain.Demand) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.Key.String() < b.Key.String()
}

func partition(demands []domain.Demand) (linux, macos []domain.Demand) {
	for _, demand := range demands {
		switch demand.Platform {
		case domain.PlatformMacOS:
			macos = append(macos, demand)
		case domain.PlatformLinux:
			linux = append(linux, demand)
		}
	}
	return linux, macos
}

func planLinux(in Input, plan Plan, demands []domain.Demand) Plan {
	demands = besideAgedForeignHead(in, consumeCompatibleIdle(demands, in.Instances.Value),
		foreignQueue(in, plan, domain.PlatformMacOS))
	if len(demands) == 0 {
		plan.Next.Reservation = nil
		return plan
	}
	free, agedFree := linuxFree(in), linuxFreeAged(in)
	free.Slots = min(free.Slots, admissionsPerTick)
	agedFree.Slots = min(agedFree.Slots, admissionsPerTick)
	baseCounts := activeRepoCounts(in.Instances.Value)

	if reserved, ok := reservedDemand(in.Prior.Reservation, demands); ok && reservationStillHeadsQueue(in, demands, reserved) {
		profile := in.Config.Profiles[reserved.Profile]
		// A reservation is only ever held by an aged head, so its feasibility is
		// judged against the starvation envelope.
		axis := admissionAxis(profile.Resources, agedFree, reserved.Key.Repo, baseCounts, nil, in.Config.RepoCaps)
		if axis == ReservationAxisNone {
			plan.Operations = append(plan.Operations, spawnOperation(reserved, nil))
			plan.Next.Reservation = nil
		} else {
			plan.Next.Reservation = copyReservation(in.Prior.Reservation)
			plan.ReservationAxis = axis
			backfill := safeBackfill(in, demands, free, baseCounts, plan.Next.Reservation, nil)
			plan.Operations = append(plan.Operations, backfill...)
			if len(backfill) > 0 {
				plan.Next.DRRCursor = backfill[len(backfill)-1].Demand.Repo
			}
		}
		return plan
	}
	plan.Next.Reservation = nil

	aged, young := splitAged(in.Now, in.Config.FairnessAge, demands)
	if len(aged) > 0 {
		// The aged band's own order, not the raw age list: ADR 0057's fair share is
		// a key inside this band, and a rule the macOS pass applies and this one
		// does not is not a rule. It decides both what is admitted here and, when
		// the band stops being feasible, which head mints the reservation.
		admittedBefore := len(plan.Operations)
		for _, candidate := range agedQueueOrder(in, aged) {
			// The pace is not a capacity: a tick that has admitted its allowance
			// stops here rather than reserve the next head against slots only the
			// pace withheld.
			if len(plan.Operations)-admittedBefore >= admissionsPerTick {
				break
			}
			profile := in.Config.Profiles[candidate.Profile]
			selected := spawnedDemands(plan.Operations)
			if axis := admissionAxis(profile.Resources, agedFree, candidate.Key.Repo, baseCounts, selected, in.Config.RepoCaps); axis != ReservationAxisNone {
				plan.Next.Reservation = &domain.Reservation{Demand: candidate.Key, Profile: candidate.Profile, Resources: profile.Resources, Since: in.Now}
				plan.ReservationAxis = axis
				backfill := safeBackfill(in, demands, free, baseCounts, plan.Next.Reservation, selected)
				plan.Operations = append(plan.Operations, backfill...)
				if len(backfill) > 0 {
					plan.Next.DRRCursor = backfill[len(backfill)-1].Demand.Repo
				}
				break
			}
			plan.Operations = append(plan.Operations, spawnOperation(candidate, nil))
			// An admitted aged spawn consumes real capacity in both envelopes.
			agedFree, _ = agedFree.Sub(profile.Resources)
			if remaining, ok := free.Sub(profile.Resources); ok {
				free = remaining
			} else {
				free = domain.Resources{}
			}
		}
		return plan
	}

	ordered := youngPriorityOrder(in, young, in.Prior.DRRCursor, in.Config)
	selected := exactSelect(in.Now, ordered, free, baseCounts, in.Config)
	for _, candidate := range selected {
		plan.Operations = append(plan.Operations, spawnOperation(candidate, nil))
	}
	if len(selected) > 0 {
		plan.Next.DRRCursor = selected[len(selected)-1].Key.Repo
	}
	return plan
}

func linuxFree(in Input) domain.Resources {
	return freeCapacity(in, in.Instances.Value, false)
}

// admissionsPerTick is how many Linux guests one admission pass may admit. It bounds the
// exact allocator's search, which is exhaustive -- O(N^k) over N queued
// candidates -- so k must be a small constant and never the node's slot count,
// which configuration derives from the envelope and lets reach sixteen (ADR
// 0077). It is a pace, not a capacity: a node with more free slots fills them
// over the next ticks, and every envelope this package publishes or judges a
// single vector against keeps its true slot count. Clamping a slot count that is
// at least one never changes whether one vector fits, so a reservation judged
// against the unclamped envelope and admitted against the clamped one reaches
// the same verdict.
const admissionsPerTick = 4

// linuxFreeAged is the starvation-guard envelope for demands past the fairness
// age. It differs from linuxFree in exactly one term: the advisory CPU-idle
// clamp does not apply. Every hard bound is untouched -- the Linux-only cap, the
// physical total net of live reservations, the measured memory residual, and the
// slot ceiling -- so aged work can wait on real capacity but never on a quiet
// moment that a host with an active tenant may never produce.
func linuxFreeAged(in Input) domain.Resources {
	return freeCapacity(in, in.Instances.Value, true)
}

// freeCapacity is the admission envelope given a set of occupying instances.
// Taking the instances as a parameter lets callers ask the same question about a
// hypothetical occupancy under whichever capacity model is configured, so the
// static and elastic models can never drift apart.
// A configured host budget applies last and to both models, because it is a
// ceiling on the total rather than a term of either one: it must narrow the
// elastic model's physical bound and the static model's configured constant
// alike, and it must survive the aged CPU-idle lift below. Aged work escapes an
// advisory throttle; it does not escape a declared ceiling.
func freeCapacity(in Input, instances []domain.Instance, aged bool) domain.Resources {
	live := liveResources(instances)
	free := staticFree(in, instances)
	if in.Config.ElasticHostEnvelope {
		free = elasticFree(in, instances, live, aged)
	}
	return budgetBound(free, in.Config.HostBudget, live)
}

// budgetBound narrows an envelope by the operator's declared ceiling less what
// live instances of every platform already hold. It reuses the physical-total
// arithmetic deliberately: a budget is a physical total the operator asserts
// instead of one the probe measured, so an unset dimension imposes no bound for
// exactly the reason an unobserved one does not.
func budgetBound(free, budget, live domain.Resources) domain.Resources {
	return domain.Resources{
		CPU:      physicalBound(free.CPU, budget.CPU, live.CPU),
		MemoryMB: physicalBound(free.MemoryMB, budget.MemoryMB, live.MemoryMB),
		Slots:    physicalBound(free.Slots, budget.Slots, live.Slots),
	}
}

// staticFree is ADR 0012's envelope: one configured cross-platform constant that
// every live instance is subtracted from, clamped by the measured residual.
func staticFree(in Input, instances []domain.Instance) domain.Resources {
	free := in.Config.LinuxCapacity
	for _, instance := range instances {
		if instance.ConsumesHostResources() {
			var ok bool
			free, ok = free.Sub(instance.Resources)
			if !ok {
				return domain.Resources{}
			}
		}
	}
	return minResources(free, in.Host.Value.Available)
}

// liveResources totals what instances hold on the host right now, regardless of
// platform. It is the term every total bound is charged against.
func liveResources(instances []domain.Instance) domain.Resources {
	live := domain.Resources{}
	for _, instance := range instances {
		if !instance.ConsumesHostResources() {
			continue
		}
		live = live.Add(instance.Resources)
	}
	return live
}

// elasticFree bounds admission by the observed physical host instead of a static
// configured constant, so the fleet can expand into an idle host and yield as the
// host's own tenant gets busy. Three bounds apply together:
//
//   - LinuxCapacity caps Linux only, which is what its name says. A macOS VM no
//     longer consumes the Linux budget.
//   - The observed physical total (Host.Capacity) is charged for every live
//     instance regardless of platform, so aggregate reservations can never exceed
//     the real machine even during a boot burst.
//   - The measured residual (Host.Available) clamps the result. It is already net
//     of everything running, so live instances are not charged against it twice.
func elasticFree(in Input, instances []domain.Instance, live domain.Resources, aged bool) domain.Resources {
	free := in.Config.LinuxCapacity
	for _, instance := range instances {
		if !instance.ConsumesHostResources() || instance.Platform != domain.PlatformLinux {
			continue
		}
		remaining, ok := free.Sub(instance.Resources)
		if !ok {
			return domain.Resources{}
		}
		free = remaining
	}
	total := in.Host.Value.Capacity
	free = domain.Resources{
		CPU:      physicalBound(free.CPU, total.CPU, live.CPU),
		MemoryMB: physicalBound(free.MemoryMB, total.MemoryMB, live.MemoryMB),
		Slots:    physicalBound(free.Slots, total.Slots, live.Slots),
	}
	available := in.Host.Value.Available
	// Instantaneous CPU idle is an advisory throttle, and the probe's own design
	// forbids advisory signals from fail-closing admission indefinitely. For a
	// demand past the fairness age the clamp is lifted: ADR 0012 promises aging
	// prevents starvation, and FIFO position is worthless if the envelope never
	// opens. vCPUs time-share, so admitting an aged job against the physical
	// bound degrades gracefully; memory does not time-share, so its measured
	// residual stays hard for aged work too.
	if aged {
		available.CPU = free.CPU
	}
	return minResources(free, available)
}

// physicalBound narrows one configured dimension by the observed physical total
// less what live instances already hold. A non-positive total means the adapter
// did not observe that dimension, so the configured cap stands alone: an
// unobserved physical total must never masquerade as a zero measurement and
// silently close admission.
func physicalBound(configured, total, live int) int {
	if total <= 0 {
		return configured
	}
	return min(configured, max(0, total-live))
}

func minResources(a, b domain.Resources) domain.Resources {
	return domain.Resources{CPU: min(a.CPU, b.CPU), MemoryMB: min(a.MemoryMB, b.MemoryMB), Slots: min(a.Slots, b.Slots)}
}

func activeRepoCounts(instances []domain.Instance) map[string]int {
	counts := make(map[string]int)
	for _, instance := range instances {
		if !instance.Live() || instance.State == domain.InstanceOnlineIdle || releasedItsRepositorySlot(instance.State) {
			continue
		}
		counts[instance.Repo]++
	}
	return counts
}

// AtRepositoryCap reports that a repository runs as many jobs as its cap allows. Its
// next one waits for one of them, however much room the node has.
func AtRepositoryCap(in Input, repo string) bool {
	return activeRepoCounts(in.Instances.Value)[repo] >= repoCapLimit(in.Config.RepoCaps, repo)
}

// releasedItsRepositorySlot reports whether a teardown has gone far enough that
// the instance no longer occupies one of its repository's concurrent slots.
//
// **Deregistration is the line, and `draining` is deliberately on the other side
// of it.** A draining instance can be sent back to `running` by the drain's own
// re-verification at the moment of acting (ADR 0033) with its job still
// executing, and the slot the scheduler admitted into meanwhile cannot be
// un-admitted — the replacement's VM is already cloning. The simulator produced
// exactly that: three instances of a two-instance repository on
// `geekom-linux-amd64` seed 87, the third admitted while the second was draining
// on a power reading its own drain then disproved.
//
// It is the same rule `domain.ConsumesHostResources` states about the host
// vector, on the other capacity a teardown gives back, and it commits one edge
// earlier for a reason the states already carry: past deregistration GitHub
// cannot hand this runner a job at all, so the repository slot is genuinely free
// while the machine may still be executing (issue #247, ADR 0043).
func releasedItsRepositorySlot(state domain.InstanceState) bool {
	switch state {
	case domain.InstanceDeregistering, domain.InstanceStopping, domain.InstanceDeleted, domain.InstanceFailed:
		return true
	default:
		return false
	}
}

func consumeCompatibleIdle(demands []domain.Demand, instances []domain.Instance) []domain.Demand {
	idle := make(map[string]int)
	for _, instance := range instances {
		if instance.State == domain.InstanceOnlineIdle {
			idle[matchKey(instance.Repo, instance.Profile, instance.Route)]++
		}
	}
	result := make([]domain.Demand, 0, len(demands))
	for _, demand := range demands {
		key := matchKey(demand.Key.Repo, demand.Profile, demand.Route)
		if idle[key] > 0 {
			idle[key]--
			continue
		}
		result = append(result, demand)
	}
	return result
}

func matchKey(repo string, profile domain.ProfileID, route domain.Route) string {
	return repo + "\x00" + string(profile) + "\x00" + string(route)
}

func reservedDemand(reservation *domain.Reservation, demands []domain.Demand) (domain.Demand, bool) {
	if reservation == nil {
		return domain.Demand{}, false
	}
	for _, demand := range demands {
		if demand.Key == reservation.Demand && demand.Profile == reservation.Profile {
			return demand, true
		}
	}
	return domain.Demand{}, false
}

// reservationStillHeadsQueue reports whether a held reservation still names the
// aged global-FIFO head, which is the only demand a reservation may ever be for.
//
// A reservation is made for the oldest aged demand that does not fit, and it is
// re-checked FIRST on every later tick so it wins the first vector large enough
// for it (ADR 0017, ADR 0029). That contract protects the head from work that is
// YOUNGER than it. It was never a licence to outrank work that is OLDER, and the
// plannable queue is not frozen while a reservation is held: a demand a live
// instance incarnates is absent from it by ADR 0027 and returns to it the instant
// that instance dies -- carrying its GitHub queue time, which is what every aging
// rule in this package measures from.
//
// So a recovery drain can put a demand back in front of the reserved head, and
// before this check the head was admitted anyway: `planLinux` returned from the
// reservation branch without ever consulting the queue it had just been handed,
// even though `priorityOrder` had already ranked the returning demand first. That
// is ADR 0004's rule 1 broken by the very mechanism that exists to keep it, and
// the simulator found it as a repeating cycle -- an assignment that stalls, is
// recovered, releases the oldest demand, and loses the freed vector to the
// standing reservation, every deadline, forever (issue #208, seed 55 of the
// container-node arm).
//
// When the reservation no longer heads the queue it is re-derived instead of
// obeyed: the aged loop below admits the true head and reserves whatever it
// cannot fit, so the demand that lost the reservation is first in line behind the
// older work that displaced it. Nothing younger gains anything either way.
func reservationStillHeadsQueue(in Input, demands []domain.Demand, reserved domain.Demand) bool {
	for _, demand := range demands {
		if demand.Key == reserved.Key || !demandAged(in.Now, in.Config.FairnessAge, demand) {
			continue
		}
		if outranksReservation(in, demand, reserved) {
			return false
		}
	}
	return true
}

// outranksReservation asks the aged band's own question of two aged demands:
// higher priority tier first, then older first. It must be the aged band's rule
// and not age alone, or a reservation made before a tier escalated would keep
// being obeyed after priorityOrder stopped agreeing with it -- which is the
// 2026-08-09 incident reappearing through the mechanism that exists to protect
// the head (issue #224). With no tier declared the tiers are equal and this is
// demandLess, exactly as it was.
func outranksReservation(in Input, candidate, reserved domain.Demand) bool {
	candidateTier := effectiveTier(in.Now, candidate, in.Config)
	reservedTier := effectiveTier(in.Now, reserved, in.Config)
	if candidateTier != reservedTier {
		return candidateTier > reservedTier
	}
	return demandLess(candidate, reserved)
}

func copyReservation(reservation *domain.Reservation) *domain.Reservation {
	if reservation == nil {
		return nil
	}
	copy := *reservation
	return &copy
}

// safeBackfill reserves the full resource vector, then performs exact
// admission only inside the component-wise remainder. Thus backfill can never
// delay the reserved job once its non-resource blocker clears.
//
// When the reserved head does not fit the free envelope AT ALL that remainder is
// empty, and holding the whole residual idle protects nothing: such a head is
// blocked by live instances holding the resources it needs, so it cannot start
// until they release no matter what backfill does — it is NOT waiting on
// backfill to stop. This is the same distinction PR #78/#83 drew for a
// resource-infeasible macOS head, and leaving it unhandled for the Linux head
// froze the queue in the 2026-07-25 incident: an aged 4 CPU / 8192 MB `large`
// head behind a macOS builder wedged in `draining` (7 CPU / 12288 MB, its
// deregister refused because the runner was busy) starved five medium and five
// large jobs for ~45 minutes on a host with 3 CPU / 4096 MB free — room for a
// `medium`. Admission is therefore permitted in the residual envelope, and the
// reservation contract is preserved by ordering, not by idleness: the reserved
// head is re-checked FIRST on every later tick (see planLinux's reservedDemand
// branch), so it wins the first vector large enough for it.
//
// A head its own REPOSITORY CAP holds out lends the same way, and for the same
// reason (issue #226, ADR 0038). `feasible` folds two terms and `planLinux`
// holds the reservation when either one refuses the head; the vector term has
// had this release rule since 2026-07-25 and the cap term never did, although
// ADR 0017's rationale transfers word for word — a head at its repository's cap
// cannot start until one of that repository's own instances exits, whatever
// backfill does. It is not waiting on backfill to stop either, and withholding
// costs an idle vector the size of the starved profile for the entire runtime of
// the blocking job (ADR 0029's units).
//
// On today's envelope arithmetic the two terms are exhaustive, which is worth
// stating because it sizes the change. The head is judged in the starvation
// envelope and backfill plans in the throttled one, and the first always
// contains the second, so a head refused on the VECTOR can never satisfy
// `free.Sub` here. The withheld branch was therefore only ever reachable for a
// CAP-held head: issue #226 is not a corner of this function, it is the whole of
// its remainder path.
//
// What is lent is bounded by ADR 0017's own promise that "no equal-or-larger job
// can jump the queue". That promise is automatic while the lent capacity belongs
// to a head that does not FIT it — a candidate inside `free` must be strictly
// smaller than a head that overflows `free`. A cap-held head fits, so the
// promise becomes `takesTheReservedVector` and is applied to every candidate
// whenever anything beyond the remainder is lent: provably a no-op on the vector
// axis, load-bearing on the cap axis.
func safeBackfill(in Input, demands []domain.Demand, free domain.Resources, baseCounts map[string]int, reservation *domain.Reservation, alreadySelected []domain.Demand) []Operation {
	counts := cloneCounts(baseCounts)
	for _, demand := range alreadySelected {
		counts[demand.Key.Repo]++
	}
	// The head holds one slot of its repository, whatever it waits for (ADR 0030). A job
	// that took it would keep it past the release of the vector the head waits for.
	counts[reservation.Demand.Repo]++
	remainder, fits := free.Sub(reservation.Resources)
	excluded := map[domain.DemandKey]bool{reservation.Demand: true}
	for _, demand := range alreadySelected {
		excluded[demand.Key] = true
	}
	var candidates []domain.Demand
	for _, demand := range demands {
		if excluded[demand.Key] {
			continue
		}
		// The head's vector is lent, so ADR 0017's queue-position guarantee is a
		// rule here rather than a by-product of the subtraction that used to
		// imply it. `remainder` no longer bounds admission; it only says which
		// candidates sit BESIDE the head and are therefore not jumping it.
		if jumpsTheReservedHead(in.Config, reservation, remainder, fits, demand) {
			continue
		}
		candidates = append(candidates, demand)
	}
	// The backfill lane ranks its own candidates by the one order this package
	// has: aged band first, priority tier inside each band.
	ordered := priorityOrder(in, candidates)
	selected := exactSelect(in.Now, ordered, free, counts, in.Config)
	operations := make([]Operation, 0, len(selected))
	for _, demand := range selected {
		operations = append(operations, spawnOperation(demand, nil))
	}
	return operations
}

// takesTheReservedVector reports whether one candidate is equal to or larger
// than the reserved head's vector, which is the job ADR 0017 promises can never
// jump the queue:
//
//	Because anything admitted in this path is by construction too small to fit
//	the reserved vector, no equal-or-larger job can jump the queue.
//
// "By construction" is exact, and it is a construction of the FIT TEST rather
// than a rule anybody wrote down. It holds automatically while the only capacity
// ever lent belongs to a head that does not fit `free`: such a head overflows
// `free` in some dimension, and a candidate bounded by `free` is strictly
// smaller there, so it cannot contain the head's vector. The moment a head that
// DOES fit lends its vector — which is what a cap-held head does under ADR 0038
// — the construction ends, because `free` now holds the head's whole vector and
// an equal-or-larger peer could take it and invert the aged FIFO the reservation
// exists to protect.
//
// So the construction becomes a predicate, applied wherever capacity beyond
// `free - reservation` is lent, on BOTH axes. On the vector axis it is provably
// a no-op, and keeping it there is the point: the guarantee is now stated in one
// place and tested directly instead of being re-derived from arithmetic every
// time somebody changes what a reservation lends.
func takesTheReservedVector(config Config, reservation *domain.Reservation, demand domain.Demand) bool {
	return config.Profiles[demand.Profile].Resources.CanFit(reservation.Resources)
}

// jumpsTheReservedHead reports whether admitting one candidate would let an
// equal-or-larger job take the vector the reserved head is entitled to.
//
// The distinction that matters is WHICH capacity the candidate lands in. Work
// that fits `free - reservation` sits BESIDE the head and cannot delay it by a
// tick: it is admitted for exactly the reason the remainder has always admitted
// work, and no jump is possible because the head's own vector is untouched.
// Applying the no-jump rule there would be strictly worse than the behaviour
// this decision replaces -- it would refuse a `large` that coexists with a
// cap-held `medium` head, which is the very sterilization issue #226 is about.
//
// The rule binds only on a candidate that must eat INTO the head's vector, and
// there it is ADR 0017's guarantee verbatim: nothing equal or larger takes that
// vector. When the head does not fit `free` at all there is no remainder to sit
// beside, so every candidate is judged by the rule -- where, as above, it is
// provably a no-op.
func jumpsTheReservedHead(config Config, reservation *domain.Reservation, remainder domain.Resources,
	remainderExists bool, demand domain.Demand) bool {
	if remainderExists && remainder.CanFit(config.Profiles[demand.Profile].Resources) {
		return false
	}
	return takesTheReservedVector(config, reservation, demand)
}

// demandAged reports whether one demand has crossed the fairness age, using the
// same rule splitAged applies to whole lanes.
func demandAged(now time.Time, age time.Duration, demand domain.Demand) bool {
	return age > 0 && !demand.CreatedAt.IsZero() && now.Sub(demand.CreatedAt) >= age
}

func splitAged(now time.Time, age time.Duration, demands []domain.Demand) (aged, young []domain.Demand) {
	for _, demand := range demands {
		if demandAged(now, age, demand) {
			aged = append(aged, demand)
		} else {
			young = append(young, demand)
		}
	}
	return aged, young
}

// effectiveTier is a demand's priority tier after aging escalation: the tier
// configuration classified it into, plus one rank for every whole
// PriorityEscalation it has waited.
//
// Escalation is what makes tiers safe. A tier alone is a licence for one class
// of work to overtake another indefinitely; escalation converts that into a
// bounded overtaking window, because a waiting demand outranks anything of rank
// N once it is N*PriorityEscalation older. It is monotonic by construction --
// floor(wait / threshold) never falls -- so a demand can never lose ground it
// has already gained, and two demands of one tier stay in age order because they
// escalate together.
//
// A demand with no creation time cannot be aged; it keeps the rank it was
// classified with, exactly as demandAged refuses to age it.
func effectiveTier(now time.Time, demand domain.Demand, config Config) int {
	if config.PriorityEscalation <= 0 || demand.CreatedAt.IsZero() {
		return demand.Priority.Rank
	}
	waited := now.Sub(demand.CreatedAt)
	if waited <= 0 {
		return demand.Priority.Rank
	}
	return demand.Priority.Rank + int(waited/config.PriorityEscalation)
}

// priorityOrder sorts by (tier, age) INSIDE each of ADR 0004's bands. The band
// structure is untouched -- aged global FIFO, then young control-plane, then
// young standard -- and the priority tier is the first key within a band, with
// age the second.
//
// Aging stays the outermost key deliberately. ADR 0004 calls aging the absolute
// starvation guard and this change does not demote it: a declared tier decides
// between demands that have waited comparably, not between a fresh job and one
// that has been queued past the fairness age. That is also what keeps the
// allocators honest -- planLinux re-derives this same aged/young split from the
// list priorityOrder hands it, so a tier that reordered the bands themselves
// would be silently discarded there (the simulator found exactly that, as a
// tier_inversion on the tiered arm's seed 1).
//
// Within the aged band a tier is still decisive, which is the 2026-08-09
// incident: both the release and the pull request's E2E build had waited over an
// hour, so both were aged, and only the tier could tell them apart.
//
// With no tier declared every demand has effective tier zero, every band has one
// group, and this is byte-for-byte the order this function produced before
// issue #224.
func priorityOrder(in Input, demands []domain.Demand) []domain.Demand {
	aged, young := splitAged(in.Now, in.Config.FairnessAge, demands)
	return append(agedQueueOrder(in, aged), youngPriorityOrder(in, young, in.Prior.DRRCursor, in.Config)...)
}

// agedQueueOrder puts one pass's aged candidates into the order the WHOLE
// queue's aged band has this tick, rather than ordering the pass's own slice.
//
// Every pass sees a subset: `planLinux` one platform, `appendMacSpawns` the
// other, the remainder passes a residue of both. ADR 0057's key is a statement
// about the band, and two of its three clauses -- the platform barrier and a
// scope's own FIFO across vectors -- are invisible inside a subset that does not
// contain the demand being protected. Ordering the subset therefore produced
// exactly the inversion the barrier exists to prevent: seed 1, tick 127 of the
// mini arm, a control-plane `xl` promoted over a same-scope peer in the Linux
// pass and, by that promotion, over the macOS `builder` that had been queued
// between them since before either.
//
// So the band is ordered once, from `normalizedDemands`, and a pass reads its
// candidates out of that order. It is the same thing `priorityRank` already says
// about the whole queue, said where the admission actually happens.
func agedQueueOrder(in Input, demands []domain.Demand) []domain.Demand {
	if len(demands) < 2 {
		return demands
	}
	band, _ := splitAged(in.Now, in.Config.FairnessAge, normalizedDemands(in))
	rank := make(map[domain.DemandKey]int, len(band))
	for index, demand := range agedOrder(in, band) {
		rank[demand.Key] = index
	}
	// A candidate the normalized queue does not contain keeps the place the
	// caller gave it, behind everything the band ranks. There is no such demand
	// today; ranking one at zero if there ever were would put an unranked demand
	// at the head of the queue, which is the one answer that could not be right.
	ranked := make(map[domain.DemandKey]int, len(demands))
	for index, demand := range demands {
		if place, known := rank[demand.Key]; known {
			ranked[demand.Key] = place
			continue
		}
		ranked[demand.Key] = len(band) + index
	}
	ordered := append([]domain.Demand(nil), demands...)
	sort.SliceStable(ordered, func(i, j int) bool { return ranked[ordered[i].Key] < ranked[ordered[j].Key] })
	return ordered
}

// byTier orders one band by effective priority tier, highest first. The sort is
// stable, so demands of one tier keep the order the band already had -- which is
// age for the aged band and the throughput lane's own order for a young one.
func byTier(in Input, demands []domain.Demand) []domain.Demand {
	if len(demands) < 2 {
		return demands
	}
	ordered := append([]domain.Demand(nil), demands...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return effectiveTier(in.Now, ordered[i], in.Config) > effectiveTier(in.Now, ordered[j], in.Config)
	})
	return ordered
}

// agedOrder is the aged band's order: ADR 0004's aged FIFO, ADR 0037's declared
// tier over it, and ADR 0057's per-scope fair share between the demands that are
// asking for the same thing.
func agedOrder(in Input, demands []domain.Demand) []domain.Demand {
	return byScopeFairShare(in, byTier(in, demands))
}

// byScopeFairShare is ADR 0057. Among the demands of one profile -- the ones
// competing for the very same slot -- a scope that already holds slots on this
// node yields to a scope that holds none. Only those demands are ever exchanged:
// two profiles are two different questions about the node, and a demand never
// crosses the platform boundary (`fairShareSegments`) or an older demand of its
// own scope (`fairShareRanks`).
//
// It answers the 2026-09-21/22 incident on both Macs. The young lanes have
// round-robined repositories since ADR 0005 (`fairOrder`, inside one resource
// bucket), but the aged band never did -- and on a two-slot Mac running
// 30-to-60-minute jobs every demand is aged within minutes, so the one band that
// was pure FIFO was also the only band that ever ran. A scope that queues a
// batch then owns every slot until that batch drains, because a batch that
// arrived first is older than anything another scope will ever queue: on the
// mini the `pony` scope waited three hours for a twenty-minute job behind a
// continuously refilled `budgie` batch, both scopes aged, and the older one was
// the one already running. Age cannot express that question. Occupancy can.
//
// The occupancy it reads is the one `activeRepoCounts` already charges
// repository caps against, folded to the scope: one notion of "holds a slot",
// stated once, and no new configuration. The tier stays above it because a
// declared tier is how one class of work overtakes another and escalation
// already bounds that (`effectiveTier`); fair share is a statement about equals.
//
// Within one scope the key is constant and the sort is stable, so FIFO survives
// exactly where it was never the problem.
func byScopeFairShare(in Input, demands []domain.Demand) []domain.Demand {
	if len(demands) < 2 {
		return demands
	}
	share := fairShareRanks(activeScopeCounts(in.Instances.Value), demands)
	ordered := append([]domain.Demand(nil), demands...)
	for _, segment := range fairShareSegments(demands) {
		if len(segment) < 2 {
			continue
		}
		competing := make([]domain.Demand, 0, len(segment))
		for _, index := range segment {
			competing = append(competing, demands[index])
		}
		sort.SliceStable(competing, func(i, j int) bool {
			left, right := competing[i], competing[j]
			if leftTier, rightTier := effectiveTier(in.Now, left, in.Config), effectiveTier(in.Now, right, in.Config); leftTier != rightTier {
				return leftTier > rightTier
			}
			return share[left.Key] < share[right.Key]
		})
		for slot, index := range segment {
			ordered[index] = competing[slot]
		}
	}
	return ordered
}

// fairShareSegments are the index runs fair share may permute: one profile, and
// no demand of the OTHER platform in between.
//
// The platform boundary is a barrier, not a scope question, and ADR 0049 owns
// it: an aged head keeps its place across that boundary, and the two platforms
// share one envelope, so a demand that crosses it takes a vector rather than a
// turn. The simulator says the same thing twice -- seed 82 tick 104 and seed 2
// tick 47 of the mini arm, both property (r) -- and a rule that has to be
// exempted from another property is a rule stated wrongly. Fair share asks who
// gets the next slot of a profile; it does not ask which platform the node
// runs.
func fairShareSegments(demands []domain.Demand) [][]int {
	open := make(map[domain.ProfileID][]int, len(demands))
	var segments [][]int
	for index, demand := range demands {
		for profile, run := range open {
			if profile == demand.Profile || demands[run[0]].Platform == demand.Platform {
				continue
			}
			segments = append(segments, run)
			delete(open, profile)
		}
		open[demand.Profile] = append(open[demand.Profile], index)
	}
	for _, run := range open {
		segments = append(segments, run)
	}
	sort.Slice(segments, func(i, j int) bool { return segments[i][0] < segments[j][0] })
	return segments
}

// fairShareRanks is the slot number each queued demand is asking its scope to
// hold: a scope already running two instances asks for its third with its first
// queued demand, a scope running none asks for its first. Ordering by that
// number is one round of round-robin per slot, seeded by what the node is
// actually running instead of restarted from zero every tick.
//
// It is what makes the rule hold on the tick that frees SEVERAL slots at once --
// the shape a batch produces, because a batch starts together and therefore ends
// together. Ordering on occupancy alone would read zero for every scope on that
// tick and hand the whole node back to the batch.
//
// It is counted over the WHOLE band rather than inside one profile, which is
// what keeps a scope's own FIFO intact across vectors: a `builder` of this scope
// queued earlier raises the rank of its `xl`, so the fair-share key can never
// lift one demand of a scope past an older demand of the same scope. The
// simulator found that directly -- seed 2, tick 47 of the mini arm, a scope's
// younger Linux `xl` taking the vector the same scope's older macOS `builder`
// was waiting for, which is property (r)'s cross-platform inversion.
//
// The demands arrive in age order, so within a scope the ranks ascend and FIFO
// survives untouched.
func fairShareRanks(occupancy map[string]int, demands []domain.Demand) map[domain.DemandKey]int {
	next := make(map[string]int, len(occupancy))
	for scope, count := range occupancy {
		next[scope] = count
	}
	ranks := make(map[domain.DemandKey]int, len(demands))
	for _, demand := range demands {
		scope := scopeOf(demand.Key.Repo)
		ranks[demand.Key] = next[scope]
		next[scope]++
	}
	return ranks
}

// reservedChargePrefix names the synthetic instance `chargeReservedHead` adds
// for the repository slot an aged reserved head is holding open. It is a
// bookkeeping charge against a cap, not a guest.
const reservedChargePrefix = "reserved-"

// activeScopeCounts is how much of this node each GitHub scope is holding: the
// instances of that scope that are physically on the machine.
//
// **It asks a different question from `activeRepoCounts`, and folding one into
// the other was the whole of issue #350.** `activeRepoCounts` answers "how many
// of this repository's concurrent cap slots are spent?", and ADR 0043 releases
// that slot EARLY, at deregistration, precisely so a cap cannot block a
// replacement the fleet has already committed to. Fair share asks "how much of
// this node does this scope hold?" -- and the answer to that is the host vector,
// which `ConsumesHostResources` already names and which the same instance goes
// on holding for one or two lifecycle edges longer (ADR 0043, issue #247).
//
// The two answers differ on four observations, and a scope in any of them reads
// as holding NOTHING while its guest occupies a core:
//
//	state            holds the vector   charged to the cap
//	online-idle      yes                no   (a warm runner between jobs)
//	deregistering    yes                no   (ADR 0043's early cap release)
//	stopping         yes (until the guest is proven idle)   no
//	failed           yes                no
//
// Live trace, mac mini, 2026-09-22 (`tests/replay`): `budgie` held one of the
// mini's two `maestro` slots and had an older `maestro` queued; `pony` held
// nothing and had two. At 14:16Z the other slot was handed to BUDGIE. The rank
// read `budgie` at zero, so both scopes ranked zero, the tie fell through to
// ADR 0004's aged FIFO, and FIFO gives it to whoever queued first -- which, for
// a scope that has been streaming work for hours, it always is. With the vector
// read instead, `budgie` reads one, `pony` reads zero, and ADR 0057 decides the
// tick as it was written to.
//
// Two instances are still not occupancy, and for reasons that survive the
// change. A guest whose vector is genuinely released -- `stopping` with the
// guest proven idle, or a VM proven absent (ADR 0022) -- holds nothing, and the
// slot it released is the one being given away on that very tick. And the
// reserved head's synthetic charge is a cap bookkeeping entry for work that has
// not started; reading it as occupancy would make the head's scope yield the
// very vector the head is queued and waiting for, which is this rule's
// starvation inverted.
func activeScopeCounts(instances []domain.Instance) map[string]int {
	counts := make(map[string]int)
	for _, instance := range instances {
		if !instance.ConsumesHostResources() || strings.HasPrefix(instance.ID, reservedChargePrefix) {
			continue
		}
		counts[scopeOf(instance.Repo)]++
	}
	return counts
}

// scopeOf is the GitHub scope that owns a repository slug: the owner of
// `owner/repo`. A slug with no owner is its own scope, which keeps the function
// total without inventing a name for malformed input.
func scopeOf(repo string) string {
	if owner, _, found := strings.Cut(repo, "/"); found {
		return owner
	}
	return repo
}

// youngPriorityOrder implements two bounded lanes. Control-plane work can
// bypass only young standard work; aged global FIFO is assembled by
// priorityOrder before either lane and therefore remains absolute.
func youngPriorityOrder(in Input, demands []domain.Demand, cursor string, config Config) []domain.Demand {
	controlPlane := make([]domain.Demand, 0, len(demands))
	standard := make([]domain.Demand, 0, len(demands))
	for _, demand := range demands {
		if config.RepoSchedulingClasses[demand.Key.Repo] == domain.SchedulingControlPlane {
			controlPlane = append(controlPlane, demand)
		} else {
			standard = append(standard, demand)
		}
	}
	return append(byTier(in, throughputOrder(controlPlane, cursor, config)),
		byTier(in, throughputOrder(standard, cursor, config))...)
}

type throughputBucket struct {
	event     int
	resources domain.Resources
	demands   []domain.Demand
}

// throughputOrder is a bounded shortest-resource-first policy for young work.
// Aging is applied before this function, so a large job becomes globally FIFO
// before this optimization can starve it. Within an event/resource band the
// existing deterministic repository round-robin remains authoritative.
func throughputOrder(demands []domain.Demand, cursor string, config Config) []domain.Demand {
	var buckets []throughputBucket
	for _, demand := range demands {
		resources := config.Profiles[demand.Profile].Resources
		bucket := -1
		for index := range buckets {
			if buckets[index].event == eventRank(demand.Event) && buckets[index].resources == resources {
				bucket = index
				break
			}
		}
		if bucket < 0 {
			buckets = append(buckets, throughputBucket{event: eventRank(demand.Event), resources: resources})
			bucket = len(buckets) - 1
		}
		buckets[bucket].demands = append(buckets[bucket].demands, demand)
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].event != buckets[j].event {
			return buckets[i].event < buckets[j].event
		}
		return resourceCostLess(buckets[i].resources, buckets[j].resources, config.LinuxCapacity)
	})
	var ordered []domain.Demand
	for _, bucket := range buckets {
		ordered = append(ordered, fairOrder(bucket.demands, cursor)...)
	}
	return ordered
}

func resourceCostLess(a, b, capacity domain.Resources) bool {
	an, ad := dominantShare(a, capacity)
	bn, bd := dominantShare(b, capacity)
	if an*bd != bn*ad {
		return an*bd < bn*ad
	}
	if a.CPU != b.CPU {
		return a.CPU < b.CPU
	}
	if a.MemoryMB != b.MemoryMB {
		return a.MemoryMB < b.MemoryMB
	}
	return a.Slots < b.Slots
}

func dominantShare(resources, capacity domain.Resources) (int64, int64) {
	numerator, denominator := int64(resources.CPU), int64(max(capacity.CPU, 1))
	for _, share := range [][2]int{{resources.MemoryMB, max(capacity.MemoryMB, 1)}, {resources.Slots, max(capacity.Slots, 1)}} {
		nextNumerator, nextDenominator := int64(share[0]), int64(share[1])
		if nextNumerator*denominator > numerator*nextDenominator {
			numerator, denominator = nextNumerator, nextDenominator
		}
	}
	return numerator, denominator
}

func fairOrder(demands []domain.Demand, cursor string) []domain.Demand {
	byRepo := make(map[string][]domain.Demand)
	var repos []string
	for _, demand := range demands {
		if _, exists := byRepo[demand.Key.Repo]; !exists {
			repos = append(repos, demand.Key.Repo)
		}
		byRepo[demand.Key.Repo] = append(byRepo[demand.Key.Repo], demand)
	}
	sort.Strings(repos)
	for repo := range byRepo {
		sort.Slice(byRepo[repo], func(i, j int) bool {
			a, b := byRepo[repo][i], byRepo[repo][j]
			if eventRank(a.Event) != eventRank(b.Event) {
				return eventRank(a.Event) < eventRank(b.Event)
			}
			return demandLess(a, b)
		})
	}
	if len(repos) > 1 && cursor != "" {
		start := sort.SearchStrings(repos, cursor)
		if start < len(repos) && repos[start] == cursor {
			start = (start + 1) % len(repos)
			repos = append(append([]string{}, repos[start:]...), repos[:start]...)
		}
	}
	var result []domain.Demand
	for round := 0; ; round++ {
		added := false
		for _, repo := range repos {
			if round < len(byRepo[repo]) {
				result = append(result, byRepo[repo][round])
				added = true
			}
		}
		if !added {
			return result
		}
	}
}

func eventRank(event domain.Event) int {
	if event == domain.EventPullRequest {
		return 0
	}
	return 1
}

// exactSelect enumerates all feasible combinations while selecting at most
// admissionsPerTick candidates, whatever the free slot count. That makes
// feasibility exact without an unbounded 2^N search.
func exactSelect(now time.Time, candidates []domain.Demand, free domain.Resources, baseCounts map[string]int, config Config) []domain.Demand {
	// Priority band per candidate is ADR 0004's scheduling order: lower band is
	// higher priority. Count maximization is a throughput optimization that
	// must apply only WITHIN a band; it must never admit a larger count of
	// lower-priority work while a feasible higher-priority demand is deferred.
	bands := admissionBands(now, candidates, config)
	numBands := 0
	for _, band := range bands {
		if band+1 > numBands {
			numBands = band + 1
		}
	}
	var best []int
	var search func(index int, remaining domain.Resources, counts map[string]int, chosen []int)
	search = func(index int, remaining domain.Resources, counts map[string]int, chosen []int) {
		if betterAdmission(chosen, best, bands, numBands) {
			best = append([]int(nil), chosen...)
		}
		if index >= len(candidates) || len(chosen) >= min(free.Slots, admissionsPerTick) {
			return
		}
		for i := index; i < len(candidates); i++ {
			candidate := candidates[i]
			profile := config.Profiles[candidate.Profile]
			if counts[candidate.Key.Repo] >= repoCapLimit(config.RepoCaps, candidate.Key.Repo) ||
				!remaining.CanFit(profile.Resources) {
				continue
			}
			nextRemaining, _ := remaining.Sub(profile.Resources)
			nextCounts := cloneCounts(counts)
			nextCounts[candidate.Key.Repo]++
			search(i+1, nextRemaining, nextCounts, append(chosen, i))
		}
	}
	search(0, free, cloneCounts(baseCounts), nil)
	selected := make([]domain.Demand, 0, len(best))
	for _, index := range best {
		selected = append(selected, candidates[index])
	}
	return selected
}

// schedulingBand assigns a demand its priority band for exact admission. The
// bands ARE ADR 0004's scheduling order, in its order: aged work first, in one
// class-blind global FIFO band, then young control-plane, then young standard.
//
// Aging led that list before this function existed, and it must lead it here
// too. Bands used to carry the scheduling class alone, on the reasoning that
// aging is guarded by the reservation head outside exactSelect. It is not: the
// reservation protects ONE head, while safeBackfill and the bounded drain
// backfill hand exactSelect aged and young candidates in the same slice, and
// band coverage is compared before anything else. A young control-plane demand
// therefore outranked an aged standard one — ADR 0004's rule 2 ahead of its
// rule 1 — and the aged demand's global FIFO position bought it nothing
// (FINDING 3 of ADR 0031).
//
// priorityOrder builds exactly these three groups in exactly this order, so a
// candidate list and its band vector now say the same thing.
// admissionBands is the band vector priorityOrder's ordering implies: ADR 0004's
// three bands are the major key and the priority tier is the minor one, which is
// exactly the composition priorityOrder makes -- split by age, order each band by
// tier.
//
// Tiers are compressed to the ranks actually present before they are folded in,
// so the band space stays proportional to the queue rather than to how long its
// oldest demand has been escalating. With one tier present every band index is
// schedulingBand's own, which is what keeps an undeclared policy from moving a
// single admission.
func admissionBands(now time.Time, candidates []domain.Demand, config Config) []int {
	tiers := make([]int, len(candidates))
	present := make([]int, 0, len(candidates))
	seen := make(map[int]bool, len(candidates))
	for i := range candidates {
		tiers[i] = effectiveTier(now, candidates[i], config)
		if !seen[tiers[i]] {
			seen[tiers[i]] = true
			present = append(present, tiers[i])
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(present)))
	rank := make(map[int]int, len(present))
	for index, tier := range present {
		rank[tier] = index
	}
	bands := make([]int, len(candidates))
	for i := range candidates {
		bands[i] = schedulingBand(now, candidates[i], config)*len(present) + rank[tiers[i]]
	}
	return bands
}

func schedulingBand(now time.Time, demand domain.Demand, config Config) int {
	if demandAged(now, config.FairnessAge, demand) {
		return 0
	}
	if config.RepoSchedulingClasses[demand.Key.Repo] == domain.SchedulingControlPlane {
		return 1
	}
	return 2
}

// betterAdmission ranks two feasible index selections by ADR 0004's scheduling
// order. Bands are compared in priority order (band 0 highest), and each band is
// compared exactly as a single lane always was: more admitted demands first,
// then the earlier candidates. The candidate list is already in priority order,
// so a lower index is older work, and one band's answer is settled before the
// next band is consulted at all.
//
// Comparing a band's MEMBERS and not merely its count is what keeps rule 1 above
// rule 2. Counts alone tie whenever two selections admit the same NUMBER of aged
// demands, and that tie used to be broken by the young control-plane band: an
// aged `large` heading the residual lost it to an aged `small` plus a
// one-minute-old control-plane `medium`, because the pair covered one aged
// demand too and added a band-1 admission. Rule 1 is a FIFO over aged work, so
// WHICH aged demand is admitted is decided before any young lane may weigh in.
//
// With every candidate in one band this is byte-for-byte the original
// count/index-lexicographic preference, which is what keeps throughput and
// determinism unchanged for the common case.
func betterAdmission(candidate, incumbent, bands []int, numBands int) bool {
	for band := range numBands {
		candidateBand := bandMembers(candidate, bands, band)
		incumbentBand := bandMembers(incumbent, bands, band)
		if len(candidateBand) != len(incumbentBand) {
			return len(candidateBand) > len(incumbentBand)
		}
		for i := range candidateBand {
			if candidateBand[i] != incumbentBand[i] {
				return candidateBand[i] < incumbentBand[i]
			}
		}
	}
	return false
}

// bandMembers is the chosen candidates that fall in one band, in candidate
// order. bands maps a candidate index to its band.
func bandMembers(chosen, bands []int, band int) []int {
	members := make([]int, 0, len(chosen))
	for _, index := range chosen {
		if bands[index] == band {
			members = append(members, index)
		}
	}
	return members
}

func cloneCounts(source map[string]int) map[string]int {
	result := make(map[string]int, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

// admissionAxis names why a demand cannot be admitted, or ReservationAxisNone
// when it can. It is the ONE derivation of feasibility in this package: the
// decision and the diagnosis are the same value, so they cannot disagree and a
// term added here cannot be left out of what an operator is told.
//
// That fusion is the point. Four scheduler defects came from one seam
// re-deriving feasibility one axis at a time — identity and `maxActive` (#217),
// the envelope (#221/#222), the repository cap (#226/#232) — and a fifth was
// waiting in the diagnostic: `reservationAxis` used to re-state these same two
// terms beside `feasible`, so a third term would have been refused by one and
// unnamed by the other, published as "no axis refuses this head" while the head
// stood refused.
func admissionAxis(resources, free domain.Resources, repo string, base map[string]int,
	selected []domain.Demand, caps map[string]int) ReservationAxis {
	count := base[repo]
	for _, demand := range selected {
		if demand.Key.Repo == repo {
			count++
		}
	}
	vector := !free.CanFit(resources)
	capped := count >= repoCapLimit(caps, repo)
	switch {
	case vector && capped:
		return ReservationAxisBoth
	case vector:
		return ReservationAxisVector
	case capped:
		return ReservationAxisRepositoryCap
	}
	return ReservationAxisNone
}

func feasible(resources, free domain.Resources, repo string, base map[string]int, selected []domain.Demand, caps map[string]int) bool {
	return admissionAxis(resources, free, repo, base, selected, caps) == ReservationAxisNone
}

// repoCapLimit is one repository's configured concurrency cap. An omitted or
// non-positive cap normalizes to one, so an unconfigured repository is bounded
// rather than unbounded. Every admission path reads the cap through here, which
// is what keeps the bound identical for Linux exact admission, macOS admission,
// and ADR 0030's reserved-slack arithmetic.
func repoCapLimit(caps map[string]int, repo string) int {
	if limit := caps[repo]; limit > 0 {
		return limit
	}
	return 1
}

func spawnedDemands(operations []Operation) []domain.Demand {
	result := make([]domain.Demand, 0, len(operations))
	for _, operation := range operations {
		if operation.Kind == OperationSpawn {
			result = append(result, domain.Demand{Key: operation.Demand})
		}
	}
	return result
}

func planMacHandoff(in Input, plan Plan, linuxDemands, macDemands []domain.Demand) Plan {
	macDemands = stableMacHandoffOrder(in.Prior.MacHandoff, macDemands)
	handoff := macHandoffFor(in.Prior.MacHandoff, macDemands[0], in.Now)
	var drains []Operation
	allIdle := true
	filtered := append([]domain.Instance(nil), in.Instances.Value...)
	for _, instance := range sortedInstances(in.Instances.Value) {
		if instance.Platform != domain.PlatformLinux || !instance.ConsumesHostResources() {
			continue
		}
		if instance.State != domain.InstanceOnlineIdle {
			allIdle = false
			continue
		}
		drains = append(drains, drainOperation(instance))
		filtered = removeInstance(filtered, instance.ID)
	}
	plan.Operations = append(plan.Operations, drains...)
	if allIdle {
		nextInput := in
		nextInput.Instances = domain.Fresh(filtered, in.Instances.ObservedAt)
		spawned := appendMacSpawns(nextInput, plan, macDemands, operationIDs(drains))
		if containsSpawn(spawned.Operations) {
			spawned.Next.MacHandoff = nil
			return spawned
		}
		// The macOS head cannot be admitted even with every Linux instance idle
		// or drained (an idle host without headroom for the VM). Fall through to
		// reserve it and bounded-drain feasible Linux instead of stalling — a
		// resource-infeasible head must not deadlock the queue.
	}
	plan.Next.MacHandoff = &handoff
	if !handoff.BackfillAdmitted {
		before := len(plan.Operations)
		backfill := boundedDrainBackfill(in, linuxDemands)
		plan.Operations = append(plan.Operations, backfill...)
		if len(backfill) == 0 {
			// Issue #494: a macOS profile behind the head that fits beside the
			// live work gets the same one-shot wave, under the same latch, so it
			// is not held until the busy Linux jobs end. No drains: it coexists
			// or waits.
			plan = macBackfillBesideHandoff(in, plan, macDemands)
		}
		if containsSpawn(plan.Operations[before:]) {
			plan.Next.MacHandoff.BackfillAdmitted = true
		}
	} else if !hasConsumingForeignMacProfile(in.Instances.Value, handoff.Profile) {
		// Issue #529: the head is still waiting on busy Linux, and the macOS wave
		// it already lent has ended. Lend the next one. The head's extra wait
		// stays one wave: when Linux ends while a wave runs, the spent latch keeps
		// planBehindInfeasibleMacHead from starting another (ADR 0100).
		plan = macBackfillBesideHandoff(in, plan, macDemands)
	}
	return plan
}

func macBackfillBesideHandoff(in Input, plan Plan, macDemands []domain.Demand) Plan {
	if !in.Config.MixedProfileCohorts {
		return plan
	}
	remaining := demandsExcludingProfile(macDemands, macDemands[0].Profile)
	if len(remaining) == 0 {
		return plan
	}
	return appendMacSpawns(in, plan, demandsForProfile(remaining, chosenMacProfile(in, remaining)), nil)
}

// planBehindInfeasibleMacHead admits feasible work behind a macOS head an idle
// host cannot fit. Unlike planMacHandoff the head is not waiting for live work to
// drain for a profile switch, so the bounded one-shot latch is wrong: it would
// drain the queue by a single job and re-wedge. Instead this mirrors planLinux's
// reservation+backfill and admits feasible work in the residual envelope EVERY
// tick: feasible Linux through the exact allocator (respecting Slots and
// RepoCaps), and — only when no Linux is admitted this tick, so the shared
// envelope is never double-counted — the next feasible macOS profile behind the
// head. The head keeps its FIFO priority and spawns the moment the host can fit
// it. MacHandoff is retained for state continuity; the BackfillAdmitted latch is
// never set here, and a latch spent by planMacHandoff binds only as ADR 0100
// says (below).
func planBehindInfeasibleMacHead(in Input, plan Plan, linuxDemands, macDemands []domain.Demand) Plan {
	macHead := priorityOrder(in, macDemands)[0]
	handoff := macHandoffFor(in.Prior.MacHandoff, macHead, in.Now)
	before := len(plan.Operations)
	plan = planLinux(in, plan, linuxDemands)
	plan.Next.MacHandoff = &handoff
	if containsSpawn(plan.Operations[before:]) {
		return plan
	}
	// A handoff whose one-shot wave was already spent (ADR 0100) admits no more
	// macOS behind the head WHILE live macOS work of another profile blocks it,
	// or overlapping replacement waves could keep its vector from ever freeing.
	// The head's own profile does not count: it holds the head by MaxActive, not
	// by a backfill wave. With neither, refusing would wedge.
	remaining := demandsExcludingProfile(macDemands, macHead.Profile)
	spent := handoff.BackfillAdmitted && hasConsumingForeignMacProfile(in.Instances.Value, macHead.Profile)
	if len(remaining) > 0 && !spent {
		plan = planMacOS(in, plan, remaining)
	}
	return plan
}

// besideAgedForeignHead applies ADR 0045's reservation bound across the platform
// boundary: work may be admitted BESIDE an aged head of the OTHER platform,
// never INTO its vector.
//
// A pass plans one platform's queue and is handed the whole envelope. That is
// right — idling the host because the other platform's head cannot run would be
// worse — and it was unbounded: a demand of any rank could take the exact vector
// an older demand of the other platform was waiting for. Production, 2026-08-09:
// a 6 CPU / 12288 MiB instance freed, and five seconds later a Linux pull-request
// job took it while a macOS App Store release that had waited 2h01m kept waiting
// — it got the host only when an operator cancelled the Linux job by hand
// (issue #225).
//
// Reservations are authored in `planLinux` over Linux demands, so a macOS head
// never had one, and a Linux head only has one on the ticks `planLinux` chose to
// author it. The rule those cases need already exists and is already argued: ADR
// 0045 says a reservation withholds order and one repository slot, never a
// vector, and no demand that could take the head's vector whole may be admitted
// into it. Applying that same predicate here is ordering only — no veto changes,
// nothing is charged against the head, and work that fits `free - head` is
// admitted exactly as before.
//
// The function is deliberately platform-agnostic. `candidates` is the queue a
// pass is about to plan and `foreign` is the queue of the other platform; both
// directions were broken, and a rule that named one platform would have to be
// written twice and forgotten once.
//
// Two bounds keep it from becoming a platform preference. The foreign head must
// be AGED, because within a pass it is the fairness age that turns waiting into
// precedence. And a candidate the head does NOT outrank is never filtered — it is
// entitled to go first, and the head is the one that must wait.
func besideAgedForeignHead(in Input, candidates, foreign []domain.Demand) []domain.Demand {
	// Under macOS-exclusive admission the platform question is settled by
	// configuration: Linux is not admitted at all, so a Linux queue withholds
	// nothing and reading it here would starve the macOS work the flag exists to
	// prioritise.
	if in.Config.MacOSExclusive || len(candidates) == 0 || len(foreign) == 0 {
		return candidates
	}
	foreignHead := priorityOrder(in, foreign)[0]
	profile, ok := in.Config.Profiles[foreignHead.Profile]
	if !ok || !demandAged(in.Now, in.Config.FairnessAge, foreignHead) {
		return candidates
	}
	head := &domain.Reservation{Demand: foreignHead.Key, Profile: foreignHead.Profile,
		Resources: profile.Resources, Since: foreignHead.CreatedAt}
	// The head is aged by the check above, so it is judged against the envelope
	// aged work is judged against everywhere else. Using `linuxFree` here would
	// shrink the remainder by the advisory CPU-idle clamp the head does not pay,
	// and refuse coexisting work on capacity the head was never denied.
	remainder, remainderExists := linuxFreeAged(in).Sub(profile.Resources)
	rank := priorityRank(in)
	headRank, headRanked := rank[foreignHead.Key]
	beside := make([]domain.Demand, 0, len(candidates))
	for _, demand := range candidates {
		demandRank, ranked := rank[demand.Key]
		if headRanked && ranked && demandRank > headRank &&
			jumpsTheReservedHead(in.Config, head, remainder, remainderExists, demand) {
			continue
		}
		beside = append(beside, demand)
	}
	return beside
}

// foreignQueue is the other platform's still-unserved queue for this tick: every
// normalized demand of that platform that no live instance incarnates and that
// this plan has not already admitted.
//
// It is derived here rather than threaded through every signature on purpose.
// The rule below was first applied at each call site that planned one platform
// beside the other, and the wide gate sweep answered that within the hour: five
// call sites were found by hand and two more (`appendMacSpawns` behind a capped
// macOS head, and its `planLinuxHandoff` backfill) were not. `planLinux` and
// `appendMacSpawns` are the two funnels every spawn in this package passes
// through, so a rule applied at both cannot be forgotten by a pass added later.
func foreignQueue(in Input, plan Plan, platform domain.Platform) []domain.Demand {
	// A demand an instance already incarnates is served, not waiting. This term
	// is what makes the rule correct in the remainder passes: they call the
	// funnels with a FRESH sub-plan whose operation list is empty, and hand them
	// an Input whose instances include this tick's own planned spawns
	// (mixedRemainderInput). Reading only `plan.Operations` there would leave the
	// pass withholding capacity for a head the same tick had just admitted.
	served := make(map[domain.DemandKey]bool, len(in.Instances.Value))
	for _, instance := range in.Instances.Value {
		if instance.IncarnatesDemand() {
			served[instance.Demand] = true
		}
	}
	var queue []domain.Demand
	for _, demand := range normalizedDemands(in) {
		if demand.Platform == platform && !served[demand.Key] {
			queue = append(queue, demand)
		}
	}
	return demandsAwaitingAdmission(queue, plan.Operations)
}

// priorityRank is each demand's position in the single order ADR 0037 gives the
// whole queue, both platforms together. It is what makes the bound above an
// ORDERING rule rather than a platform preference: a Linux demand that outranks
// the macOS head is never filtered, because it is entitled to go first and the
// head is the one that must wait.
//
// It is derived from `normalizedDemands` rather than from the caller's slices,
// and that is not a detail. `priorityOrder`'s aged band is a STABLE sort by tier
// alone -- age order is inherited from the order the caller already had, which
// `normalizedDemands` establishes once per tick. Ranking a re-assembled slice
// would therefore rank by whichever platform the caller happened to append
// first, and did: the incident test read the two-hour macOS head as junior to
// the eighty-minute Linux demand purely because the Linux slice was passed
// first.
func priorityRank(in Input) map[domain.DemandKey]int {
	ordered := priorityOrder(in, normalizedDemands(in))
	rank := make(map[domain.DemandKey]int, len(ordered))
	for position, demand := range ordered {
		rank[demand.Key] = position
	}
	return rank
}

// mixedRemainderInput gates and prepares a second, complementary admission pass.
// It returns ok=false unless mixed admission is safe this tick: the flag is on,
// the plan is ready, and no drain is in flight. Refusing to run while a drain is
// pending is what preserves every platform switch and handoff — a mac->linux or
// linux->mac profile switch (or a bounded handoff drain) must complete without a
// new admission refilling the platform being drained. When ok, the returned
// Input treats this tick's planned spawns as live occupancy, so the second pass
// plans strictly inside the residual envelope and combined consumption can never
// exceed the shared capacity, Host.Available, or the node's slot count.
func mixedRemainderInput(in Input, plan Plan) (Input, bool) {
	if !in.Config.MixedPlatformAdmission || plan.Status != PlanReady || containsDrain(plan.Operations) {
		return in, false
	}
	augmented := in
	augmented.Instances = domain.Fresh(appendPlannedSpawns(in.Instances.Value, in.Config, plan.Operations), in.Instances.ObservedAt)
	return augmented, true
}

// demandsAwaitingAdmission drops the demands this plan already spawns.
//
// mixedRemainderInput teaches a complementary pass what the first pass COST —
// appendPlannedSpawns models the planned spawns as live occupancy — but never
// which demands it already claimed, and both passes receive the same queue. A
// demand admitted by a bounded handoff backfill and then again by the remainder
// pass yields two operations with one content address and two instance intents
// with one instance name. reconcile.Controller.Commit translates both and the
// durable layer refuses the second INSERT with a UNIQUE violation, which the
// tick reports as plan_commit_failed. Because the plan is a pure function of its
// inputs, every later tick rebuilds the same collision: the scheduler wedges
// until the demand or the instance disappears (incident 2026-08-02, ADR 0027).
//
// Filtering here rather than deduplicating the finished plan keeps the second
// pass's own budget honest: a demand the first pass claimed must not be counted
// again against slots, repo caps, or the residual envelope.
func demandsAwaitingAdmission(demands []domain.Demand, operations []Operation) []domain.Demand {
	spawned := make(map[domain.DemandKey]bool, len(operations))
	for _, operation := range operations {
		if operation.Kind == OperationSpawn {
			spawned[operation.Demand] = true
		}
	}
	if len(spawned) == 0 {
		return demands
	}
	result := make([]domain.Demand, 0, len(demands))
	for _, demand := range demands {
		if !spawned[demand.Key] {
			result = append(result, demand)
		}
	}
	return result
}

// reservedRemainderDemands drops the demands a complementary pass must not
// admit while a reservation is held, whatever the envelope says.
//
// One rule remains here, and it binds only while the head LENDS its vector: the
// arithmetic that used to keep an equal-or-larger peer out is gone in that case,
// so ADR 0017's no-jump rule takes its place explicitly. Nothing that could take
// the head's vector whole may bid for the part of it that is lent, and work that
// still fits BESIDE the head is untouched, because it cannot delay the head at
// all.
//
// The reserved head's REPOSITORY slot is no longer decided here, and that is
// issue #255's second defect. ADR 0030 states the slot as a COUNT -- "admitting
// up to `slack` demands from that repository leaves the head's slot free by
// construction" -- but this function turned the count into an ASSIGNMENT: it
// ranked the head's repository by priority and handed the spare slots to the top
// `slack` demands before anything asked whether those demands could be admitted
// at all. A `builder` (6 CPU) that won the slot in a 4-core residual it cannot
// fit then used none of it, and the tier-13 `maestro` that fit those four cores
// exactly had already been dropped from the candidate list -- so the vector went
// to a tier-10 demand of ANOTHER repository. That is the aged-FIFO inversion
// ADR 0030 was written to end, reintroduced by the guard itself for the second
// time, and it is the fourth appearance of this seam's one bug: a candidate that
// cannot be admitted must end its own turn, never consume a budget or a pass.
//
// The count is now charged where admissions happen. chargeReservedHead models
// the head's slot as occupancy, and appendMacSpawns already reads exactly that
// occupancy against exactly that cap -- and SKIPS a capped repository rather than
// pre-allocating it. The bound is identical by construction (`cap - occupied - 1`
// admissions either way) and it can no longer be spent by a demand that will not
// use it.
//
// The reservation is Linux-authored and singular, so the head's own demand is
// never in a macOS candidate list; what is charged is what the head holds, never
// what it can spare.
func reservedRemainderDemands(in Input, plan Plan, demands []domain.Demand) []domain.Demand {
	reservation := plan.Next.Reservation
	if reservation == nil {
		return demands
	}
	remainder, remainderExists := linuxFreeAged(in).Sub(reservation.Resources)
	kept := make([]domain.Demand, 0, len(demands))
	for _, demand := range demands {
		if !jumpsTheReservedHead(in.Config, reservation, remainder, remainderExists, demand) {
			kept = append(kept, demand)
		}
	}
	return kept
}

// chargeReservedHead models a held reservation as occupancy for a complementary
// admission pass, exactly as appendPlannedSpawns models this tick's spawns. The
// pass then plans inside free - reservation and can never take a vector the
// reserved head is waiting for.
//
// When the reserved vector does not fit the free envelope AT ALL, nothing is
// charged and the pass plans inside the full residual. That is ADR 0017's rule,
// extended from safeBackfill to the second admission pass: such a head is
// blocked by live instances holding what it needs, so it cannot start until they
// release no matter what this pass admits — it is NOT waiting on the pass to
// stop. The reservation contract is then preserved by ordering, not by idleness:
// the head is re-checked first on every later tick, so it wins the first vector
// large enough for it.
//
// A head its own REPOSITORY CAP holds out lends its VECTOR too, by the same rule
// and for the same reason (ADR 0038): freeing the vector cannot admit such a
// head, so withholding the vector protects nothing. What replaces that charge is
// not nothing — reservedRemainderDemands drops any candidate that could take the
// head's vector whole, which is ADR 0017's no-jump construction stated rather
// than inherited.
//
// The head's REPOSITORY SLOT is charged either way, and the asymmetry is the
// point (ADR 0030, and issue #255's second defect). The two capacities are held
// out on different clocks: the vector is what the head cannot use NOW, and a
// head blocked on it is waiting for live instances to release whatever this pass
// admits — but the slot is what it will need THEN, and an admission that takes it
// keeps it taken past the release. So lending the vector is free and lending the
// slot is not, and only the vector is ever lent.
//
// Charging the slot HERE rather than pre-selecting who may bid for it is what
// makes ADR 0030's `slack` a budget again: appendMacSpawns reads this occupancy
// against the same cap every other pass reads and SKIPS a capped repository, so a
// candidate that cannot be admitted consumes nothing. The bound is unchanged —
// `cap - occupied - 1` admissions from the head's repository, either way.
//
// Feasibility is judged against the starvation-guard envelope, the same one
// planLinux judges the head in, because only an aged head ever holds a
// reservation. Judging a head as fitting is the fail-safe answer here: it
// withholds the head's vector.
func chargeReservedHead(in Input, reservation *domain.Reservation) Input {
	if reservation == nil {
		return in
	}
	profile := in.Config.Profiles[reservation.Profile]
	charged := append([]domain.Instance(nil), in.Instances.Value...)
	charged = append(charged, domain.Instance{
		ID: reservedChargePrefix + reservation.Demand.String(), Repo: reservation.Demand.Repo, Demand: reservation.Demand,
		Platform: profile.Platform, Profile: reservation.Profile, Route: profile.Route,
		State: domain.InstancePlanned, Power: domain.InstancePowerRunning,
	})
	in.Instances = domain.Fresh(charged, in.Instances.ObservedAt)
	return in
}

// fillLinuxRemainder admits Linux work in the envelope left after the macOS head
// has planned. It never drains and never latches, so it is safe to run beside a
// live macOS cohort or a freshly planned macOS spawn. The Linux allocator owns
// the reservation and DRR cursor, so the second pass adopts them.
func fillLinuxRemainder(in Input, plan Plan, linux, macos []domain.Demand) Plan {
	linux = demandsAwaitingAdmission(linux, plan.Operations)
	if len(linux) == 0 {
		return plan
	}
	augmented, ok := mixedRemainderInput(in, plan)
	if !ok {
		return plan
	}
	sub := planLinux(augmented, Plan{Status: PlanReady, Next: plan.Next}, linux)
	plan.Operations = append(plan.Operations, sub.Operations...)
	plan.Next.Reservation = sub.Next.Reservation
	// The sub-pass owns the reservation, so it owns the diagnosis of why it is
	// held. Carrying one without the other would publish a reservation nothing
	// can explain.
	plan.ReservationAxis = sub.ReservationAxis
	plan.Next.DRRCursor = sub.Next.DRRCursor
	return plan
}

// fillMacRemainder admits a compatible macOS profile in the envelope left after
// the Linux head has planned, turning "N Linux" into "N Linux AND a macOS
// cohort" within MaxActive and the single-cohort invariant. remainderMacProfile
// names which profile that is: the live cohort under the single-cohort rule, and
// otherwise the highest-priority queued profile that still has room.
// appendMacSpawns performs no drains, so no macOS profile switch can be started
// as a side effect of a Linux tick; the Linux head keeps ownership of the DRR
// fairness cursor.
//
// A held Linux reservation constrains this pass instead of cancelling it. The
// reserved head's whole vector is withheld (chargeReservedHead) and its
// repository may be bid for only up to the cap slack the head does not need
// (reservedRemainderDemands), so nothing admitted here can delay it; when that
// vector does not fit the free envelope at all the head is not waiting on this
// pass, and ADR 0029 admits inside the full residual rather than stranding it.
// Returning early on any reservation at all is what starved a maestro that fit
// the four free cores exactly for over an hour on 2026-08-02, behind an xl head
// that could not have used them.
func fillMacRemainder(in Input, plan Plan, macos, linux []domain.Demand) Plan {
	macos = reservedRemainderDemands(in, plan, demandsAwaitingAdmission(macos, plan.Operations))
	if len(macos) == 0 {
		return plan
	}
	augmented, ok := mixedRemainderInput(in, plan)
	if !ok {
		return plan
	}
	augmented = chargeReservedHead(augmented, plan.Next.Reservation)
	target, admissible := remainderMacProfile(augmented, macos)
	if !admissible {
		return plan
	}
	profileDemands := demandsForProfile(macos, target)
	if len(profileDemands) == 0 {
		return plan
	}
	savedCursor := plan.Next.DRRCursor
	sub := appendMacSpawns(augmented, Plan{Status: PlanReady, Next: plan.Next}, profileDemands, nil)
	plan.Operations = append(plan.Operations, sub.Operations...)
	plan.Next.DRRCursor = savedCursor
	return plan
}

// remainderMacProfile names the macOS profile a remainder pass may admit, or
// reports that none may.
//
// Under the single-cohort rule the answer is the live cohort and nothing else:
// profile identity is the veto there, so a queue of any other profile is
// inadmissible however much room the Linux head left over.
//
// With `mixedProfileCohorts` the veto is the ENVELOPE, not identity — ADR 0024
// states that as "growth loses only the identity veto" — and that is exactly
// what this pass had wrong. It read the live cohort as the target whatever the
// queue held, so a `builder` sitting at its own `maxActive` of one answered
// "cannot grow" and the whole pass returned, with a queued `maestro` that fit the
// free cores exactly and a configuration that explicitly permits the two to
// coexist. ADR 0024 gave `planMacOS` coexistence-first admission and left the
// complementary remainder pass on the old rule; that is the same asymmetry
// between a first and a second admission pass that ADR 0029 repaired for the
// reservation veto, and it wedged the fleet in issue #208, seed 210: twelve
// consecutive ticks admitting nothing while four idle cores held an aged maestro.
//
// The target is therefore the highest-priority queued demand this pass can
// actually admit, in the aged-FIFO order `priorityOrder` gives every other
// admission, and its profile. A candidate that cannot be admitted ends its own
// turn rather than the pass, which is how `appendMacSpawns` already treats an
// exhausted repository cap.
//
// "Cannot be admitted" is every veto `appendMacSpawns` will apply, read against
// the same inputs it reads — profile `maxActive`, the aged-or-throttled
// envelope for that demand, and the repository cap over live instances plus this
// tick's planned spawns. Naming the target on `maxActive` alone was the third
// instance of this seam's one bug: a `builder` (6 CPU / 12288 MB) with no
// sibling live has `maxActive` room in a four-core residual it cannot fit, so it
// won the target, was refused on the envelope, and the pass returned having
// never offered the queued `maestro` that fit those four cores exactly. That
// stalled the production Mac mini on 2026-08-09 at ~18:10Z with a quarter of the
// machine idle behind a held reservation every other condition had released.
//
// Skipping such a candidate does not invert aged FIFO, because a demand the
// residual cannot hold is not waiting on this pass at all: it is waiting on the
// live instances holding what it needs, which is ADR 0017's rule and the same
// reason a reserved head that does not fit lends its vector.
func remainderMacProfile(in Input, macos []domain.Demand) (domain.ProfileID, bool) {
	if !in.Config.MixedProfileCohorts {
		if active, live := activeMacProfile(in.Instances.Value); live {
			return active, macProfileCanGrow(in, active)
		}
	}
	free, agedFree := linuxFree(in), linuxFreeAged(in)
	counts := activeRepoCounts(in.Instances.Value)
	for _, demand := range priorityOrder(in, macos) {
		if !macProfileCanGrow(in, demand.Profile) {
			continue
		}
		if !demandEnvelope(in, demand, free, agedFree).CanFit(in.Config.Profiles[demand.Profile].Resources) {
			continue
		}
		if counts[demand.Key.Repo] >= repoCapLimit(in.Config.RepoCaps, demand.Key.Repo) {
			continue
		}
		return demand.Profile, true
	}
	return "", false
}

// demandEnvelope names the envelope a macOS demand is judged against. A demand
// past the fairness age is judged against the starvation-guard envelope, which
// lifts only the advisory CPU-idle clamp; young demands keep the throttled one.
// Both consume from both, so a young spawn this tick cannot double-spend
// capacity an aged spawn already took.
func demandEnvelope(in Input, demand domain.Demand, free, agedFree domain.Resources) domain.Resources {
	if demandAged(in.Now, in.Config.FairnessAge, demand) {
		return agedFree
	}
	return free
}

// appendPlannedSpawns models this tick's planned spawn operations as live,
// resource-consuming instances so a complementary admission pass sees the same
// reduced envelope the executor will. Planned+running matches the initial state
// the reconcile controller commits, and is exactly how ConsumesHostResources,
// activeRepoCounts, and the macOS MaxActive accounting read occupancy.
func appendPlannedSpawns(instances []domain.Instance, config Config, operations []Operation) []domain.Instance {
	result := append([]domain.Instance(nil), instances...)
	for _, operation := range operations {
		if operation.Kind != OperationSpawn {
			continue
		}
		profile := config.Profiles[operation.Profile]
		result = append(result, domain.Instance{
			ID: "planned-" + operation.ID, Repo: operation.Demand.Repo, Demand: operation.Demand,
			Platform: profile.Platform, Profile: profile.ID, Route: profile.Route, Resources: profile.Resources,
			State: domain.InstancePlanned, Power: domain.InstancePowerRunning,
		})
	}
	return result
}

func containsDrain(operations []Operation) bool {
	for _, operation := range operations {
		if operation.Kind == OperationDrain {
			return true
		}
	}
	return false
}

func demandsExcludingProfile(demands []domain.Demand, profile domain.ProfileID) []domain.Demand {
	var result []domain.Demand
	for _, demand := range demands {
		if demand.Profile != profile {
			result = append(result, demand)
		}
	}
	return result
}

func planMacWithCoexistence(in Input, plan Plan, linuxDemands, macDemands []domain.Demand) Plan {
	attempted := planMacOS(in, plan, macDemands)
	if containsSpawn(attempted.Operations) {
		attempted.Next.MacHandoff = nil
		return attempted
	}
	// An existing macOS profile switch has to complete before Linux capacity
	// can be considered for the target profile.
	if len(attempted.Operations) > len(plan.Operations) || !macProfileCanGrow(in, chosenMacProfile(in, macDemands)) {
		return attempted
	}
	return planMacHandoff(in, attempted, linuxDemands, macDemands)
}

func macProfileCanGrow(in Input, target domain.ProfileID) bool {
	profile := in.Config.Profiles[target]
	active := 0
	for _, instance := range in.Instances.Value {
		if !instance.ConsumesHostResources() || instance.Platform != domain.PlatformMacOS {
			continue
		}
		if instance.Profile != target {
			// A live foreign profile vetoes growth only under the single-cohort
			// rule. With mixed cohorts the veto is the envelope, not identity.
			if !in.Config.MixedProfileCohorts {
				return false
			}
			continue
		}
		active++
	}
	return active < macProfileLimit(profile)
}

func macHandoffFor(prior *MacHandoff, demand domain.Demand, now time.Time) MacHandoff {
	if prior != nil && prior.Demand == demand.Key && prior.Profile == demand.Profile {
		return *prior
	}
	return MacHandoff{Demand: demand.Key, Profile: demand.Profile, Since: now}
}

func retainedMacHandoff(prior *MacHandoff, demands []domain.Demand) *MacHandoff {
	if prior == nil {
		return nil
	}
	for _, demand := range demands {
		if demand.Key == prior.Demand && demand.Profile == prior.Profile {
			copy := *prior
			return &copy
		}
	}
	return nil
}

func stableMacHandoffOrder(prior *MacHandoff, demands []domain.Demand) []domain.Demand {
	if prior == nil {
		return demands
	}
	for index, demand := range demands {
		if demand.Key != prior.Demand || demand.Profile != prior.Profile || index == 0 {
			continue
		}
		ordered := append([]domain.Demand(nil), demand)
		ordered = append(ordered, demands[:index]...)
		ordered = append(ordered, demands[index+1:]...)
		return ordered
	}
	return demands
}

// boundedDrainBackfill uses residual Linux capacity while an already-running
// Linux job prevents a selected macOS handoff. Only one aged job from the
// smallest configured Linux tier may start, so fresh or heavyweight work
// cannot form an unbounded stream ahead of macOS. Mac spawning remains
// impossible until a later tick observes zero live Linux instances.
func boundedDrainBackfill(in Input, demands []domain.Demand) []Operation {
	ceiling, ok := smallestLinuxResources(in.Config.Profiles)
	if !ok {
		return nil
	}
	eligible := make([]domain.Demand, 0, len(demands))
	for _, demand := range demands {
		profile := in.Config.Profiles[demand.Profile]
		aged := in.Config.FairnessAge > 0 && !demand.CreatedAt.IsZero() && in.Now.Sub(demand.CreatedAt) >= in.Config.FairnessAge
		controlPlane := in.Config.RepoSchedulingClasses[demand.Key.Repo] == domain.SchedulingControlPlane
		if (aged || controlPlane) && profile.Platform == domain.PlatformLinux && profile.Resources == ceiling {
			eligible = append(eligible, demand)
		}
	}
	if len(eligible) == 0 {
		return nil
	}
	free := linuxFree(in)
	free.Slots = min(free.Slots, 1)
	selected := exactSelect(in.Now, priorityOrder(in, eligible), free, activeRepoCounts(in.Instances.Value), in.Config)
	if len(selected) == 0 {
		return nil
	}
	return []Operation{spawnOperation(selected[0], nil)}
}

func smallestLinuxResources(profiles map[domain.ProfileID]domain.Profile) (domain.Resources, bool) {
	var smallest domain.Profile
	found := false
	for _, profile := range profiles {
		if profile.Platform != domain.PlatformLinux || (found && !profileLess(profile, smallest)) {
			continue
		}
		smallest = profile
		found = true
	}
	return smallest.Resources, found
}

func profileLess(a, b domain.Profile) bool {
	if a.Resources.CPU != b.Resources.CPU {
		return a.Resources.CPU < b.Resources.CPU
	}
	if a.Resources.MemoryMB != b.Resources.MemoryMB {
		return a.Resources.MemoryMB < b.Resources.MemoryMB
	}
	if a.Resources.Slots != b.Resources.Slots {
		return a.Resources.Slots < b.Resources.Slots
	}
	return a.ID < b.ID
}

func planLinuxHandoff(in Input, plan Plan, demands, macDemands []domain.Demand) Plan {
	handoff := linuxHandoffFor(in.Prior.LinuxHandoff, priorityOrder(in, demands)[0], in.Now)
	plan.Next.LinuxHandoff = &handoff
	var drains []Operation
	allIdle := true
	filtered := append([]domain.Instance(nil), in.Instances.Value...)
	for _, instance := range sortedInstances(in.Instances.Value) {
		if instance.Platform != domain.PlatformMacOS || !instance.ConsumesHostResources() {
			continue
		}
		if instance.State != domain.InstanceOnlineIdle {
			allIdle = false
			continue
		}
		drains = append(drains, drainOperation(instance))
		filtered = removeInstance(filtered, instance.ID)
	}
	plan.Operations = append(plan.Operations, drains...)
	if !allIdle {
		if !handoff.BackfillAdmitted {
			if profile, ok := activeMacProfile(in.Instances.Value); ok {
				// planLinux ran first and may have reserved a vector for the aged
				// Linux head this wave is meant to unblock. A bounded wave is still
				// a second admission pass, so ADR 0029 binds it too: withhold the
				// reserved head's vector, and bid for its repository only up to the
				// cap slack that leaves the head's own slot free.
				lending := chargeReservedHead(in, plan.Next.Reservation)
				candidates := reservedRemainderDemands(in, plan, demandsForProfile(macDemands, profile))
				before := len(plan.Operations)
				plan = appendMacSpawns(lending, plan, candidates, nil)
				if containsSpawn(plan.Operations[before:]) {
					handoff.BackfillAdmitted = true
					plan.Next.LinuxHandoff = &handoff
				}
			}
		}
		return plan
	}
	plan.Next.LinuxHandoff = nil
	nextInput := in
	nextInput.Instances = domain.Fresh(filtered, in.Instances.ObservedAt)
	next := planLinux(nextInput, Plan{Status: plan.Status, Next: plan.Next}, demands)
	dependencies := operationIDs(drains)
	for _, operation := range next.Operations {
		operation.DependsOn = append([]string(nil), dependencies...)
		operation.ID = stableID("op", operation)
		plan.Operations = append(plan.Operations, operation)
	}
	plan.Next = next.Next
	return plan
}

func planLinuxWithCoexistence(in Input, plan Plan, demands, macDemands []domain.Demand) Plan {
	remaining := consumeCompatibleIdle(demands, in.Instances.Value)
	attempted := planLinux(in, plan, demands)
	if len(remaining) == 0 || containsSpawn(attempted.Operations) {
		attempted.Next.LinuxHandoff = nil
		return attempted
	}
	return planLinuxHandoff(in, attempted, demands, macDemands)
}

func linuxHandoffFor(prior *LinuxHandoff, demand domain.Demand, now time.Time) LinuxHandoff {
	if prior != nil && prior.Demand == demand.Key {
		return *prior
	}
	return LinuxHandoff{Demand: demand.Key, Since: now}
}

func activeMacProfile(instances []domain.Instance) (domain.ProfileID, bool) {
	var selected domain.ProfileID
	for _, instance := range instances {
		if !instance.ConsumesHostResources() || instance.Platform != domain.PlatformMacOS {
			continue
		}
		if selected != "" && selected != instance.Profile {
			return "", false
		}
		selected = instance.Profile
	}
	return selected, selected != ""
}

func containsSpawn(operations []Operation) bool {
	for _, operation := range operations {
		if operation.Kind == OperationSpawn {
			return true
		}
	}
	return false
}

func removeInstance(instances []domain.Instance, id string) []domain.Instance {
	result := make([]domain.Instance, 0, len(instances))
	for _, instance := range instances {
		if instance.ID != id {
			result = append(result, instance)
		}
	}
	return result
}

func planMacOS(in Input, plan Plan, demands []domain.Demand) Plan {
	profile := chosenMacProfile(in, demands)
	// Coexistence first: when profiles may mix and the chosen profile fits
	// beside the live foreign cohort, spawn without draining anything. The
	// envelope inside appendMacSpawns already charges every live instance
	// against the physical bound, so a spawn here can never overcommit. Only
	// when nothing fits does the drain-and-switch fallback below run, exactly
	// as it always has -- and it still never touches a busy instance.
	if in.Config.MixedProfileCohorts {
		attempted := appendMacSpawns(in, plan, demandsForProfile(demands, profile), nil)
		if containsSpawn(attempted.Operations[len(plan.Operations):]) {
			return attempted
		}
	}
	var drains []Operation
	allSwitchable := true
	filtered := append([]domain.Instance(nil), in.Instances.Value...)
	for _, instance := range sortedInstances(in.Instances.Value) {
		if instance.Platform != domain.PlatformMacOS || !instance.ConsumesHostResources() || instance.Profile == profile {
			continue
		}
		if instance.State != domain.InstanceOnlineIdle {
			allSwitchable = false
			continue
		}
		drains = append(drains, drainOperation(instance))
		filtered = removeInstance(filtered, instance.ID)
	}
	plan.Operations = append(plan.Operations, drains...)
	if allSwitchable {
		nextInput := in
		nextInput.Instances = domain.Fresh(filtered, in.Instances.ObservedAt)
		plan = appendMacSpawns(nextInput, plan, demandsForProfile(demands, profile), operationIDs(drains))
	}
	return plan
}

func chosenMacProfile(in Input, demands []domain.Demand) domain.ProfileID {
	return priorityOrder(in, demands)[0].Profile
}

func demandsForProfile(demands []domain.Demand, profile domain.ProfileID) []domain.Demand {
	var result []domain.Demand
	for _, demand := range demands {
		if demand.Profile == profile {
			result = append(result, demand)
		}
	}
	return result
}

func appendMacSpawns(in Input, plan Plan, demands []domain.Demand, dependencies []string) Plan {
	if len(demands) == 0 {
		return plan
	}
	demands = besideAgedForeignHead(in, demands, foreignQueue(in, plan, domain.PlatformLinux))
	if len(demands) == 0 {
		return plan
	}
	profile := in.Config.Profiles[demands[0].Profile]
	limit := macProfileLimit(profile)
	active := 0
	free := linuxFree(in)
	for _, instance := range in.Instances.Value {
		if instance.ConsumesHostResources() && instance.Platform == domain.PlatformMacOS && instance.Profile == profile.ID {
			active++
		}
	}
	available := limit - active
	if available <= 0 {
		return plan
	}
	agedFree := linuxFreeAged(in)
	// The repository cap is a platform-wide bound (ADR 0012), and ADR 0030's
	// reserved-slack arithmetic depends on it being one: activeRepoCounts charges
	// a macOS instance to its repository exactly like a Linux one, so a cap this
	// pass ignored would be a cap the Linux head could not rely on. Occupancy is
	// the same one every other pass reads -- live instances plus whatever this
	// plan already admits.
	counts := activeRepoCounts(appendPlannedSpawns(in.Instances.Value, in.Config, plan.Operations))
	ordered := priorityOrder(in, demands)
	selected := make([]domain.Demand, 0, available)
	for _, demand := range ordered {
		if len(selected) >= available {
			break
		}
		if !demandEnvelope(in, demand, free, agedFree).CanFit(profile.Resources) {
			break
		}
		// A capped repository is skipped, never a stop: every candidate here shares
		// one profile vector, so an exhausted envelope ends the pass but an
		// exhausted cap only ends that repository's turn. The next repository's
		// work takes the vector, which is what exactSelect already does for Linux.
		if counts[demand.Key.Repo] >= repoCapLimit(in.Config.RepoCaps, demand.Key.Repo) {
			continue
		}
		counts[demand.Key.Repo]++
		agedFree, _ = agedFree.Sub(profile.Resources)
		if remaining, ok := free.Sub(profile.Resources); ok {
			free = remaining
		} else {
			free = domain.Resources{}
		}
		selected = append(selected, demand)
	}
	for _, demand := range selected {
		plan.Operations = append(plan.Operations, spawnOperation(demand, dependencies))
	}
	if len(selected) > 0 {
		plan.Next.DRRCursor = selected[len(selected)-1].Key.Repo
	}
	return plan
}

func macProfileLimit(profile domain.Profile) int {
	limit := profile.MaxActive
	if limit <= 0 {
		limit = 1
	}
	return limit
}

func sortedInstances(instances []domain.Instance) []domain.Instance {
	result := append([]domain.Instance(nil), instances...)
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func spawnOperation(demand domain.Demand, dependencies []string) Operation {
	operation := Operation{Kind: OperationSpawn, Demand: demand.Key, Profile: demand.Profile, Route: demand.Route, DependsOn: append([]string(nil), dependencies...),
		HelpsSet: demand.HelpsSet, OwnSet: demand.OwnSet}
	operation.ID = stableID("op", operation)
	return operation
}

func drainOperation(instance domain.Instance) Operation {
	operation := Operation{Kind: OperationDrain, Instance: instance.ID, Profile: instance.Profile, Route: instance.Route}
	operation.ID = stableID("op", operation)
	return operation
}

func operationIDs(operations []Operation) []string {
	result := make([]string, 0, len(operations))
	for _, operation := range operations {
		result = append(result, operation.ID)
	}
	return result
}

func finish(plan Plan) Plan {
	if len(plan.Operations) == 0 {
		plan.Operations = nil
	}
	plan.ID = stableID("plan", struct {
		Status     PlanStatus
		Operations []Operation
		Next       State
	}{plan.Status, plan.Operations, plan.Next})
	return plan
}

func stableID(prefix string, value any) string {
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return prefix + "-" + hex.EncodeToString(sum[:12])
}
