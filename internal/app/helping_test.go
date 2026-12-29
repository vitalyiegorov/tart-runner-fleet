package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

var helpNow = time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)

// helpNode is a node with set 1, room for two guests and nothing to do. Set 7 is its
// equal at another node, and one job has waited there for two minutes.
type helpNode struct {
	store     *tickStore
	engine    Engine
	jobs      []githubscaleset.WorkflowJob
	sets      []ScaleSetAssignment
	counters  map[int]githubscaleset.ScaleSetStatistics
	read      []int
	peer      githubscaleset.ScaleSetSummary // set 7 when it is read
	readErr   error
	ownErr    error
	instances []domain.Instance
	now       time.Time
}

func waitingJob(id int64, waited time.Duration) githubscaleset.WorkflowJob {
	return githubscaleset.WorkflowJob{ID: id, RunID: 8, RunAttempt: 2, Name: "build", Status: "queued", QueueTimeExact: true,
		Repository: githubscaleset.Repository{Owner: "owner", Name: "repo"}, Labels: []string{"self-hosted", "tiered"}, CreatedAt: helpNow.Add(-waited)}
}

func newHelpNode() *helpNode {
	cfg := tickConfig()
	cfg.LinuxCapacity = domain.Resources{CPU: 4, MemoryMB: 8192, Slots: 2}
	cfg.RepoCaps["owner/repo"] = 2
	n := &helpNode{store: &tickStore{}, now: helpNow, jobs: []githubscaleset.WorkflowJob{waitingJob(70, 2*time.Minute)},
		counters: map[int]githubscaleset.ScaleSetStatistics{7: {AssignedJobs: 3, RunningJobs: 2}},
		sets: []ScaleSetAssignment{
			{Scope: "s", ID: 1, Name: "set-here", Labels: []string{"set-here", "tiered", "self-hosted"}, Fresh: true},
			{Scope: "s", ID: 7, Name: "set-there", Labels: []string{"Self-Hosted", "Set-There", "tiered", "tiered"}, Fresh: true},
			{Scope: "s", ID: 8, Name: "set-large", Labels: []string{"self-hosted", "tiered", "large"}, Fresh: true},
		}}
	n.peer = githubscaleset.ScaleSetSummary{ID: 7, Name: n.sets[1].Name, Labels: n.sets[1].Labels, RunnerGroupID: 3}
	n.store.statistics = operations.DemandStatistics{MessageID: 1, ObservedAt: helpNow}
	n.engine = Engine{Store: n.store, Config: cfg, ControllerID: "controller", Mode: reconcile.Authority,
		Bindings: []Binding{{ScaleSetID: 1, Scope: "s", ScaleSetLabels: []string{"self-hosted", "tiered", "set-here"}, Profile: cfg.Profiles["small"]}},
		Now:      func() time.Time { return n.now }, Help: &Helping{Admitting: func() bool { return true }, Connected: func(Binding) bool { return true }}}
	return n
}

func (n *helpNode) survey(t *testing.T) error {
	t.Helper()
	return n.engine.Help.Survey(context.Background(), DemandCoordinator{Store: n.store, Now: n.engine.Now}, "s", HelpInput{
		Bindings: n.engine.Bindings, Sets: n.sets, Jobs: fakeQueueSnapshot{at: n.now, jobs: n.jobs}, Until: n.now.Add(time.Minute),
		ScaleSet: func(ctx context.Context, id int) (githubscaleset.ScaleSetSummary, error) {
			if _, bounded := ctx.Deadline(); !bounded {
				t.Fatal("GitHub was asked without a deadline")
			}
			n.read = append(n.read, id)
			if id == 1 {
				return githubscaleset.ScaleSetSummary{ID: 1, Name: n.sets[0].Name, Labels: n.sets[0].Labels, RunnerGroupID: 3}, n.ownErr
			}
			counters := n.counters[id]
			n.peer.Statistics = &counters
			return n.peer, n.readErr
		}})
}

