package simulation_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

// helpingFleet is several whole nodes with equal labels behind one GitHub that
// behaves as measured on 2026-12-29 (ADR 0115): a job never leaves its set, any
// runner registered there takes it within seconds, a runner with a job cannot be
// removed, and one that died with a job keeps it for five minutes.
type helpingFleet struct {
	*multiNodeFleet
	random *rand.Rand
	// deaths is the chance, one in so many, that a helping runner dies as it takes a
	// job. Zero is never.
	deaths int
	// spent are the runners that took a job or were removed: each runs one job.
	spent  map[string]bool
	dead   map[*simJob]int
	helped int
	died   int
	// lastHelp is when a node last started a guest for a job in a set, unless that
	// guest got a job, and waiting since when each job has been in GitHub's queue.
	lastHelp map[string]time.Time
	waiting  map[*simJob]time.Time
}

func newHelpingFleet(t *testing.T, configs []worldConfig, ticks int, seed uint64) *helpingFleet {
	f := &helpingFleet{multiNodeFleet: newMultiNodeFleet(t, configs, ticks, false), random: rand.New(rand.NewPCG(seed, 535)),
		spent: map[string]bool{}, dead: map[*simJob]int{}, lastHelp: map[string]time.Time{}, waiting: map[*simJob]time.Time{}}
	var all []*world
	for index, node := range f.nodes {
		w := node.world
		w.nextRunID += int64(index) * 100_000 // GitHub numbers runs and requests once
		w.nextReq += int64(index) * 100_000
		all = append(all, w)
	}
	for _, w := range all {
		w.github = all
		w.engine.Help = &app.Helping{Admitting: w.advertisement.Admitting, Connected: func(app.Binding) bool { return true }}
		w.engine.EndHelpers = lifecycle.HelpingGuests{Store: w.store, Control: f, Report: func(component, reason string) {
			t.Fatalf("%s reported %s", component, reason)
		}}.End
	}
	return f
}

// Deregister is GitHub's answer to "remove this runner".
func (f *helpingFleet) Deregister(_ context.Context, guest operations.Instance) error {
	if f.nodes[0].world.runnerExecuting(guest.ID) {
		return scaleset.JobStillRunningError
	}
	f.spent[guest.ID] = true
	return nil
}

// setOf finds the node and the binding index of a scale set.
func (f *helpingFleet) setOf(id int64) (*world, int) {
	for _, node := range f.nodes {
		for index, binding := range node.world.cfg.Bindings {
			if binding.ScaleSetID == id {
				return node.world, index
			}
		}
	}
	return nil, -1
}

func (f *helpingFleet) queuedIn(id int64) []*simJob {
	w, index := f.setOf(id)
	var queued []*simJob
	for _, job := range w.jobs {
		if job.binding == index && job.status == jobQueued {
			queued = append(queued, job)
		}
	}
	return queued
}

// queueAt gives a job to a node's set although it has no room.
func (f *helpingFleet) queueAt(node int, repo string, profile domain.ProfileID) *simJob {
	w := f.nodes[node].world
	binding := slices.IndexFunc(w.cfg.Bindings, func(b app.Binding) bool { return b.Profile.ID == profile && slices.Contains(b.Targets, repo) })
	owner, name := splitRepo(repo)
	w.nextRunID++
	return w.queueJob(&simJob{runID: w.nextRunID, attempt: 1, repo: repo, owner: owner, name: name, binding: binding, event: "push"})
}

