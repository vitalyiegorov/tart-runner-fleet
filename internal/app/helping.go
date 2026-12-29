package app

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

const (
	// helpAfter is how long a job waits before an equal node starts a guest for it.
	// It lies above the start target of 75 s, so a node that is only starting its
	// own guest is left alone.
	helpAfter = 90 * time.Second
	// helpAgainAfter is how long a node leaves a job alone after it started a guest
	// for it. A runner that dies with the job keeps it for as long (ADR 0115).
	helpAgainAfter = 5 * time.Minute
	// helpReadTimeout bounds the reads of one survey, which share the REST loop.
	helpReadTimeout = 15 * time.Second
)

// Helping finds the jobs that wait at equal sets of other nodes and starts guests
// for them (ADR 0115). Survey runs beside the tick and is the only part that asks
// GitHub; the tick plans on what it left here. Nothing of it is durable: a restart
// surveys again.
type Helping struct {
	// Admitting reports that the node admits work and that its last refusal is over.
	Admitting func() bool

	mu     sync.Mutex
	scopes map[string]helpSurvey
	// started is when this node last started a guest for a job in a set.
	started map[helpTarget]time.Time
}

type helpTarget struct {
	job domain.DemandKey
	set int64
}

// helpCandidate is a job that may wait in the set of another node that its demand
// names, and the set of this node that would run it.
type helpCandidate struct {
	demand domain.Demand
	own    Binding
}

func (c helpCandidate) target() helpTarget { return helpTarget{c.demand.Key, c.demand.HelpsSet} }

type helpSurvey struct {
	until      time.Time
	candidates []helpCandidate
	// waiting is how many jobs waited in each set when its counters were read.
	waiting map[int64]int
}

// HelpInput is what one survey of a scope reads.
type HelpInput struct {
	// Bindings are this node's sets in the scope, and Sets every set that the last
	// audit listed there.
	Bindings []Binding
	Sets     []ScaleSetAssignment
	Jobs     GitHubQueueSnapshot
	// Until is when the survey is too old to start anything.
	Until      time.Time
	Statistics func(context.Context, int) (githubscaleset.ScaleSetStatistics, error)
}