func (n *helpNode) tick(t *testing.T) TickResult {
	t.Helper()
	host := domain.Host{Available: n.engine.Config.LinuxCapacity, Pressure: domain.HostPressure{FreeDiskGB: 200, AdmissionAllowed: true}}
	n.engine.Inventory = fakeInventory{instances: domain.Fresh(n.instances, n.now), host: domain.Fresh(host, n.now)}
	result, err := n.engine.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (n *helpNode) guest(state domain.InstanceState, set, job int64) domain.Instance {
	return domain.Instance{ID: "guest", Repo: "owner/repo", HelpsSet: set, State: state, Platform: domain.PlatformLinux, Profile: "small",
		Route: "tiered", Resources: domain.Resources{CPU: 2, MemoryMB: 4096, Slots: 1}, Power: domain.InstancePowerRunning,
		Demand: domain.DemandKey{Repo: "owner/repo", RunID: 8, Attempt: 2, JobID: job}}
}

func TestAFreeNodeStartsAGuestForAJobThatWaitsAtAnEqualNode(t *testing.T) {
	node := newHelpNode()
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	result := node.tick(t)
	key := domain.DemandKey{Repo: "owner/repo", RunID: 8, Attempt: 2, JobID: 70}
	if len(result.Helped) != 1 || result.Helped[0].Key != key || result.Helped[0].HelpsSet != 7 || len(result.Demands) != 0 {
		t.Fatalf("helped %+v with own demand %v", result.Helped, result.Demands)
	}
	if plans := node.store.plans; len(plans) != 1 || len(plans[0].Instances) != 1 || plans[0].Instances[0].Instance.HelpsSet != 7 ||
		plans[0].Instances[0].Instance.Demand != key || plans[0].Instances[0].Instance.Profile != "small" {
		t.Fatalf("plans = %+v", plans)
	}
	// The guest is in no observation yet, and its room is no longer offered.
	if len(result.Headroom) != 1 || result.Headroom[0].Fit != 1 || result.Headroom[0].Held != 0 {
		t.Fatalf("headroom = %+v, want room for one more and nothing held", result.Headroom)
	}
	if again := node.tick(t); len(again.Helped) != 0 {
		t.Fatalf("a second guest for the same job: %+v", again.Helped)
	}
}

func TestWhenANodeHelps(t *testing.T) {
	ownJob := func(waited time.Duration) func(*helpNode) {
		return func(n *helpNode) {
			n.store.statistics.Available = 1
			n.store.records = []operations.DemandRecord{{Status: operations.DemandJobAvailable, RunnerRequestID: 10, Owner: "owner",
				Repository: "repo", WorkflowRunID: 9, DisplayName: "own", QueueTime: helpNow.Add(-waited)}}
		}
	}
	noRoom := func(n *helpNode) {
		n.instances = []domain.Instance{n.guest(domain.InstanceRunning, 0, 1), n.guest(domain.InstanceRunning, 0, 2)}
		n.instances[1].ID = "second"
	}
	and := func(changes ...func(*helpNode)) func(*helpNode) {
		return func(n *helpNode) {
			for _, change := range changes {
				change(n)
			}
		}
	}
	guest := func(state domain.InstanceState, set, job int64) func(*helpNode) {
		return func(n *helpNode) { n.instances = []domain.Instance{n.guest(state, set, job)} }
	}
	for name, test := range map[string]struct {
		change func(*helpNode)
		helps  bool
		asked  bool // GitHub was asked for the counters of set 7
	}{
		"a job waits at an equal node":          {change: func(*helpNode) {}, helps: true, asked: true},
		"it waited for less than 90 seconds":    {change: func(n *helpNode) { n.jobs[0] = waitingJob(70, 89*time.Second) }},
		"its age is only an upper bound":        {change: func(n *helpNode) { n.jobs[0].QueueTimeExact = false }},
		"it is no longer queued":                {change: func(n *helpNode) { n.jobs[0].Status = "in_progress" }},
		"it asks for labels nobody here serves": {change: func(n *helpNode) { n.jobs[0].Labels = []string{"self-hosted", "gpu"} }},
		"it names a set":                        {change: func(n *helpNode) { n.jobs[0].Labels = []string{"set-here"} }},
		"it waits in a set of this node": {change: func(n *helpNode) {
			n.store.records = []operations.DemandRecord{{Status: operations.DemandJobStarted, RunnerRequestID: 10, Owner: "Owner", Repository: "repo", WorkflowRunID: 8, DisplayName: "build"}}
		}},
		"this node's set was not listed lately": {change: func(n *helpNode) { n.sets[0].Fresh = false }},
		"the peer was not listed lately":        {change: func(n *helpNode) { n.sets[1].Fresh = false }},
		"no labels were listed":                 {change: func(n *helpNode) { n.sets[0].Labels, n.sets[1].Labels = nil, nil }},
		"the equal set is this node's own": {change: func(n *helpNode) {
			n.engine.Bindings = append(n.engine.Bindings, n.engine.Bindings[0])
			n.engine.Bindings[1].ScaleSetID = 7
		}},
		"the peer's jobs all run":            {change: func(n *helpNode) { n.counters[7] = githubscaleset.ScaleSetStatistics{AssignedJobs: 2, RunningJobs: 2} }, asked: true},
		"the counters cannot be read":        {change: func(n *helpNode) { n.readErr = errors.New("down") }, asked: true},
		"the last refusal is not over":       {change: func(n *helpNode) { n.engine.Help.Admitting = func() bool { return false } }, asked: true},
		"this node's session is not open":    {change: func(n *helpNode) { n.engine.Help.Connected = func(Binding) bool { return false } }, asked: true},
		"the peer's labels changed since":    {change: func(n *helpNode) { n.peer.Labels = []string{"self-hosted", "large"} }, asked: true},
		"the peer has another name by now":   {change: func(n *helpNode) { n.peer.Name = "set-moved" }, asked: true},
		"the peer serves other repositories": {change: func(n *helpNode) { n.peer.RunnerGroupID = 4 }, asked: true},
		"the own set cannot be read":         {change: func(n *helpNode) { n.ownErr = errors.New("down") }, asked: true},
		"another job wants that very node": {change: func(n *helpNode) {
			n.jobs = append(n.jobs, waitingJob(71, time.Second))
			n.jobs[1].Labels = []string{"Set-There"}
		}},
		"a guest helps that number in another scope": {change: and(guest(domain.InstanceBooting, 7, 71), func(n *helpNode) {
			n.instances[0].Repo, n.engine.Bindings[0].Targets = "owner/elsewhere", []string{"owner/repo"}
		}), helps: true, asked: true},
		"an own job is there to start": {change: ownJob(time.Minute), asked: true},
		"there is no room":             {change: noRoom, asked: true},
		"an own job waits only for its cap": {change: and(guest(domain.InstanceRunning, 0, 1), ownJob(time.Minute), func(n *helpNode) {
			n.engine.Config.RepoCaps = map[string]int{"owner/repo": 1, "owner/other": 1}
			n.jobs[0].Repository.Name = "other"
		}), helps: true, asked: true},
		"a guest for this job is on its way":     {change: guest(domain.InstanceBooting, 7, 70), asked: true},
		"a guest for the only job is on its way": {change: guest(domain.InstanceAssigned, 7, 71), asked: true},
		"a guest is coming for one of two jobs":  {change: and(guest(domain.InstanceBooting, 7, 70), func(n *helpNode) { n.counters[7] = githubscaleset.ScaleSetStatistics{AssignedJobs: 2} }), helps: true, asked: true},
		"a guest helps another set":              {change: guest(domain.InstanceAssigned, 9, 70), helps: true, asked: true},
		"a guest that helped there failed":       {change: guest(domain.InstanceFailed, 7, 71), helps: true, asked: true},
		"a guest started for it is ending":       {change: guest(domain.InstanceDraining, 7, 70), helps: true, asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			node := newHelpNode()
			test.change(node)
			if err := node.survey(t); (err != nil) != (node.readErr != nil || node.ownErr != nil) {
				t.Fatalf("Survey() = %v", err)
			}
			if result := node.tick(t); len(result.Helped) > 0 != test.helps {
				t.Fatalf("helped %+v, want %t", result.Helped, test.helps)
			}
			if slices.Contains(node.read, 7) != test.asked || slices.Contains(node.read, 8) {
				t.Fatalf("asked for the counters of %v", node.read)
			}
		})
	}
}

