package simulation_test

import (
	"slices"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

// ---------------------------------------------------------------------------
// Issue #535 -- slot-full admitting node ties with idle sibling at free=1
// ---------------------------------------------------------------------------
//
// Every production node serves 12-18 scale sets across multiple scopes and
// profiles while having 2-6 slots. PartitionHeadroom divides free slots 1 at a
// time round-robin, so even a 100% idle 6-slot node has Fit <= 1 on every set.
// ADR 0082's standing offer max(Held+Fit, Placed+1) collapses Fit=0 (slot-full
// node) and Fit=1 (idle node) to the exact same free=1 on GitHub's broker.
// GitHub breaks ties on lower scale-set ID (or arbitrarily), binding jobs to
// the full node for 20-55 minutes while a fitting sibling sits completely idle.
//
// The fix is a bounded bid (ADR 0082 as amended): a set holding a share on a
// node that can start two or more of its vector advertises one above the
// standing offer, and nothing more. It wins the tie for every job whose set
// holds a share on the fitting node. A set the division left without a share
// still ties at one -- the accepted cost of never offering the residual once
// per set again (ADR 0076). The replays below judge the guarantee on the jobs
// whose set held a share (`bid`) and log the rest.

type sharedFleetNode struct {
	name  string
	world *world
}

type trackedArrival struct {
	nodeIndex       int
	job             *simJob
	fittingNodeIdle bool
	anyFittingRoom  bool
	// bid is some fitting node bidding above the standing offer on the set this
	// job would bind to: the set holds a share there and the node can start two
	// or more of its vector.
	bid bool
}

type multiNodeFleet struct {
	nodes       []*sharedFleetNode
	arrivals    []trackedArrival
	unassigned  int
	alternating bool
	tieFlip     int
}

func newMultiNodeFleet(t *testing.T, configs []worldConfig, ticks int, alternating bool) *multiNodeFleet {
	t.Helper()
	fleet := &multiNodeFleet{alternating: alternating}
	for i, cfg := range configs {
		w := newWorld(t, cfg, simTrace{Seed: int64(5350 + i), Ticks: ticks, Config: cfg.Name})
		fleet.nodes = append(fleet.nodes, &sharedFleetNode{name: cfg.Name, world: w})
	}
	return fleet
}

func (f *multiNodeFleet) close() {
	for _, n := range f.nodes {
		n.world.close()
	}
}

func (f *multiNodeFleet) nodeFittingState(node *world, profile domain.ProfileID) (idleAndFits, fitsNow bool) {
	if len(node.observations) == 0 {
		return false, false
	}
	obs := node.observations[len(node.observations)-1]
	if !obs.HostUsable || !obs.Host.Pressure.AdmissionAllowed {
		return false, false
	}
	in := scheduler.Input{
		Now:       obs.Now,
		Config:    node.cfg.Scheduler,
		Demands:   domain.Fresh(obs.Demands, obs.Now),
		Instances: domain.Fresh(obs.Instances, obs.Now),
		Host:      domain.Fresh(obs.Host, obs.Now),
	}
	fit, ok := scheduler.ProfileHeadroom(in, profile)
	if !ok || fit < 1 {
		return false, false
	}
	return len(obs.Instances) == 0 || fit >= 2, true
}

// bids reports whether the node's last tick handed the set this job binds to
// a share on a node that can start two or more of its vector, ungated and
// unstranded: the set AdvertisedCapacity bids one above the standing offer on.
func bids(node *world, profile domain.ProfileID, repo string) bool {
	binding, _ := node.bindingFor(profile, repo)
	if binding < 0 || len(node.observations) == 0 {
		return false
	}
	for _, row := range node.observations[len(node.observations)-1].Headroom {
		if row.StoreKey == node.cfg.Bindings[binding].StoreKey {
			return row.Fit >= 1 && row.NodeFit >= 2 && !row.Gated && !row.Stranded
		}
	}
	return false
}

// arrive places one job through a shared GitHub broker across all nodes,
// choosing the matching scale set with the highest free = advertised - held.
func (f *multiNodeFleet) arrive(repo string, profile domain.ProfileID, event string, extraTicks int) *trackedArrival {
	fittingIdle, anyFit, bid := false, false, false
	for _, n := range f.nodes {
		idle, fits := f.nodeFittingState(n.world, profile)
		fittingIdle = fittingIdle || idle
		anyFit = anyFit || fits
		bid = bid || (fits && bids(n.world, profile, repo))
	}

	bestNode, bestBinding, bestRoom := -1, -1, 0
	var tied []struct{ node, binding int }
	for ni, n := range f.nodes {
		b, room := n.world.bindingFor(profile, repo)
		if b < 0 || room <= 0 {
			continue
		}
		switch {
		case bestNode < 0 || room > bestRoom:
			bestNode, bestBinding, bestRoom = ni, b, room
			tied = []struct{ node, binding int }{{ni, b}}
		case room == bestRoom:
			tied = append(tied, struct{ node, binding int }{ni, b})
		}
	}
	if bestNode < 0 {
		f.unassigned++
		return nil
	}
	if f.alternating && len(tied) > 1 {
		pick := tied[f.tieFlip%len(tied)]
		f.tieFlip++
		bestNode, bestBinding = pick.node, pick.binding
	}
	target := f.nodes[bestNode].world
	owner, name := splitRepo(repo)
	target.nextRunID++
	job := target.queueJob(&simJob{
		runID: target.nextRunID, attempt: 1, repo: repo, owner: owner, name: name,
		binding: bestBinding, event: event, extraTicks: extraTicks,
	})
	rec := trackedArrival{nodeIndex: bestNode, job: job, fittingNodeIdle: fittingIdle, anyFittingRoom: anyFit, bid: bid}
	f.arrivals = append(f.arrivals, rec)
	return &f.arrivals[len(f.arrivals)-1]
}

// arriveOnNode places a job directly on one node (e.g. a node-specific job like
// macOS maestro or pre-existing background load that fills Node A).
func (f *multiNodeFleet) arriveOnNode(nodeIdx int, repo string, profile domain.ProfileID, event string, extraTicks int) *simJob {
	target := f.nodes[nodeIdx].world
	job := target.arrive(repo, profile, event)
	if job != nil {
		job.extraTicks = extraTicks
	}
	return job
}

func (f *multiNodeFleet) step(t *testing.T, tick int) {
	t.Helper()
	now := simEpoch.Add(time.Duration(tick) * simTick)
	for _, n := range f.nodes {
		w := n.world
		w.tick = tick
		w.now = now
		w.advancePhysics()
		w.produceMessages()
		w.deliverMessages()
		w.deliverSnapshots()
		observation := w.reconcile()
		w.executeOperations()
		w.observations = append(w.observations, observation)
		if w.check(observation) {
			t.Fatalf("node %s tick %d property violation: %s", n.name, tick, w.findings[0])
		}
	}
}

func multiScopeLinuxNode(name string, idOffset int64, cpu, memMB, slots int) worldConfig {
	cfg := containerNodeWorld()
	cfg.Name = name
	cfg.PhysicalCPU = int64(cpu)
	cfg.PhysicalMemoryMB = int64(memMB) + 4_096
	cfg.Guards = executor.Guardrails{MinFreeDiskGB: 20, MinFreeInodePercent: 5, MinAvailableMemoryMB: 2_048,
		MaxSwapUsedMB: 8_192, MinFreeSwapMB: 1_024, MaxLoadAverage: 28, MinCPUidlePercent: 5}
	cfg.Scheduler.LinuxCapacity = domain.Resources{CPU: cpu, MemoryMB: memMB, Slots: slots}
	cfg.Scheduler.HostBudget = domain.Resources{CPU: cpu, MemoryMB: memMB}
	cfg.Repos = []string{"a/repo", "b/repo", "c/repo"}
	cfg.Scheduler.RepoCaps = map[string]int{"a/repo": slots, "b/repo": slots, "c/repo": slots}
	return cfg.withScopes(idOffset, "small", "medium", "large")
}

// withScopes gives every repository a scope of its own, with a set for each profile.
func (cfg worldConfig) withScopes(idOffset int64, ids ...domain.ProfileID) worldConfig {
	profiles := map[domain.ProfileID]domain.Profile{}
	for _, id := range ids {
		profiles[id] = simProfiles()[id]
	}
	cfg.Scheduler.Profiles = profiles
	cfg.Profiles = sortedProfileIDs(profiles)
	capacity := cfg.Scheduler.LinuxCapacity
	cfg.Bindings = nil
	nextID := idOffset
	for _, repo := range cfg.Repos {
		for _, pid := range cfg.Profiles {
			p := profiles[pid]
			nextID++
			capForProfile := min(capacity.Slots, min(capacity.CPU/p.Resources.CPU, capacity.MemoryMB/p.Resources.MemoryMB))
			if p.MaxActive > 0 {
				capForProfile = min(capForProfile, p.MaxActive)
			}
			cfg.Bindings = append(cfg.Bindings, app.Binding{
				StoreKey:       nextID,
				ScaleSetID:     nextID,
				Scope:          "sim/" + repo[:1],
				Targets:        []string{repo},
				Profile:        p,
				ScaleSetLabels: []string{"self-hosted", string(p.Route)},
				SharedLabels:   true,
				Capacity:       max(1, capForProfile),
			})
		}
	}
	cfg.BrokerHonorsAdvertisedCapacity = true
	return cfg
}

func latencyPercentiles(latencies []time.Duration) (p50, p95, maxVal time.Duration) {
	if len(latencies) == 0 {
		return 0, 0, 0
	}
	sorted := slices.Clone(latencies)
	slices.Sort(sorted)
	p50 = sorted[(len(sorted)-1)*50/100]
	p95 = sorted[(len(sorted)-1)*95/100]
	maxVal = sorted[len(sorted)-1]
	return p50, p95, maxVal
}

// TestIssue535SlotFullAdmittingNodeDoesNotStealFromIdleSibling replays #535
// Incident 1: Node A (Omarchy, 4 slots) is slot-full with 4 long Linux jobs and
// an open admission gate while Node B (Ubuntu, 6 slots) is 100% idle. An
// incoming job whose set holds a share on idle Node B must route there instead
// of tying at free=1 and waiting ~21 minutes behind Node A's running jobs. A job
// whose set Node B's division left without a share still ties (the bounded bid's
// accepted cost); it is logged, not judged.
func TestIssue535SlotFullAdmittingNodeDoesNotStealFromIdleSibling(t *testing.T) {
	t.Parallel()
	nodeA := multiScopeLinuxNode("omarchy-full", 0, 12, 24_576, 4)
	nodeB := multiScopeLinuxNode("ubuntu-idle", 100, 16, 32_768, 6)
	fleet := newMultiNodeFleet(t, []worldConfig{nodeA, nodeB}, 120, false)
	defer fleet.close()

	// Warm up tick 1 so both nodes publish initial headroom.
	fleet.step(t, 1)

	// Fill all 4 slots of Node A with long 21-minute jobs across 4 distinct sets
	// (gate stays open; 4/4 slots occupied).
	seedLoad := []struct {
		repo    string
		profile domain.ProfileID
	}{
		{"a/repo", "medium"},
		{"b/repo", "medium"},
		{"c/repo", "medium"},
		{"a/repo", "small"},
	}
	for i, s := range seedLoad {
		if job := fleet.arriveOnNode(0, s.repo, s.profile, "push", 6*simJobTicks); job == nil {
			t.Fatalf("failed to seed long job %d on Node A", i)
		}
	}
	// Advance until all 4 long jobs on Node A are running (slot-full).
	for tick := 2; tick <= 12; tick++ {
		fleet.step(t, tick)
	}
	if got := len(fleet.nodes[0].world.observations[len(fleet.nodes[0].world.observations)-1].Instances); got != 4 {
		t.Fatalf("setup: Node A has %d live instances, want 4 (slot-full)", got)
	}

	// Now 6 jobs arrive across all 3 scopes while Node A is slot-full and Node B
	// is completely idle (6 free slots).
	burst := []struct {
		tick    int
		repo    string
		profile domain.ProfileID
	}{
		{13, "a/repo", "large"},
		{13, "b/repo", "large"},
		{14, "c/repo", "medium"},
		{14, "a/repo", "small"},
		{15, "b/repo", "small"},
		{15, "c/repo", "small"},
	}
	for tick := 13; tick <= 100; tick++ {
		for _, item := range burst {
			if item.tick == tick {
				fleet.arrive(item.repo, item.profile, "pull_request", 0)
			}
		}
		fleet.step(t, tick)
	}

	var latencies, bidLatencies []time.Duration
	onFullNode, bidOnFullNode := 0, 0
	for _, rec := range fleet.arrivals {
		if rec.job.startedAt.IsZero() {
			t.Fatalf("job on node %d never started: %+v", rec.nodeIndex, rec.job)
		}
		latency := rec.job.startedAt.Sub(rec.job.queuedAt)
		latencies = append(latencies, latency)
		if rec.nodeIndex == 0 {
			onFullNode++
		}
		if rec.bid {
			bidLatencies = append(bidLatencies, latency)
			if rec.nodeIndex == 0 {
				bidOnFullNode++
			}
		}
	}
	p50, p95, maxLat := latencyPercentiles(latencies)
	bidP50, bidP95, bidMax := latencyPercentiles(bidLatencies)
	t.Logf("#535 Incident 1: total=%d onFullNode=%d unassigned=%d p50=%s p95=%s max=%s | bid=%d onFullNode=%d p50=%s p95=%s max=%s",
		len(latencies), onFullNode, fleet.unassigned, p50, p95, maxLat,
		len(bidLatencies), bidOnFullNode, bidP50, bidP95, bidMax)

	if fleet.unassigned != 0 {
		t.Fatalf("unassigned=%d, want 0", fleet.unassigned)
	}
	if len(bidLatencies) == 0 {
		t.Fatal("no job arrived while idle Node B held a share for its set, so the replay proves nothing")
	}
	if bidOnFullNode != 0 {
		t.Fatalf("%d/%d jobs whose set held a share on idle Node B were misrouted to slot-full Node A (p95=%s, max=%s)",
			bidOnFullNode, len(bidLatencies), bidP95, bidMax)
	}
	if bidP95 > 4*time.Minute {
		t.Fatalf("p95 queue-to-start latency of jobs Node B bid on = %s, want <= 4m", bidP95)
	}
}

// TestIssue535MixedMiniWithMaestroDoesNotStealFromIdleUbuntu replays #535
// Incident 2: Mini runs 1 Maestro (leaving 6 CPU / 16 GiB, Fit(4x8)=1) and
// receives a second Maestro 2 ticks later, while Ubuntu (16 CPU / 32 GiB / 6
// slots) sits 100% idle. The replay verifies that the linux-4x8 job routes to
// idle Ubuntu when Mini would otherwise win the tie on its lower scale-set ID.
func TestIssue535MixedMiniWithMaestroDoesNotStealFromIdleUbuntu(t *testing.T) {
	t.Parallel()
	mini := multiScopeLinuxNode("mini-mixed", 0, 10, 20_480, 4)
	mini.PhysicalCPU = 10
	mini.PhysicalMemoryMB = 24_576
	mini.Scheduler.MixedPlatformAdmission = true
	mini.Scheduler.MixedProfileCohorts = true
	maestro := simProfiles()["maestro"]
	mini.Scheduler.Profiles["maestro"] = maestro
	mini.Profiles = sortedProfileIDs(mini.Scheduler.Profiles)
	mini.Bindings = append(mini.Bindings, app.Binding{
		StoreKey: 50, ScaleSetID: 50, Scope: "sim/maestro", Profile: maestro,
		ScaleSetLabels: []string{"self-hosted", string(maestro.Route)}, Capacity: 2,
	})

	ubuntu := multiScopeLinuxNode("ubuntu-idle", 100, 16, 32_768, 6)
	fleet := newMultiNodeFleet(t, []worldConfig{mini, ubuntu}, 120, false)
	defer fleet.close()

	fleet.step(t, 1)
	// Start Maestro #1 on Mini (4 CPU / 7 GiB, runs ~21 min).
	if fleet.arriveOnNode(0, "a/repo", "maestro", "push", 6*simJobTicks) == nil {
		t.Fatal("failed to start Maestro #1 on Mini")
	}
	for tick := 2; tick <= 7; tick++ {
		fleet.step(t, tick)
	}
	// At tick 8, Mini has 1 Maestro running (6 CPU / 16 GiB free -> fits one 4x8),
	// and Ubuntu is 100% idle (16 CPU / 32 GiB / 6 slots). Maestro #2 arrives on
	// Mini at the same tick as a 4x8 job arrives at the shared broker (the exact
	// #535 Incident 2 timeline where Mini's set 23 tied Ubuntu at free=1 right
	// before Maestro #2 took 8/10 CPUs).
	if fleet.arriveOnNode(0, "a/repo", "maestro", "push", 6*simJobTicks) == nil {
		t.Fatal("failed to queue Maestro #2 on Mini")
	}
	rec := fleet.arrive("b/repo", "large", "pull_request", 0)
	if rec == nil {
		t.Fatal("4x8 job went unassigned")
	}
	for tick := 8; tick <= 100; tick++ {
		fleet.step(t, tick)
	}
	if rec.job.startedAt.IsZero() {
		t.Fatal("4x8 job never started")
	}
	wait := rec.job.startedAt.Sub(rec.job.queuedAt)
	t.Logf("#535 Incident 2: placed on node %d (%s), queue-to-start wait=%s",
		rec.nodeIndex, fleet.nodes[rec.nodeIndex].name, wait)
	if rec.nodeIndex != 1 {
		t.Fatalf("4x8 job bound to busy Mini (wait=%s) instead of idle Ubuntu", wait)
	}
	if wait > 3*time.Minute {
		t.Fatalf("4x8 wait on idle Ubuntu = %s, want <= 3m", wait)
	}
}

// TestIssue535IdleBurstSplitsAcrossIdleNodes guards ADR 0076 and 0082: a node's
// residual is offered at most once more in total, never once per set. Idle
// Node A fits four large jobs and idle Node B fits two; three shared-label
// scopes each have one set per node and two jobs arrive per scope in one burst
// before either node ticks again. If every set advertised the node's whole
// NodeFit, each of A's sets would show more free room than B's and all six
// jobs would bind to A, leaving two waiting while B sits idle. The bounded bid
// must put at most four on A (its room), so B takes the rest and every job
// starts within three minutes of arriving, under either tie-break.
func TestIssue535IdleBurstSplitsAcrossIdleNodes(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name        string
		alternating bool
	}{{"lower-id-ties", false}, {"alternating-ties", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			nodeA := multiScopeLinuxNode("idle-four", 0, 16, 32_768, 4)
			nodeB := multiScopeLinuxNode("idle-two", 100, 8, 16_384, 2)
			fleet := newMultiNodeFleet(t, []worldConfig{nodeA, nodeB}, 60, mode.alternating)
			defer fleet.close()

			// One tick publishes each node's headroom; both stay idle.
			fleet.step(t, 1)
			for _, n := range fleet.nodes {
				if got := len(n.world.observations[len(n.world.observations)-1].Instances); got != 0 {
					t.Fatalf("setup: node %s has %d live instances, want idle", n.name, got)
				}
			}

			// Six jobs, two per scope, arrive between ticks 1 and 2.
			for _, repo := range []string{"a/repo", "b/repo", "c/repo", "a/repo", "b/repo", "c/repo"} {
				if fleet.arrive(repo, "large", "pull_request", 0) == nil {
					t.Fatalf("job for %s went unassigned", repo)
				}
			}
			for tick := 2; tick <= 40; tick++ {
				fleet.step(t, tick)
			}

			onNode := make([]int, len(fleet.nodes))
			var worst time.Duration
			for _, rec := range fleet.arrivals {
				onNode[rec.nodeIndex]++
				if rec.job.startedAt.IsZero() {
					t.Fatalf("job on node %d never started: %+v", rec.nodeIndex, rec.job)
				}
				worst = max(worst, rec.job.startedAt.Sub(rec.job.queuedAt))
			}
			t.Logf("#535 idle burst (%s): onA=%d onB=%d worst queue-to-start=%s", mode.name, onNode[0], onNode[1], worst)

			if len(fleet.arrivals) != 6 {
				t.Fatalf("tracked %d arrivals, want 6", len(fleet.arrivals))
			}
			if onNode[0] > 4 || onNode[1] < 2 {
				t.Fatalf("jobs split A=%d B=%d: more than A's 4 slots were bound to A while idle B had room for 2", onNode[0], onNode[1])
			}
			if worst > 3*time.Minute {
				t.Fatalf("worst queue-to-start = %s, want <= 3m: a job waited behind a node with no room", worst)
			}
		})
	}
}

