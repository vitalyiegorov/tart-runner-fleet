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
	// Connected reports that the session of an own set is open. It lends the
	// connection that registers and removes the runner of a helping guest.
	Connected func(Binding) bool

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
	Until time.Time
	// ScaleSet reads a set with its counters.
	ScaleSet func(context.Context, int) (githubscaleset.ScaleSetSummary, error)
}

// Survey replaces what is known about a scope. It reads a peer set, and the own set it
// equals, only while a job that this node could run is old enough. A peer that could not
// be read gets no help, and the error says so. Nor does one that is no equal any more,
// or has another name than the audit listed.
func (h *Helping) Survey(ctx context.Context, coordinator DemandCoordinator, scope string, in HelpInput) error {
	candidates, err := coordinator.helpCandidates(ctx, in)
	ctx, cancel := context.WithTimeout(ctx, helpReadTimeout)
	defer cancel()
	reads := map[int64]githubscaleset.ScaleSetSummary{}
	read := func(set int64) githubscaleset.ScaleSetSummary {
		if _, done := reads[set]; !done {
			summary, readErr := in.ScaleSet(ctx, int(set))
			if readErr != nil {
				summary, err = githubscaleset.ScaleSetSummary{}, errors.Join(err, readErr)
			}
			reads[set] = summary
		}
		return reads[set]
	}
	waiting := map[int64]int{}
	for _, candidate := range candidates {
		own, peer := read(candidate.demand.OwnSet), read(candidate.demand.HelpsSet)
		listed := func(set ScaleSetAssignment) bool { return set.ID == candidate.demand.HelpsSet && set.Name == peer.Name }
		if peer.Statistics != nil && slices.ContainsFunc(in.Sets, listed) && peer.RunnerGroupID == own.RunnerGroupID &&
			slices.Equal(sharedLabels(own.Name, own.Labels), sharedLabels(peer.Name, peer.Labels)) {
			waiting[candidate.demand.HelpsSet] = peer.Statistics.AssignedJobs - peer.Statistics.RunningJobs
		}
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
	peers, jobs := map[int64][]int64{}, in.Jobs.QueuedJobs()
	for _, binding := range in.Bindings {
		if sets := peerSets(in, jobs, binding.ScaleSetID); len(sets) > 0 {
			peers[binding.ScaleSetID] = sets
		}
	}
	if len(peers) == 0 {
		return nil, nil
	}
	held := map[int64]map[string]bool{}
	for _, binding := range in.Bindings {
		vouched, err := c.vouchedJobs(ctx, binding)
		if err != nil {
			return nil, err
		}
		held[binding.durableKey()] = vouched
	}
	now := c.now()
	var candidates []helpCandidate
	for _, job := range jobs {
		owner, name := job.Repository.Owner, job.Repository.Name
		named := func(set ScaleSetAssignment) bool { return containsFold(job.Labels, set.Name) }
		if job.Status != "queued" || !job.QueueTimeExact || now.Sub(job.CreatedAt) < helpAfter || slices.ContainsFunc(in.Sets, named) {
			continue
		}
		matched, err := matchingBindings(in.Bindings, job)
		if err != nil {
			return nil, err
		}
		// By the name, only the sets that could hold it can tell: jobs of one run may share it.
		holds := func(own *Binding) bool {
			vouched := held[own.durableKey()]
			return vouched[restCorrelationKey(owner, name, job.RunID, job.Name)] || vouched[restJobKey(job.ID)]
		}
		if slices.ContainsFunc(matched, holds) {
			continue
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
// node's sets, as GitHub lists both. A set that a queued job asks for by name is
// none: GitHub could hand that very job to the helper, and it wants the other node.
func peerSets(in HelpInput, jobs []githubscaleset.WorkflowJob, own int64) []int64 {
	at := slices.IndexFunc(in.Sets, func(set ScaleSetAssignment) bool { return set.ID == own && set.Fresh })
	if at < 0 {
		return nil
	}
	labels := sharedLabels(in.Sets[at].Name, in.Sets[at].Labels)
	var peers []int64
	for _, set := range in.Sets {
		served := func(binding Binding) bool { return binding.ScaleSetID == set.ID }
		namedBy := func(job githubscaleset.WorkflowJob) bool { return containsFold(job.Labels, set.Name) }
		if set.Fresh && len(labels) > 0 && slices.Equal(labels, sharedLabels(set.Name, set.Labels)) &&
			!slices.ContainsFunc(in.Bindings, served) && !slices.ContainsFunc(jobs, namedBy) {
			peers = append(peers, set.ID)
		}
	}
	return peers
}

// sharedLabels is what a set advertises without its own name, which is a label too.
func sharedLabels(name string, labels []string) []string {
	var shared []string
	for _, label := range labels {
		if !strings.EqualFold(label, name) {
			shared = append(shared, strings.ToLower(label))
		}
	}
	slices.Sort(shared)
	return slices.Compact(shared)
}

// plan returns a plan that starts one guest for another node, and its job, in place
// of a first plan that is empty. Without one it returns the first plan and no job.
// While an own job waits for room nothing is started, or the jobs of other nodes could
// take that room again and again. One that would fit and only waits for its repository's
// cap does not count, and once it is old the planner keeps its room from any job as large.
func (h *Helping) plan(in scheduler.Input, first scheduler.Plan, waiting []domain.Demand) (scheduler.Plan, []domain.Demand) {
	waitsForRoom := func(own domain.Demand) bool {
		alone := in
		alone.Demands.Value = nil
		room, known := scheduler.ProfileHeadroom(alone, own.Profile)
		return !known || room < 1 || !scheduler.AtRepositoryCap(in, own.Key.Repo)
	}
	if h == nil || first.Status != scheduler.PlanReady {
		return first, nil
	}
	due := h.due(in.Now, in.Instances.Value) // on every tick, because it also learns from the guests
	if len(first.Operations) > 0 || slices.ContainsFunc(waiting, waitsForRoom) || !h.Admitting() {
		return first, nil
	}
	// Of a candidate only the profile and the repository decide whether it fits.
	type shape struct {
		profile domain.ProfileID
		repo    string
	}
	refused := map[shape]bool{}
	for _, candidate := range due {
		demand := candidate.demand
		kind := shape{demand.Profile, demand.Key.Repo}
		if refused[kind] || !h.Connected(candidate.own) {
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
	var coming []domain.Instance
	for _, guest := range instances {
		target := helpTarget{guest.Demand, guest.HelpsSet}
		switch {
		case guest.HelpsSet == 0 || guest.State == domain.InstanceFailed || guest.State.TearingDown():
		case guest.State == domain.InstanceRunning:
			// GitHub chose which job of the set it runs. If this one still waits, the
			// guest got another. A later guest for the job keeps its own five minutes.
			if !h.started[target].After(guest.OccupiedSince) {
				delete(h.started, target)
			}
		default:
			coming = append(coming, guest)
		}
	}
	var due []helpCandidate
	for _, survey := range h.scopes {
		if !now.Before(survey.until) {
			continue
		}
		for _, candidate := range survey.candidates {
			target := helpTarget{candidate.demand.Key, candidate.demand.HelpsSet}
			_, recent := h.started[target]
			// Two scopes may number their sets alike, and a repository is in one of them.
			expected := 0
			for _, guest := range coming {
				if guest.HelpsSet == target.set && candidate.own.accepts(guest.Repo) {
					expected++
				}
			}
			if survey.waiting[target.set] > expected && !recent {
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