// The rules that protect an own old job judge the helped one too: no job as large may
// take the room that is kept for it.
func TestANodeKeepsTheRoomThatItsOwnOldJobReserved(t *testing.T) {
	node := newHelpNode()
	node.jobs[0] = waitingJob(70, 2*time.Hour) // older, and still the newest here
	node.store.statistics.Available = 1
	node.store.records = []operations.DemandRecord{{Status: operations.DemandJobAvailable, RunnerRequestID: 10, Owner: "owner",
		Repository: "capped", WorkflowRunID: 9, DisplayName: "own", QueueTime: helpNow.Add(-time.Hour)}}
	running := node.guest(domain.InstanceRunning, 0, 1)
	running.Repo, running.Demand.Repo = "owner/capped", "owner/capped" // an unlisted repository may run one job
	node.instances = []domain.Instance{running}
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	if result := node.tick(t); len(result.Helped) != 0 || result.Plan.Next.Reservation == nil {
		t.Fatalf("helped %+v with reservation %+v", result.Helped, result.Plan.Next.Reservation)
	}
}

// Two own guests run and a large own job needs the room of one of them and the room that
// is free. Smaller jobs of other nodes would take the free room again and again.
func TestNoHelpWhileAnOwnJobWaitsForRoom(t *testing.T) {
	node := newHelpNode()
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	cfg := node.engine.Config
	large := cfg.Profiles["small"]
	large.ID, large.Route, large.Resources = "large", "large", domain.Resources{CPU: 4, MemoryMB: 8192, Slots: 1}
	cfg.Profiles["large"] = large
	cfg.LinuxCapacity = domain.Resources{CPU: 6, MemoryMB: 12_288, Slots: 3}
	first, second := node.guest(domain.InstanceRunning, 0, 1), node.guest(domain.InstanceRunning, 0, 2)
	second.ID = "second"
	guests := []domain.Instance{first, second}
	for index := range guests {
		guests[index].Repo, guests[index].Demand.Repo = "owner/own", "owner/own"
	}
	own := domain.Demand{Key: domain.DemandKey{Repo: "owner/own", RunID: 9, Attempt: 1, JobID: 10}, CreatedAt: helpNow.Add(-time.Hour),
		Profile: "large", Route: "large", Platform: domain.PlatformLinux, RunStatus: domain.RunQueued}
	host := domain.Host{Available: domain.Resources{CPU: 2, MemoryMB: 4096, Slots: 1}, Pressure: domain.HostPressure{FreeDiskGB: 200, AdmissionAllowed: true}}
	in := scheduler.Input{Now: helpNow, Config: cfg, Demands: domain.Fresh([]domain.Demand{own}, helpNow), Instances: domain.Fresh(guests, helpNow), Host: domain.Fresh(host, helpNow)}
	for _, waited := range []time.Duration{time.Second, time.Hour} {
		for _, limit := range []int{3, 2} { // at its cap of two it lacks the room all the same
			own.CreatedAt = helpNow.Add(-waited)
			in.Demands = domain.Fresh([]domain.Demand{own}, helpNow)
			in.Config.RepoCaps = map[string]int{"owner/repo": 1, "owner/own": limit}
			if plan, helped := node.engine.Help.plan(in, scheduler.PlanTick(in), []domain.Demand{own}); len(helped) != 0 || len(plan.Operations) != 0 {
				t.Errorf("own job waited %s with cap %d: helped %+v", waited, limit, helped)
			}
		}
	}
	in.Demands = domain.Fresh([]domain.Demand(nil), helpNow)
	if _, helped := node.engine.Help.plan(in, scheduler.PlanTick(in), nil); len(helped) != 1 {
		t.Fatal("no help although no own job waits")
	}
}

