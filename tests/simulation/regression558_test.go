package simulation_test

import (
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

// ---------------------------------------------------------------------------
// Issue #558 -- a node whose guests never start a job kept taking jobs
// ---------------------------------------------------------------------------
//
// On 2026-12-17 the MacBook's owner brought up a full-tunnel VPN. The host kept
// its own route to GitHub, but its guests lost internet egress: every runner
// registered, then failed `EstablishVssConnection` until the fifteen-minute
// assignment deadline reclaimed it as `assignment never started`. The node stayed
// ready and admitting, kept advertising room, and so kept capturing
// `linux-portable-4x8` jobs an idle sibling could have run. Fifteen guests in
// ninety minutes ran nothing, and only the queue SLO said anything was wrong.
//
// eventRunnerRefused is the same shape in this world: for its window no Linux
// runner ever receives its job, and each idles to the assignment deadline.

func stalledNodeWorld() worldConfig {
	cfg := containerNodeWorld()
	cfg.Name = "linux-gated-and-flapping"
	cfg.BrokerHonorsAdvertisedCapacity = true
	cfg.AdmissionReopen = 2 * time.Minute
	return cfg
}

func heldTicks(w *world) []int {
	var ticks []int
	for _, observation := range w.observations {
		pressure := observation.Host.Pressure
		if !pressure.AdmissionAllowed && pressure.AdmissionReason == domain.StallHoldAdmissionReason {
			ticks = append(ticks, observation.Tick)
		}
	}
	return ticks
}

// TestIssue558AStalledNodeStopsTakingWorkAndSaysSo: two jobs stall here. From the
// moment both reach the assignment deadline the node refuses admission by name,
// so the jobs that arrive while it does go to the idle sibling instead of being
// captured and stalled in turn.
func TestIssue558AStalledNodeStopsTakingWorkAndSaysSo(t *testing.T) {
	t.Parallel()
	cfg := stalledNodeWorld()
	w := newWorld(t, cfg, refusedTrace(cfg, 120, 100,
		simEvent{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 3, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 45, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 50, Kind: eventArrive, Repo: "b/repo", Profile: "large", Event: "push"},
	))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	held := heldTicks(w)
	if len(held) == 0 {
		t.Fatal("two jobs stalled at the assignment deadline and the node never refused work by name")
	}
	if held[0] > 40 {
		t.Fatalf("the hold began at tick %d, long after the first deadline (about tick 33)", held[0])
	}
	if w.toSibling != 2 {
		t.Fatalf("%d jobs went to the idle sibling, want the two that arrived during the hold", w.toSibling)
	}
}

// TestIssue558AStallHoldLiftsByItselfOnceGuestsWorkAgain: the outage ends (the VPN
// is disconnected) while the node holds. With no operator, the hold ends, the
// jobs already bound here run, and a job arriving afterwards is taken here.
func TestIssue558AStallHoldLiftsByItselfOnceGuestsWorkAgain(t *testing.T) {
	t.Parallel()
	cfg := stalledNodeWorld()
	w := newWorld(t, cfg, refusedTrace(cfg, 240, 4,
		simEvent{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 3, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 150, Kind: eventArrive, Repo: "a/repo", Profile: "large", Event: "push"},
	))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	held := heldTicks(w)
	if len(held) == 0 {
		t.Fatal("precondition: the stalls must have held the node")
	}
	if last := held[len(held)-1]; last > held[0]+31 {
		t.Fatalf("a first hold lasted from tick %d to %d: past its fifteen minutes", held[0], last)
	}
	if w.toSibling != 0 {
		t.Fatalf("%d jobs went to a sibling after the node recovered", w.toSibling)
	}
	for _, job := range w.jobs {
		if job.status != jobDone {
			t.Fatalf("job %d never ran after the outage ended: %s", job.requestID, job.status)
		}
	}
}

// TestIssue558AHealthyNodeNeverHolds: however busy, a node whose jobs run is never
// held, because a running job is the proof the node can run one.
func TestIssue558AHealthyNodeNeverHolds(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	w := newWorld(t, cfg, simTrace{Seed: 558, Ticks: 120, Config: cfg.Name, Events: linuxBacklog(12)})
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("violated a property: %s", findings[0])
	}
	if held := heldTicks(w); len(held) != 0 {
		t.Fatalf("a healthy node held at ticks %v", held)
	}
}