// broker gives the helping runners that are online the jobs that wait in their sets,
// and takes back the jobs of runners that died.
func (f *helpingFleet) broker(tick int, now time.Time) {
	for job, died := range f.dead {
		if tick-died >= takeBackTicks {
			delete(f.dead, job)
			job.handedToDead, job.takenFrom, job.runner, job.status = false, job.runner, "", jobQueued
			job.announced = map[operations.DemandEventKind]bool{}
		}
	}
	for _, job := range f.nodes[0].world.allJobs() {
		if job.status != jobQueued {
			delete(f.waiting, job)
		} else if f.waiting[job].IsZero() {
			f.waiting[job] = now
		}
	}
	for _, node := range f.nodes {
		guests, _ := node.world.store.LiveInstances(node.world.ctx)
		for _, guest := range guests {
			if guest.HelpsSet == 0 || guest.State != operations.StateAssigned || f.spent[guest.ID] {
				continue
			}
			queued := f.queuedIn(guest.HelpsSet)
			if len(queued) == 0 {
				continue
			}
			job := queued[f.random.IntN(len(queued))]
			f.spent[guest.ID] = true
			f.helped++
			job.runner, job.status, job.startedAt, job.remaining = guest.ID, jobRunning, now, simJobTicks+job.extraTicks
			if f.deaths > 0 && f.random.IntN(f.deaths) == 0 {
				job.status, job.startedAt, job.handedToDead = jobAcquired, time.Time{}, true
				f.dead[job] = tick
				f.died++
				owner, _ := f.setOf(guest.HelpsSet)
				owner.stalledRunner[guest.ID] = true
			}
		}
	}
}

// survey is the REST loop of one node: every queued job and every set of the scope.
func (f *helpingFleet) survey(t *testing.T, w *world) {
	scopes := map[string][]app.Binding{}
	for _, binding := range w.cfg.Bindings {
		scopes[binding.Scope] = append(scopes[binding.Scope], binding)
	}
	for scope, bindings := range scopes {
		snapshot := &simSnapshot{at: w.now}
		var sets []app.ScaleSetAssignment
		for _, node := range f.nodes {
			for index, binding := range node.world.cfg.Bindings {
				if binding.Scope != scope {
					continue
				}
				name := fmt.Sprintf("%s-%d", node.name, binding.ScaleSetID)
				sets = append(sets, app.ScaleSetAssignment{Scope: scope, ID: binding.ScaleSetID, Name: name, Fresh: true,
					ObservedAt: w.now, Labels: append(slices.Clone(binding.ScaleSetLabels), name)})
				for _, job := range node.world.jobs {
					if job.binding == index && (job.status == jobQueued || job.handedToDead) {
						snapshot.jobs = append(snapshot.jobs, githubscaleset.WorkflowJob{ID: job.requestID, RunID: job.runID, Name: job.displayName,
							Repository: githubscaleset.Repository{Owner: job.owner, Name: job.name}, Status: "queued", RunAttempt: job.attempt,
							Labels: node.world.jobLabels(job), CreatedAt: job.queuedAt, QueueTimeExact: true})
					}
				}
			}
		}
		err := w.engine.Help.Survey(w.ctx, w.demand, scope, app.HelpInput{Bindings: bindings, Sets: sets, Jobs: simSnapshotView{snapshot},
			Until: w.now.Add(4 * simTick), ScaleSet: func(_ context.Context, id int) (githubscaleset.ScaleSetSummary, error) {
				owner, index := f.setOf(int64(id))
				_, assigned, running := owner.statisticsFor(index)
				listed := sets[slices.IndexFunc(sets, func(set app.ScaleSetAssignment) bool { return set.ID == int64(id) })]
				return githubscaleset.ScaleSetSummary{ID: id, Name: listed.Name, Labels: listed.Labels, Statistics: &githubscaleset.ScaleSetStatistics{
					AssignedJobs: assigned + len(f.queuedIn(int64(id))), RunningJobs: running}}, nil
			}})
		if err != nil {
			t.Fatalf("survey of %s: %v", scope, err)
		}
	}
}