// Survey replaces what is known about a scope. It asks for the counters of a peer
// set only while a job that this node could run is old enough. A set whose counters
// could not be read gets no help, and the error says so.
func (h *Helping) Survey(ctx context.Context, coordinator DemandCoordinator, scope string, in HelpInput) error {
	candidates, err := coordinator.helpCandidates(ctx, in)
	ctx, cancel := context.WithTimeout(ctx, helpReadTimeout)
	defer cancel()
	waiting := map[int64]int{}
	for _, candidate := range candidates {
		set := candidate.demand.HelpsSet
		if _, read := waiting[set]; read {
			continue
		}
		counters, readErr := in.Statistics(ctx, int(set))
		if readErr != nil {
			counters, err = githubscaleset.ScaleSetStatistics{}, errors.Join(err, readErr)
		}
		waiting[set] = counters.AssignedJobs - counters.RunningJobs
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.scopes == nil {
		h.scopes = map[string]helpSurvey{}
	}
	h.scopes[scope] = helpSurvey{until: in.Until, candidates: candidates, waiting: waiting}
	return err
}

// helpCandidates pairs every job that has waited long enough, and that no set of
// this node holds, with every peer of the set that would run it here. REST does not
// say which set holds the job; the counters say whether a peer holds any.
func (c DemandCoordinator) helpCandidates(ctx context.Context, in HelpInput) ([]helpCandidate, error) {
	held, peers := map[string]bool{}, map[int64][]int64{}
	for _, binding := range in.Bindings {
		vouched, err := c.vouchedJobs(ctx, binding)
		if err != nil {
			return nil, err
		}
		maps.Copy(held, vouched)
		peers[binding.ScaleSetID] = peerSets(in, binding.ScaleSetID)
	}
	now := c.now()
	var candidates []helpCandidate
	for _, job := range in.Jobs.QueuedJobs() {
		owner, name := job.Repository.Owner, job.Repository.Name
		namesSet := func(set ScaleSetAssignment) bool { return containsFold(job.Labels, set.Name) }
		if job.Status != "queued" || !job.QueueTimeExact || now.Sub(job.CreatedAt) < helpAfter ||
			held[restCorrelationKey(owner, name, job.RunID, job.Name)] || held[restJobKey(job.ID)] ||
			slices.ContainsFunc(in.Sets, namesSet) {
			continue
		}
		matched, err := matchingBindings(in.Bindings, job)
		if err != nil {
			return nil, err
		}
		for _, own := range matched {
			for _, peer := range peers[own.ScaleSetID] {
				candidates = append(candidates, helpCandidate{own: *own, demand: domain.Demand{
					Key:       domain.DemandKey{Repo: owner + "/" + name, RunID: job.RunID, Attempt: max(1, job.RunAttempt), JobID: job.ID},
					CreatedAt: job.CreatedAt, Profile: own.Profile.ID, Route: own.Profile.Route, Platform: own.Profile.Platform,
					RunStatus: domain.RunQueued, HelpsSet: peer, OwnSet: own.ScaleSetID,
				}})
			}
		}
	}
	return candidates, nil
}

// peerSets returns the sets of other nodes whose labels equal those of one of this
// node's sets, as GitHub lists both.
func peerSets(in HelpInput, own int64) []int64 {
	at := slices.IndexFunc(in.Sets, func(set ScaleSetAssignment) bool { return set.ID == own && set.Fresh })
	if at < 0 {
		return nil
	}
	labels := sharedLabels(in.Sets[at])
	var peers []int64
	for _, set := range in.Sets {
		served := func(binding Binding) bool { return binding.ScaleSetID == set.ID }
		if set.Fresh && len(labels) > 0 && slices.Equal(labels, sharedLabels(set)) && !slices.ContainsFunc(in.Bindings, served) {
			peers = append(peers, set.ID)
		}
	}
	return peers
}

// sharedLabels is what a set advertises without its own name, which is a label too.
func sharedLabels(set ScaleSetAssignment) []string {
	var labels []string
	for _, label := range set.Labels {
		if !strings.EqualFold(label, set.Name) {
			labels = append(labels, strings.ToLower(label))
		}
	}
	slices.Sort(labels)
	return slices.Compact(labels)
}

// plan returns a plan that starts one guest for another node, and its job, in place
// of a first plan that is empty. Without one it returns the first plan and no job.
// An own job that waits and is still young ends the search. An older one is protected
// by the reservation, backfill and handoff rules, which judge the candidate here as
// the newest demand.
func (h *Helping) plan(in scheduler.Input, first scheduler.Plan, waiting []domain.Demand, withdrawn func(Binding) bool) (scheduler.Plan, []domain.Demand) {
	young := func(own domain.Demand) bool { return in.Now.Sub(own.CreatedAt) < in.Config.FairnessAge }
	if h == nil || len(first.Operations) > 0 || slices.ContainsFunc(waiting, young) || !h.Admitting() {
		return first, nil
	}
	// Of a candidate only the profile and the repository decide whether it fits.
	type shape struct {
		profile domain.ProfileID
		repo    string
	}
	refused := map[shape]bool{}
	for _, candidate := range h.due(in.Now, in.Instances.Value) {
		demand := candidate.demand
		kind := shape{demand.Profile, demand.Key.Repo}
		if refused[kind] || (withdrawn != nil && withdrawn(candidate.own)) {
			continue
		}
		demand.CreatedAt = in.Now
		with := in
		with.Demands.Value = append(slices.Clone(in.Demands.Value), demand)
		plan := scheduler.PlanTick(with)
		if len(plan.Operations) == 1 && plan.Operations[0].HelpsSet == demand.HelpsSet {
			return plan, []domain.Demand{demand}
		}
		refused[kind] = true
	}
	return first, nil
}

// due returns the candidates, oldest first, whose set still has more jobs waiting
// than this node has guests waiting for one there.
func (h *Helping) due(now time.Time, instances []domain.Instance) []helpCandidate {
	h.mu.Lock()
	defer h.mu.Unlock()
	maps.DeleteFunc(h.started, func(_ helpTarget, at time.Time) bool { return now.Sub(at) >= helpAgainAfter })
	coming := map[int64]int{}
	for _, guest := range instances {
		switch {
		case guest.HelpsSet == 0 || guest.State == domain.InstanceFailed || guest.State.TearingDown():
		case guest.State == domain.InstanceRunning:
			// GitHub chose which job of the set it runs. If this one still waits, the
			// guest got another.
			delete(h.started, helpTarget{guest.Demand, guest.HelpsSet})
		default:
			coming[guest.HelpsSet]++
		}
	}
	var due []helpCandidate
	for _, survey := range h.scopes {
		for _, candidate := range survey.candidates {
			set := candidate.demand.HelpsSet
			_, recent := h.started[candidate.target()]
			if now.Before(survey.until) && survey.waiting[set] > coming[set] && !recent {
				due = append(due, candidate)
			}
		}
	}
	slices.SortFunc(due, func(a, b helpCandidate) int {
		return cmp.Or(a.demand.CreatedAt.Compare(b.demand.CreatedAt), cmp.Compare(a.demand.Key.JobID, b.demand.Key.JobID),
			cmp.Compare(a.demand.HelpsSet, b.demand.HelpsSet), cmp.Compare(a.demand.OwnSet, b.demand.OwnSet))
	})
	return due
}

// observeStart keeps the job from getting another guest here for a while.
func (h *Helping) observeStart(now time.Time, demand domain.Demand) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started == nil {
		h.started = map[helpTarget]time.Time{}
	}
	h.started[helpTarget{demand.Key, demand.HelpsSet}] = now
}