// firstHold is how many ticks the first unbroken run of held ticks lasted.
func firstHold(held []int) int {
	run := 0
	for index := range held {
		if index > 0 && held[index] != held[index-1]+1 {
			break
		}
		run++
	}
	return run
}

// TestIssue558StallsDuringAHoldDoNotRenewIt (council finding on PR 560): guests
// are taken a few ticks apart, so the second pair reaches the assignment
// deadline while the first pair's hold stands. Those guests were taken before the
// hold, so their stalls cannot prove the fault outlived it: the first hold ends at
// fifteen minutes and the node probes before it holds again.
func TestIssue558StallsDuringAHoldDoNotRenewIt(t *testing.T) {
	t.Parallel()
	cfg := stalledNodeWorld()
	w := newWorld(t, cfg, refusedTrace(cfg, 160, 150,
		simEvent{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 3, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 8, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 9, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 10, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 11, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
	))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	held := heldTicks(w)
	if len(held) == 0 {
		t.Fatal("precondition: the first pair's stalls must have held the node")
	}
	if first := firstHold(held); first > 31 {
		t.Fatalf("the first hold lasted %d ticks: stalls from inside it renewed it with no probe (held %v)", first, held)
	}
}

// TestIssue558AGuestTakenBeforeTheHoldIsNotItsProbe (council round 2 on PR 560):
// with a 25-minute assignment deadline, guests taken shortly before the hold reach
// it only after the hold has ended. They were taken before it, so they are not the
// probe: the node takes a new guest and waits out its deadline before it holds again.
func TestIssue558AGuestTakenBeforeTheHoldIsNotItsProbe(t *testing.T) {
	t.Parallel()
	cfg := stalledNodeWorld()
	cfg.Scheduler.AssignedTimeout = 25 * time.Minute
	const deadlineTicks = 50
	w := newWorld(t, cfg, refusedTrace(cfg, 240, 230,
		simEvent{Tick: 2, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 3, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 40, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "pull_request"},
		simEvent{Tick: 41, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 42, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "push"},
		simEvent{Tick: 43, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "pull_request"},
	))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	held := heldTicks(w)
	first := firstHold(held)
	if first == 0 || first == len(held) {
		t.Fatalf("precondition: a first hold and a later one (held %v)", held)
	}
	firstEnd, second := held[first-1], held[first]
	if second <= firstEnd+deadlineTicks {
		t.Fatalf("the node held again at tick %d, %d ticks after its first hold ended at %d: sooner than a guest "+
			"taken after it could reach its deadline (held %v)", second, second-firstEnd, firstEnd, held)
	}
}

// TestIssue558AOnePlatformFaultPausesTheOtherWhileItIsIdle pins the cost the final
// judge of PR 560 measured and the owner accepted: the hold is node-wide, and only
// a job running at the time lifts it. A refused Linux image on a mixed node also
// refuses sparse macOS jobs that arrive while no macOS job is running. Each waits out
// at most the hold it arrived in, and every one of them runs.
func TestIssue558AOnePlatformFaultPausesTheOtherWhileItIsIdle(t *testing.T) {
	t.Parallel()
	cfg := defaultWorld()
	events := linuxBacklog(12)
	for _, tick := range []int{40, 75, 110, 150, 190} {
		events = append(events, simEvent{Tick: tick, Kind: eventArrive, Repo: "a/repo", Profile: "maestro", Event: "push"})
	}
	w := newWorld(t, cfg, refusedTrace(cfg, 260, 250, events...))
	defer w.close()
	if findings := w.run(); len(findings) > 0 {
		t.Fatalf("property violation: %s", findings[0])
	}
	if len(heldTicks(w)) == 0 {
		t.Fatal("precondition: the refused Linux image must hold the node")
	}
	longest := time.Duration(0)
	for _, job := range w.jobs {
		if w.platformOfJob(job.requestID) != domain.PlatformMacOS {
			continue
		}
		if job.status != jobDone {
			t.Fatalf("macOS job %d never ran: %s", job.requestID, job.status)
		}
		longest = max(longest, job.startedAt.Sub(job.queuedAt))
	}
	t.Logf("the longest macOS wait behind a Linux-driven hold was %s", longest)
	if longest > domain.StalledAssignmentHold.Cap {
		t.Fatalf("a macOS job waited %s, past the longest hold (%s)", longest, domain.StalledAssignmentHold.Cap)
	}
}