func (f *helpingFleet) step(t *testing.T, tick int) {
	t.Helper()
	now := simEpoch.Add(time.Duration(tick) * simTick)
	f.broker(tick, now)
	for _, node := range f.nodes {
		w := node.world
		w.tick, w.now = tick, now
		if tick%simSnapshotEvery == 0 {
			f.survey(t, w)
		}
	}
	f.multiNodeFleet.step(t, tick)
	for _, node := range f.nodes {
		f.noFreeNodeBesideAWaitingJob(t, node)
	}
}

// noFreeNodeBesideAWaitingJob is the owner's goal as a property. A job that waited for
// 90 s, one refresh and two ticks has a guest coming, or no equal node could start one:
// each is busy with its own work, gated, full, or tried this job in the last 5 minutes.
func (f *helpingFleet) noFreeNodeBesideAWaitingJob(t *testing.T, node *sharedFleetNode) {
	t.Helper()
	w := node.world
	seen := w.observations[len(w.observations)-1]
	for _, operation := range seen.Plan.Operations {
		if operation.HelpsSet != 0 {
			f.lastHelp[fmt.Sprint(node.name, operation.HelpsSet, operation.Demand)] = w.now
		}
	}
	for _, guest := range seen.Instances {
		key := fmt.Sprint(node.name, guest.HelpsSet, guest.Demand)
		if guest.HelpsSet != 0 && guest.State == domain.InstanceRunning && !f.lastHelp[key].After(guest.OccupiedSince) {
			delete(f.lastHelp, key)
		}
	}
	in := scheduler.Input{Now: w.now, Config: w.cfg.Scheduler, Demands: domain.Fresh(seen.Demands, w.now),
		Instances: domain.Fresh(seen.Instances, w.now), Host: domain.Fresh(seen.Host, w.now)}
	alone := in
	alone.Demands.Value = nil
	waitsForRoom := func(own domain.DemandKey, profile domain.ProfileID) bool {
		served := func(guest domain.Instance) bool { return guest.IncarnatesDemand() && guest.Demand == own }
		room, known := scheduler.ProfileHeadroom(alone, profile)
		return (!known || room < 1 || !scheduler.AtRepositoryCap(in, own.Repo)) && !slices.ContainsFunc(seen.Instances, served)
	}
	for _, own := range seen.Demands {
		if waitsForRoom(own.Key, own.Profile) && slices.ContainsFunc(seen.Plan.Operations, func(operation scheduler.Operation) bool { return operation.HelpsSet != 0 }) {
			t.Fatalf("tick %d: %s helps while its own job %s waits for room", w.tick, node.name, own.Key)
		}
	}
	if !seen.HostUsable || !seen.InstancesUsable || !seen.Host.Pressure.AdmissionAllowed || !w.advertisement.Admitting() ||
		len(seen.Plan.Operations) > 0 {
		return
	}
	for _, own := range w.jobs {
		if own.status == jobQueued && waitsForRoom(w.keyOf(own), w.cfg.Bindings[own.binding].Profile.ID) {
			return
		}
	}
	for _, other := range f.nodes {
		if other == node {
			continue
		}
		for _, job := range other.world.jobs {
			set := other.world.cfg.Bindings[job.binding]
			const settled = (simSnapshotEvery + 2) * simTick
			if job.status != jobQueued || w.now.Sub(job.queuedAt) < 90*time.Second+settled || w.now.Sub(f.waiting[job]) < settled ||
				w.now.Sub(f.lastHelp[fmt.Sprint(node.name, set.ScaleSetID, w.keyOf(job))]) < 5*time.Minute {
				continue
			}
			coming, sameRepo := 0, 0
			for _, guest := range seen.Instances {
				if guest.HelpsSet == set.ScaleSetID && guest.State != domain.InstanceRunning && guest.State != domain.InstanceFailed && !guest.State.TearingDown() {
					coming++
				}
				if guest.Repo == job.repo && guest.Live() {
					sameRepo++
				}
			}
			fit, ok := scheduler.ProfileHeadroom(in, set.Profile.ID)
			if ok && fit > 0 && seen.Plan.Envelope.Free.CanFit(set.Profile.Resources) && coming < len(f.queuedIn(set.ScaleSetID)) && sameRepo < w.cfg.Scheduler.RepoCaps[job.repo] {
				t.Fatalf("tick %d: %s is free and could run job %d, which has waited %s at %s", w.tick, node.name, job.requestID, w.now.Sub(job.queuedAt), other.name)
			}
		}
	}
}