// TestMultiNodeDispatchLatencyBenchmark measures queue-to-start latency across
// multi-seed bursty workloads on a two-node shared-label fleet whenever a
// fitting sibling has free capacity, under both lower-ID and alternating ties.
// It judges the jobs a fitting node bid on (their set held a share there); the
// idle/spacious and any-fit figures include sets the division left without a
// share, which the bounded bid still ties, and are logged for comparison.
func TestMultiNodeDispatchLatencyBenchmark(t *testing.T) {
	t.Parallel()
	for _, alternating := range []bool{false, true} {
		mode := "lower-id-tie"
		if alternating {
			mode = "alternating-tie"
		}
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var idleLatencies, anyFitLatencies, bidLatencies []time.Duration
			totalUnassigned := 0
			totalJobs := 0
			repos := []string{"a/repo", "b/repo", "c/repo"}
			profiles := []domain.ProfileID{"small", "medium", "large"}

			for seed := range 8 {
				nodeA := multiScopeLinuxNode("node-a", 0, 12, 24_576, 4)
				nodeB := multiScopeLinuxNode("node-b", 100, 16, 32_768, 6)
				fleet := newMultiNodeFleet(t, []worldConfig{nodeA, nodeB}, 110, alternating)

				fleet.step(t, 1)
				// Seed 4 long jobs across 4 distinct sets on Node A (saturating all 4/4
				// slots of Node A for ~21m) while Node B starts completely idle.
				seedSets := []struct {
					repo    string
					profile domain.ProfileID
				}{
					{repos[seed%3], "medium"},
					{repos[(seed+1)%3], "medium"},
					{repos[(seed+2)%3], "medium"},
					{repos[seed%3], "small"},
				}
				for _, s := range seedSets {
					if fleet.arriveOnNode(0, s.repo, s.profile, "push", 6*simJobTicks) == nil {
						fleet.close()
						t.Fatalf("seed %d: failed to seed slot-filling job %+v", seed, s)
					}
				}
				for tick := 2; tick <= 10; tick++ {
					fleet.step(t, tick)
				}
				// Periodic arrivals over ticks 11..47 across all 3 scopes and 3 profiles.
				for tick := 11; tick <= 110; tick++ {
					if tick <= 47 && (tick-11)%3 == 0 {
						step := (tick - 11) / 3
						k := seed*13 + step
						repo := repos[k%len(repos)]
						prof := profiles[(k/3)%len(profiles)]
						extra := 0
						if k%7 == 0 {
							extra = 4 * simJobTicks
						}
						fleet.arrive(repo, prof, "pull_request", extra)
					}
					fleet.step(t, tick)
				}
				totalUnassigned += fleet.unassigned
				for _, rec := range fleet.arrivals {
					totalJobs++
					if !rec.anyFittingRoom {
						continue
					}
					if rec.job.startedAt.IsZero() {
						fleet.close()
						t.Fatalf("seed %d: job never started: %+v", seed, rec.job)
					}
					lat := rec.job.startedAt.Sub(rec.job.queuedAt)
					anyFitLatencies = append(anyFitLatencies, lat)
					if rec.fittingNodeIdle {
						idleLatencies = append(idleLatencies, lat)
					}
					if rec.bid {
						bidLatencies = append(bidLatencies, lat)
					}
				}
				fleet.close()
			}
			idleP50, idleP95, idleMax := latencyPercentiles(idleLatencies)
			anyP50, anyP95, anyMax := latencyPercentiles(anyFitLatencies)
			bidP50, bidP95, bidMax := latencyPercentiles(bidLatencies)
			t.Logf("benchmark[%s]: bid=%d/%d p50=%s p95=%s max=%s | idle/spacious=%d/%d p50=%s p95=%s max=%s | any-fit=%d/%d p50=%s p95=%s max=%s | unassigned=%d",
				mode, len(bidLatencies), totalJobs, bidP50, bidP95, bidMax,
				len(idleLatencies), totalJobs, idleP50, idleP95, idleMax,
				len(anyFitLatencies), totalJobs, anyP50, anyP95, anyMax, totalUnassigned)
			if totalUnassigned != 0 {
				t.Fatalf("unassigned=%d, want 0", totalUnassigned)
			}
			if len(bidLatencies) < totalJobs/4 {
				t.Fatalf("benchmark[%s]: only %d/%d jobs arrived while a fitting node bid on their set; the workload no longer exercises the bid", mode, len(bidLatencies), totalJobs)
			}
			if bidP95 > 3*time.Minute {
				t.Fatalf("benchmark[%s] p95 of jobs a fitting node bid on = %s exceeds 3m target (p50=%s max=%s)", mode, bidP95, bidP50, bidMax)
			}
		})
	}
}
