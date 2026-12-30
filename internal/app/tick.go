package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

type EngineStore interface {
	DemandStore
	reconcile.PlanStore
	ReseedSchedulerState(context.Context) error
}

type Inventory interface {
	Observe(context.Context) (domain.Observation[[]domain.Instance], domain.Observation[domain.Host])
}

type Engine struct {
	Store        EngineStore
	Demand       DemandCoordinator
	Inventory    Inventory
	Config       scheduler.Config
	Bindings     []Binding
	ControllerID string
	Mode         reconcile.Mode
	Now          func() time.Time
	// BindingWithdrawn reports whether the local session refuses job acquisition.
	BindingWithdrawn func(Binding) bool
	// Refusals is what this node's guests' logs say about their images. It is display
	// only: a job can write that log, so nothing here reaches a plan (ADR 0094).
	Refusals *RunnerRefusals
	// Images names the image generation each platform launches from, which scopes empty
	// exits so a rebuilt image owes nothing for its predecessor's (ADR 0094).
	Images map[domain.Platform]string
	// StallHold is this node's stalled-assignment hold (issue #558, ADR 0105). Every
	// tick folds its plan into it; the inventory's StallHold gate reads it back on
	// the next. A nil hold never holds.
	StallHold *domain.StallHold
	// EndHelpers drains the guests that finished helping another node (ADR 0115). Like
	// the drains of completed runners it runs only in a mode that runs executors.
	EndHelpers func(context.Context, time.Time) error
	// Help starts guests for jobs that wait at equal nodes (ADR 0115). Nil starts none.
	Help *Helping
}

type TickResult struct {
	At      time.Time
	Plan    scheduler.Plan
	Applied bool
	Demands []domain.Demand
	Queues  map[domain.ProfileID]QueueSummary
	// ScopeInstances reports the live instances this node holds per scale set,
	// which is the only form of that count a per-set judgement can use (ADR
	// 0056). It is nil when the inventory could not be observed.
	ScopeInstances []ScopeInstance
	// ScopeQueues reports the same demand without collapsing the scope. The
	// per-profile aggregate above cannot distinguish an idle scope from a busy one
	// sharing its profile, which is the question an incident actually asks.
	ScopeQueues []ScopeQueue
	Instances   []domain.Instance
	// InstancesUnread says the inventory could not be read this tick, so an empty
	// Instances is no evidence of an idle node (Rule 4).
	InstancesUnread bool
	HostMode        domain.HostMode
	Host            domain.Host
	// HostHealthy is a fresh host observation whose guardrails pass. Host above
	// is a value only, which cannot tell a healthy host from an unobserved one.
	HostHealthy bool
	// ExpiredOverdue counts queued demand this tick retired because GitHub's own
	// job-start bound had long passed (issue #315). It is carried so the daemon
	// can say so out loud: the rows leave the queue silently otherwise, and a
	// queue that shrinks without a visible cause is its own small mystery.
	ExpiredOverdue int64
	// CompletedDrains names the runners this tick drained because GitHub had
	// durably completed their own job and no drain existed (issue #442). The
	// message path drains them first in the normal case, so a name here is a
	// projection the message path lost, and the daemon says so.
	CompletedDrains []string
	// Helped is the job of another node that this tick started a guest for, if any.
	// It is no demand of this node, so no queue above counts it.
	Helped []domain.Demand
	// Headroom is, per scale set, what it holds and its share of what the node's
	// residual envelope can start (issues #388 and #397, ADR 0073). It is nil when
	// the envelope could not be computed, and a binding absent from it advertises
	// its configured capacity: unknown is never zero.
	Headroom []ScaleSetHeadroom
	// EmptyExitBackoffs names the queued demand whose instances keep exiting
	// without its job (issue #493). The demand stays in Queues and ScopeQueues,
	// and is absent from Demands only while its hold lasts.
	EmptyExitBackoffs []EmptyExitBackoff
	// ImageSignals is what an operator should read about this node's images. Display
	// only: nothing here reaches a plan (ADR 0094).
	ImageSignals []ImageSignal
	// RunnerRefusals is the latest advisory reading of each platform's guests (ADR 0094).
	RunnerRefusals map[domain.Platform]domain.RunnerRefusal
}