func (w *world) keyOf(job *simJob) domain.DemandKey {
	return domain.DemandKey{Repo: job.repo, RunID: job.runID, Attempt: job.attempt, JobID: job.requestID}
}

// Three jobs wait at a node whose slots are taken for 21 minutes, beside an idle equal
// node. Until #535 was built they waited for the first of those slots.
func TestIssue535AFreeNodeRunsTheJobsThatWaitAtAFullOne(t *testing.T) {
	t.Parallel()
	worst := map[bool]time.Duration{}
	for _, helps := range []bool{false, true} {
		full, free := multiScopeLinuxNode("full", 0, 12, 24_576, 4), multiScopeLinuxNode("free", 100, 16, 32_768, 6)
		fleet := newHelpingFleet(t, []worldConfig{full, free}, 160, 1)
		defer fleet.close()
		step := fleet.step
		if !helps {
			fleet.nodes[1].world.engine.Help = nil
			step = fleet.multiNodeFleet.step
		}
		step(t, 1)
		for index := range 4 {
			fleet.arriveOnNode(0, full.Repos[index%3], "medium", "push", 6*simJobTicks)
		}
		for tick := 2; tick <= 12; tick++ {
			step(t, tick)
		}
		var waiting []*simJob
		for index := range 3 {
			waiting = append(waiting, fleet.queueAt(0, full.Repos[index%3], "large"))
		}
		for tick := 13; tick <= 150; tick++ {
			step(t, tick)
		}
		for _, job := range waiting {
			if job.status != jobDone {
				t.Fatalf("helps=%t: job %d ended %s", helps, job.requestID, job.status)
			}
			worst[helps] = max(worst[helps], job.startedAt.Sub(job.queuedAt))
		}
	}
	t.Logf("longest wait: %s alone, %s with help", worst[false], worst[true])
	if worst[false] < 15*time.Minute || worst[true] > 7*time.Minute {
		t.Fatalf("longest wait: %s alone, %s with help", worst[false], worst[true])
	}
}

// A large job waits for a whole node while its repository runs one small job after the
// other, at its cap, and medium jobs pile up at an equal node. The free room beside the
// small job must not go to those again and again.
func TestHelpDoesNotPostponeALargeOwnJob(t *testing.T) {
	t.Parallel()
	waited := map[bool]time.Duration{}
	for _, helps := range []bool{false, true} {
		busy, full := multiScopeLinuxNode("busy", 0, 4, 16_384, 3), multiScopeLinuxNode("full", 100, 4, 16_384, 2)
		busy.Scheduler.RepoCaps["a/repo"], busy.PhysicalCPU = 1, 8 // four of them for the fleet
		fleet := newHelpingFleet(t, []worldConfig{busy, full}, 260, 1)
		defer fleet.close()
		step := fleet.step
		if !helps {
			fleet.nodes[0].world.engine.Help, fleet.nodes[1].world.engine.Help = nil, nil
			step = fleet.multiNodeFleet.step
		}
		step(t, 1)
		fleet.queueAt(0, "a/repo", "small")
		for range 2 {
			fleet.arriveOnNode(1, "b/repo", "medium", "push", 200)
		}
		for range 14 {
			fleet.queueAt(1, "b/repo", "medium")
		}
		var large *simJob
		for tick := 2; tick <= 240; tick++ {
			step(t, tick)
			switch {
			case tick == 6:
				large = fleet.queueAt(0, "a/repo", "large")
			case tick%13 == 1 && tick <= 160:
				fleet.queueAt(0, "a/repo", "small")
			}
		}
		if large.startedAt.IsZero() {
			t.Fatalf("helps=%t: the large job never started", helps)
		}
		waited[helps] = large.startedAt.Sub(large.queuedAt)
	}
	t.Logf("the large job waited %s alone, %s with help", waited[false], waited[true])
	if waited[true] > waited[false]+2*simJobTicks*simTick {
		t.Fatalf("help postponed the large own job from %s to %s", waited[false], waited[true])
	}
}