// Two jobs of one run may have the same name. Only the one that asks for what the own set
// serves can be the job that this set holds.
func TestAJobIsNotMistakenForItsNamesakeInAnotherSet(t *testing.T) {
	for own, candidates := range map[int64]int{1: 0, 2: 1} {
		node, store := newHelpNode(), newShardedDemandStore()
		store.records[own] = []operations.DemandRecord{{Status: operations.DemandJobStarted, RunnerRequestID: 10, Owner: "owner", Repository: "repo", WorkflowRunID: 8, DisplayName: "build"}}
		gpu := node.engine.Bindings[0]
		gpu.ScaleSetID, gpu.ScaleSetLabels = 2, []string{"self-hosted", "gpu"}
		found, err := DemandCoordinator{Store: store, Now: node.engine.Now}.helpCandidates(context.Background(), HelpInput{
			Bindings: append(node.engine.Bindings, gpu), Sets: node.sets, Jobs: fakeQueueSnapshot{at: node.now, jobs: node.jobs}})
		if err != nil || len(found) != candidates {
			t.Fatalf("a namesake in set %d: %+v, %v", own, found, err)
		}
	}
}

func TestOldestFirstAndOnePerTick(t *testing.T) {
	node := newHelpNode()
	node.jobs = append(node.jobs, waitingJob(71, 9*time.Minute), waitingJob(72, 9*time.Minute))
	node.counters[7] = githubscaleset.ScaleSetStatistics{AssignedJobs: 3}
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	var started []int64
	for range 4 {
		for _, demand := range node.tick(t).Helped {
			started = append(started, demand.Key.JobID)
		}
	}
	if !slices.Equal(started, []int64{71, 72, 70}) {
		t.Fatalf("started guests for %v", started)
	}
}