// commitFailureReason names why a commit failed. A non-ready plan never reached
// the durable write at all, so reporting it as a commit failure would send an
// operator to the database instead of to the inventory that produced the plan.
//
// Beyond that split the commit path itself reports four different incidents
// through one error value, and until now all four logged one token. A lost
// compare-and-set is routine and self-healing; a plan the durable layer refuses
// as malformed repeats forever and needs an operator; anything else is the
// store. Classify by the sentinel the durable layer already returns so the
// closed vocabulary keeps the promise its own doc comment makes.
func commitFailureReason(status scheduler.PlanStatus, err error) string {
	switch {
	case status != scheduler.PlanReady:
		return ReasonPlanInvalid
	case errors.Is(err, operations.ErrConflict):
		return ReasonPlanCommitContended
	case errors.Is(err, operations.ErrInvalid):
		return ReasonPlanCommitRejected
	default:
		return ReasonPlanCommitFailed
	}
}

// plannableDemands drops every queued demand a live, non-terminal instance
// already incarnates, or that is waiting out an empty-exit hold. It is the single
// seam where the scheduler's queue is assembled, so every admission path downstream
// inherits the rule instead of restating it (ADR 0027).
//
// GitHub keeps a job Available until a runner acquires it, and production
// acquires at the reachable -> registering edge, minutes after the spawn. For
// that whole boot window the demand is still durably JobAvailable and the
// statistics bound still admits it, so an unfiltered queue re-derives the
// byte-identical content-addressed spawn every tick. ApplyPlan refuses it on the
// instances primary key, and a refused plan is discarded WHOLE — so nothing else
// was admitted either, for as long as one VM took to boot.
//
// The lifecycle decides membership, not the state name: domain.Instance
// .IncarnatesDemand is false for a terminal incarnation, so a failed or reaped
// instance releases its demand back into this queue and an instance failure is
// still retried. Only what is still alive holds its demand's identity.
//
// Filtering the input rather than deduplicating the finished plan is the same
// choice ADR 0027 made for one tick's two passes: a demand already being served
// must not be counted against slots, repository caps, or the residual envelope
// either.
//
// A demand on an empty-exit hold (issue #493, ADR 0094) leaves by the same door
// and for the same reason: it must not be counted against anything while it costs
// nothing, so the slot, the reservation and the repository cap all go to whatever
// is next, and every other demand is untouched. Its queue summary is read from the
// unfiltered queue, so it stays visible.
func plannableDemands(queued []domain.Demand, withheld map[domain.DemandKey]bool) []domain.Demand {
	plannable := make([]domain.Demand, 0, len(queued))
	for _, demand := range queued {
		if withheld[demand.Key] {
			continue
		}
		plannable = append(plannable, demand)
	}
	return plannable
}

// trickle degrades a fail-closed binding by admitting a single demand while
// statistics are unavailable. plannable is age-sorted oldest-first and already
// carries no demand a live instance incarnates, so it returns the oldest one and
// lets the freshly spawned runner draw new broker statistics. An empty plannable
// queue admits nothing: there is no idle work to un-livelock.
func trickle(plannable []domain.Demand) []domain.Demand {
	if len(plannable) == 0 {
		return nil
	}
	return []domain.Demand{plannable[0]}
}