// Whatever arrives where, no node stays free beside a job it could run, every job
// ends, nobody keeps a guest, and no node loses a session over the help it gets. In
// half of the runs a runner sometimes dies with the job it was given.
func TestNoNodeStaysFreeBesideAWaitingJob(t *testing.T) {
	t.Parallel()
	const parts, seeds = 8, 2
	var helped, died atomic.Int64
	t.Cleanup(func() {
		if !t.Failed() && (helped.Load() < parts*seeds || died.Load() == 0) {
			t.Errorf("too little happened: %d jobs helped, %d runners died", helped.Load(), died.Load())
		}
	})
	for part := range uint64(parts) {
		t.Run(fmt.Sprint(part), func(t *testing.T) {
			t.Parallel()
			for seed := part * seeds; seed < (part+1)*seeds; seed++ {
				names, profiles := []string{"one", "two", "three"}, []domain.ProfileID{"small", "medium", "large"}
				var configs []worldConfig
				for index, name := range names {
					configs = append(configs, multiScopeLinuxNode(name, int64(index)*100, 8+4*index, 16_384+8_192*index, 3+index))
				}
				if seed%4 >= 2 { // Macs, which run macOS and Linux guests side by side
					names, profiles = names[:2], []domain.ProfileID{"maestro", "medium", "large"}
					configs = nil
					for index, name := range names {
						node := defaultWorld()
						node.Name, node.Repos, node.BrokerHonorsAdvertisedCapacity = name, []string{"a/repo", "b/repo", "c/repo"}, true
						configs = append(configs, node.withScopes(int64(index)*100, profiles...))
					}
				}
				if seed%8 >= 4 { // repositories that often reach their caps
					for _, config := range configs {
						config.Scheduler.RepoCaps["a/repo"], config.Scheduler.RepoCaps["b/repo"] = 1, 2
					}
				}
				fleet := newHelpingFleet(t, configs, 200, seed)
				fleet.deaths = int(seed%2) * 3
				for tick := 1; tick <= 200; tick++ {
					// Two bursts per run land on one node, whatever room it has.
					if tick <= 90 && fleet.random.IntN(4) == 0 {
						fleet.arriveOnNode(fleet.random.IntN(len(names)), configs[0].Repos[fleet.random.IntN(3)], profiles[fleet.random.IntN(3)], "push", fleet.random.IntN(4)*simJobTicks)
					}
					if tick == 20 || tick == 60 {
						for range 8 {
							fleet.queueAt(fleet.random.IntN(len(names)), configs[0].Repos[fleet.random.IntN(3)], profiles[fleet.random.IntN(3)])
						}
					}
					fleet.step(t, tick)
				}
				for _, node := range fleet.nodes {
					guests, err := node.world.store.LiveInstances(node.world.ctx)
					if err != nil || len(guests) > 0 || node.world.refusedBatches > 0 {
						t.Fatalf("seed %d: %s ended with guests %v, %v, and %d refused messages", seed, node.name, guests, err, node.world.refusedBatches)
					}
					for _, job := range node.world.jobs {
						if job.status != jobDone {
							t.Fatalf("seed %d: job %d of %s ended %s on %q", seed, job.requestID, node.name, job.status, job.runner)
						}
					}
				}
				helped.Add(int64(fleet.helped))
				died.Add(int64(fleet.died))
				fleet.close()
			}
		})
	}
}