func TestASurveyAndAStartAreForgotten(t *testing.T) {
	node := newHelpNode()
	helped := func(after time.Duration, survey bool) bool {
		node.now = helpNow.Add(after)
		node.store.statistics.ObservedAt = node.now
		if survey {
			if err := node.survey(t); err != nil {
				t.Fatal(err)
			}
		}
		return len(node.tick(t).Helped) == 1
	}
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	if helped(time.Minute, false) {
		t.Fatal("helped on a survey that is too old")
	}
	if !helped(2*time.Minute, true) || helped(6*time.Minute, true) || !helped(7*time.Minute, true) {
		t.Fatal("a job must get its next guest here after five minutes, and not before")
	}
}

// GitHub chooses which job of a set a runner gets. The job a guest was started for may
// still wait while that guest runs another, and then it needs its own at once.
func TestAJobWhoseGuestRunsAnotherOneGetsItsOwn(t *testing.T) {
	node := newHelpNode()
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	if len(node.tick(t).Helped) != 1 || len(node.tick(t).Helped) != 0 {
		t.Fatal("want one guest")
	}
	// The guest is seen with its other job while this node has work of its own.
	node.instances = []domain.Instance{node.guest(domain.InstanceRunning, 7, 70)}
	node.instances[0].OccupiedSince = node.now
	node.engine.Help.Admitting = func() bool { return false }
	if len(node.tick(t).Helped) != 0 {
		t.Fatal("helped although it does not admit")
	}
	first := node.instances
	node.instances = nil
	node.engine.Help.Admitting = func() bool { return true }
	node.now = node.now.Add(time.Second)
	if len(node.tick(t).Helped) != 1 {
		t.Fatal("the job waits for five minutes beside a free node")
	}
	// That one ended without a job, and the first still runs.
	node.instances = first
	if len(node.tick(t).Helped) != 0 {
		t.Fatal("the first guest cancels the five minutes of the second")
	}
}

func TestANodeIsAdmittingOnceItsRefusalIsOver(t *testing.T) {
	var none *ResidualAdvertisement
	advertisement := &ResidualAdvertisement{Reopen: time.Minute}
	if none.Admitting() || advertisement.Admitting() {
		t.Fatal("a node that has not planned yet says that it admits")
	}
	ready := func(after time.Duration, gated bool) TickResult {
		return TickResult{At: helpNow.Add(after), Plan: scheduler.Plan{Status: scheduler.PlanReady}, Headroom: []ScaleSetHeadroom{{StoreKey: 1, Gated: gated}}}
	}
	for index, step := range []struct {
		result    TickResult
		err       error
		admitting bool
	}{
		{result: ready(0, false), admitting: true},
		{result: ready(0, false), err: errors.New("tick failed")},
		{result: ready(time.Second, true)},
		{result: ready(2*time.Second, false)},
		{result: ready(63*time.Second, false), admitting: true},
	} {
		if advertisement.Observe(step.result, step.err); advertisement.Admitting() != step.admitting {
			t.Fatalf("step %d: Admitting() = %t", index, !step.admitting)
		}
	}
}

