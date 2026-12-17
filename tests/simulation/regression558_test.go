package simulation_test

import (
	"testing"
	"time"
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

const stalledAssignmentsReason = "stalled assignments"

func stalledNodeTrace(ticks, refusedFor int, arrivals ...simEvent) simTrace {
	events := []simEvent{{Tick: 1, Kind: eventRunnerRefused, Count: refusedFor}}
	return simTrace{Seed: 558, Ticks: ticks, Config: "linux-gated-and-flapping", Events: append(events, arrivals...)}
}

func heldTicks(w *world) []int {
	var ticks []int
	for _, observation := range w.observations {
		pressure := observation.Host.Pressure
		if !pressure.AdmissionAllowed && pressure.AdmissionReason == stalledAssignmentsReason {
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
	cfg := containerNodeWorld()
	cfg.Name = "linux-gated-and-flapping"
	cfg.BrokerHonorsAdvertisedCapacity = true
	cfg.AdmissionReopen = 2 * time.Minute
	w := newWorld(t, cfg, stalledNodeTrace(120, 100,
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
	cfg := containerNodeWorld()
	cfg.Name = "linux-gated-and-flapping"
	cfg.BrokerHonorsAdvertisedCapacity = true
	cfg.AdmissionReopen = 2 * time.Minute
	w := newWorld(t, cfg, stalledNodeTrace(240, 4,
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