func (e Engine) Tick(ctx context.Context) (TickResult, error) {
	if e.Store == nil || e.Inventory == nil || e.ControllerID == "" || !e.Mode.Valid() {
		return TickResult{}, classifyTick(ReasonEngineInvalid, operations.ErrInvalid)
	}
	now := time.Now().UTC()
	if e.Now != nil {
		now = e.Now().UTC()
	}
	if now.IsZero() {
		return TickResult{}, classifyTick(ReasonEngineInvalid, operations.ErrInvalid)
	}
	priorRecord, err := e.Store.SchedulerState(ctx)
	if errors.Is(err, operations.ErrSchedulerStateMissing) {
		// Incident 2026-07-22: an operator DELETEd the seeded scheduler_state
		// singleton, and every tick then failed forever on the missing row.
		// Reseed the cold-start row once and retry the read so this tick recovers
		// instead of wedging the fleet. Version 0 with empty reservation/DRR is
		// safe optimization-state loss the scheduler rebuilds from durable demand;
		// authoritative instance and operation state is never resynthesized here.
		if repairErr := e.Store.ReseedSchedulerState(ctx); repairErr != nil {
			return TickResult{}, classifyTick(ReasonSchedulerStateReseedFailed, repairErr)
		}
		priorRecord, err = e.Store.SchedulerState(ctx)
	}
	if err != nil {
		return TickResult{}, classifyTick(ReasonSchedulerStateUnreadable, err)
	}
	var prior scheduler.State
	if len(priorRecord.Data) > 0 {
		if err := json.Unmarshal(priorRecord.Data, &prior); err != nil {
			return TickResult{}, classifyTick(ReasonSchedulerStateCorrupt, fmt.Errorf("decode scheduler state: %w", err))
		}
	}
	demands := make([]domain.Demand, 0)
	queues := make(map[domain.ProfileID]QueueSummary, len(e.Bindings))
	scopeQueues := make([]ScopeQueue, 0, len(e.Bindings))
	coordinator := e.Demand
	if coordinator.Store == nil {
		coordinator.Store = e.Store
	}
	if coordinator.Now == nil {
		coordinator.Now = func() time.Time { return now }
	}
	// Before the inventory is observed, so this tick already sees the drain: a
	// runner whose own job GitHub durably completed must not wait on a message
	// redelivery that never comes (issue #442). Only a mode that runs executors
	// enqueues one, so observe and shadow stay read-only here.
	var completedDrains []string
	if e.Mode == reconcile.Canary || e.Mode == reconcile.Authority {
		completedDrains, err = coordinator.DrainCompletedRunners(ctx, e.Bindings)
		if err != nil {
			return TickResult{}, classifyTick(ReasonDemandUnreadable, err)
		}
		if e.EndHelpers != nil {
			if err := e.EndHelpers(ctx, now); err != nil {
				return TickResult{}, classifyTick(ReasonPlanCommitFailed, err)
			}
		}
	}
	instances, host := e.Inventory.Observe(ctx)
	// Demand keys already owned by a live, non-terminal instance incarnation.
	// Every admission path is bounded by this one fact: a demand a live instance
	// already serves is not plannable work, whatever the broker still advertises
	// and whatever the statistics still bound.
	withheld := make(map[domain.DemandKey]bool, len(instances.Value))
	for _, instance := range instances.Value {
		if instance.IncarnatesDemand() {
			withheld[instance.Demand] = true
		}
	}
	readings := e.Refusals.Observe(instances.Value)
	// Before demand is read: a row GitHub has already failed must not spend one
	// more tick as plannable work or as queue-SLO age. This is the path that
	// needs neither a session nor a REST observer, so it works on the first
	// ticks after the outage that minted the rows (issue #315).
	expiredOverdue, err := coordinator.ExpireOverdueDemands(ctx, e.Bindings, now)
	if err != nil {
		return TickResult{}, classifyTick(ReasonDemandUnreadable, err)
	}
	// waiting is every plannable demand before the statistics trickle, and held
	// each binding's share of it: what scale-set advertisement charges the
	// residual for and floors each set at (issue #388).
	waiting := make([]domain.Demand, 0)
	held := make(map[int64]int, len(e.Bindings))
	undelivered := make(map[int64]int, len(e.Bindings))
	emptyExits, err := coordinator.EmptyExits(ctx, now)
	if err != nil {
		return TickResult{}, classifyTick(ReasonDemandUnreadable, err)
	}
	var backoffs []EmptyExitBackoff
	var allQueued []domain.Demand
	for _, binding := range e.Bindings {
		queued, err := coordinator.QueuedDemands(ctx, binding)
		allQueued = append(allQueued, queued...)
		for _, backoff := range emptyExitBackoffs(binding, queued, emptyExits, e.Images, now) {
			backoffs = append(backoffs, backoff)
			if domain.EmptyExitBackoff.Holds(domain.EmptyExits{Count: backoff.Exits, Last: backoff.LastAt}, now) {
				withheld[backoff.Demand] = true
			}
		}
		// One filter for every path: a demand whose VM is already cloning,
		// booting, registering, assigned, running, or tearing down is not
		// re-planned, and a terminal incarnation releases it again.
		schedulable := plannableDemands(queued, withheld)
		waiting = append(waiting, schedulable...)
		held[binding.durableKey()] += len(schedulable)
		if errors.Is(err, ErrDemandStatisticsUnavailable) {
			// Statistics refresh only with new broker messages, and a stalled
			// queue never sends any, so a fully fail-closed binding livelocks
			// itself: durable demand waits forever on statistics that need the
			// demand to run first. A durable JobAvailable demand is itself
			// evidence of capacity need, so trickle the oldest single demand
			// per tick — the spawned runner picks the job up, the broker
			// delivers fresh statistics, and the binding leaves degradation.
			// The queue stays fully visible to the SLO monitor either way.
			//
			// The plannable queue has already dropped every demand a live
			// instance incarnates, so this is the oldest genuinely unserved
			// demand and can never collide with a booting runner.
			schedulable = trickle(schedulable)
		} else if err != nil {
			return TickResult{}, classifyTick(ReasonDemandUnreadable, err)
		}
		// Durable demand stays visible during withdrawal. It can provision
		// again once its local session accepts work.
		if e.BindingWithdrawn == nil || !e.BindingWithdrawn(binding) {
			demands = append(demands, schedulable...)
		}
		summary, err := coordinator.QueueSummary(ctx, binding, queued)
		if err != nil {
			return TickResult{}, classifyTick(ReasonQueueSummaryUnreadable, err)
		}
		current := queues[binding.Profile.ID]
		current.Count += summary.Count
		if current.Oldest.IsZero() || (!summary.Oldest.IsZero() && summary.Oldest.Before(current.Oldest)) {
			current.Oldest = summary.Oldest
		}
		queues[binding.Profile.ID] = current
		undelivered[binding.durableKey()] += max(0, summary.Observed-summary.Delivered)
		scopeQueues = append(scopeQueues, ScopeQueue{Scope: binding.Scope, Profile: binding.Profile.ID,
			ScaleSetID: binding.ScaleSetID, Count: summary.Count, Oldest: summary.Oldest, Tiers: summary.Tiers,
			Delivered: summary.Delivered, Observed: summary.Observed, SharedLabels: binding.SharedLabels})
	}
	// Deterministic order so operators, JSON consumers, and replay fixtures never
	// depend on map or binding iteration order.
	sort.Slice(scopeQueues, func(i, j int) bool {
		if scopeQueues[i].Scope != scopeQueues[j].Scope {
			return scopeQueues[i].Scope < scopeQueues[j].Scope
		}
		if scopeQueues[i].Profile != scopeQueues[j].Profile {
			return scopeQueues[i].Profile < scopeQueues[j].Profile
		}
		return scopeQueues[i].ScaleSetID < scopeQueues[j].ScaleSetID
	})
	input := scheduler.Input{Now: now, Config: e.Config, Demands: domain.Fresh(demands, now), Instances: instances, Host: host, Prior: prior}
	plan, helped := e.Help.plan(input, scheduler.PlanTick(input), waiting)
	// The guest that helps is in no observation yet, so its room is charged here.
	input.Demands = domain.Fresh(append(waiting, helped...), now)
	headroom := coordinator.scaleSetHeadroom(ctx, e.Bindings, input, held, undelivered)
	applied, err := (reconcile.Controller{Store: e.Store, ControllerID: e.ControllerID, Mode: e.Mode, Profiles: e.Config.Profiles, Images: e.Images}).Commit(ctx, plan, "", now)
	if !applied {
		helped = nil
	}
	for _, demand := range helped {
		e.Help.observeStart(now, demand)
	}
	mode, _ := domain.DeriveHostMode(instances.Value)
	// A plan an observation blocked says nothing about stalls or running jobs (Rule 4).
	if plan.Status == scheduler.PlanReady {
		e.StallHold.Observe(stallHoldFacts(now, e.Config.AssignedTimeout, plan, instances.Value))
	}
	return TickResult{At: now, Plan: plan, Applied: applied, Demands: append([]domain.Demand(nil), demands...), Queues: queues, ScopeQueues: scopeQueues,
			ScopeInstances: ScaleSetInstances(e.Bindings, instances),
			Instances:      append([]domain.Instance(nil), instances.Value...), InstancesUnread: !instances.Usable(), HostMode: mode, Host: host.Value,
			HostHealthy:    hostHealthy(host),
			ExpiredOverdue: expiredOverdue, CompletedDrains: completedDrains, Helped: helped, Headroom: headroom,
			EmptyExitBackoffs: backoffs, RunnerRefusals: readings,
			ImageSignals: imageSignals(allQueued, emptyExits, readings, e.Images, now)},
		classifyTick(commitFailureReason(plan.Status, err), err)
}