// What an unavailable observation shows is no reason to do anything.
func TestABlockedPlanChangesNothing(t *testing.T) {
	node := newHelpNode()
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	node.engine.Help.observeStart(node.now, domain.Demand{Key: domain.DemandKey{Repo: "owner/repo", RunID: 8, Attempt: 2, JobID: 70}, HelpsSet: 7})
	in := scheduler.Input{Now: node.now, Config: node.engine.Config, Instances: domain.Observation[[]domain.Instance]{
		State: domain.ObservationUnavailable, Value: []domain.Instance{node.guest(domain.InstanceRunning, 7, 70)}}}
	in.Instances.Value[0].OccupiedSince = node.now
	if _, helped := node.engine.Help.plan(in, scheduler.PlanTick(in), nil); len(helped) != 0 || len(node.engine.Help.started) != 1 {
		t.Fatalf("helped %+v, remembers %v", helped, node.engine.Help.started)
	}
}

func TestAPlanThatWasNotAppliedIsNoHelp(t *testing.T) {
	node := newHelpNode()
	node.engine.Mode = reconcile.Observe
	if err := node.survey(t); err != nil {
		t.Fatal(err)
	}
	if result := node.tick(t); result.Applied || len(result.Helped) != 0 || len(node.engine.Help.started) != 0 {
		t.Fatalf("applied=%t helped=%v", result.Applied, result.Helped)
	}
}

func TestASurveyThatFailsLeavesNoCandidate(t *testing.T) {
	for name, change := range map[string]func(*helpNode){
		"the demand rows cannot be read": func(n *helpNode) { n.store.err = errors.New("disk") },
		"a job matches two profiles": func(n *helpNode) {
			n.engine.Bindings = append(n.engine.Bindings, n.engine.Bindings[0])
			n.engine.Bindings[1].Profile.ID = "other"
		},
	} {
		t.Run(name, func(t *testing.T) {
			node := newHelpNode()
			if err := node.survey(t); err != nil {
				t.Fatal(err)
			}
			change(node)
			if err := node.survey(t); err == nil || len(node.engine.Help.due(node.now, nil)) != 0 {
				t.Fatalf("Survey() = %v", err)
			}
		})
	}
}

// Two nodes may start a guest for one job in the same tick, and a node may do so for one
// job in two sets. GitHub knows a runner by its name, so no two of them share one.
func TestGuestsForOneJobHaveDifferentNames(t *testing.T) {
	names := map[string]bool{}
	for _, sets := range [][2]int64{{0, 0}, {7, 1}, {7, 2}, {8, 1}} {
		store := &tickStore{}
		demand := domain.Demand{Key: domain.DemandKey{Repo: "owner/repo", RunID: 8, Attempt: 1, JobID: 70}, CreatedAt: helpNow, Profile: "small",
			Route: "tiered", Platform: domain.PlatformLinux, HelpsSet: sets[0], OwnSet: sets[1]}
		host := domain.Host{Available: tickConfig().LinuxCapacity, Pressure: domain.HostPressure{FreeDiskGB: 200, AdmissionAllowed: true}}
		plan := scheduler.PlanTick(scheduler.Input{Now: helpNow, Config: tickConfig(), Demands: domain.Fresh([]domain.Demand{demand}, helpNow),
			Instances: domain.Fresh([]domain.Instance(nil), helpNow), Host: domain.Fresh(host, helpNow)})
		if _, err := (reconcile.Controller{Store: store, ControllerID: "controller", Mode: reconcile.Authority, Profiles: tickConfig().Profiles}).Commit(context.Background(), plan, "", helpNow); err != nil {
			t.Fatal(err)
		}
		names[store.plans[0].Instances[0].Instance.ID] = true
	}
	if len(names) != 4 {
		t.Fatalf("names = %v", names)
	}
}