// stallHoldFacts is what one tick's plan says about this node's guests starting
// jobs: the stalled-assignment reclaims it planned, named by the demand each
// instance was reserved for, and whether any instance is executing a job.
func stallHoldFacts(now time.Time, assignedTimeout time.Duration, plan scheduler.Plan, instances []domain.Instance) domain.StallHoldFacts {
	facts := domain.StallHoldFacts{At: now}
	byID := make(map[string]domain.Instance, len(instances))
	for _, instance := range instances {
		byID[instance.ID] = instance
		// Running alone is not a job: an aborted recovery drain restores Running to
		// a guest whose demand never started. Only a job read as started proves one
		// ran; an unpowered guest's job is never read and a failed read proves
		// nothing (council and CodeRabbit reviews of PR 560).
		if instance.State == domain.InstanceRunning && instance.JobStarted {
			facts.JobRunning = true
		}
	}
	for _, operation := range plan.Operations {
		if !operation.StalledAssignment {
			continue
		}
		// A spare guest waited for a job that another runner started, not in vain.
		if instance, known := byID[operation.Instance]; known && !instance.JobElsewhere {
			facts.Stalled = append(facts.Stalled, domain.StalledAssignment{Instance: operation.Instance,
				Demand: instance.Demand, Taken: instance.OccupiedSince, At: instance.AssignedSince.Add(assignedTimeout)})
		}
	}
	return facts
}
