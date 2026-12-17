package domain

import (
	"testing"
	"time"
)

var stallEpoch = time.Date(2026, 12, 17, 13, 34, 0, 0, time.UTC)

func stalledOn(instance string, job int64) StalledAssignment {
	return StalledAssignment{Instance: instance, Demand: DemandKey{Repo: "budgie-at/budgie", RunID: 50060342356, Attempt: 1, JobID: job}}
}

func newStallHold() *StallHold { return &StallHold{Policy: StalledAssignmentHold} }

// The 2026-12-17 MacBook shape (issue #558): three guests for three different jobs
// all reach the assignment deadline within a minute, and no job has run on the node.
func TestStalledAssignmentsOnTwoJobsWithNoJobRunningHoldTheNode(t *testing.T) {
	hold := newStallHold()
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1)}})
	if hold.Holding() {
		t.Fatal("one stall is ordinary and holds nothing")
	}
	at := stallEpoch.Add(time.Minute)
	hold.Observe(StallHoldFacts{At: at, Stalled: []StalledAssignment{stalledOn("b", 2)}})
	if !hold.Holding() {
		t.Fatal("two jobs stalled with nothing running: the node must stop taking work")
	}
	if got := hold.Until().Sub(at); got != StalledAssignmentHold.Base {
		t.Fatalf("first hold lasts %s, want %s", got, StalledAssignmentHold.Base)
	}
	hold.Observe(StallHoldFacts{At: hold.Until().Add(-time.Second)})
	if !hold.Holding() {
		t.Fatal("the hold lasts its time")
	}
	hold.Observe(StallHoldFacts{At: hold.Until()})
	if hold.Holding() {
		t.Fatal("the hold ends by time alone, with no operator")
	}
}

func TestStallsOnOneJobOrOneInstanceHoldNothing(t *testing.T) {
	hold := newStallHold()
	for minute := range 10 {
		// The same instance is replanned on every tick until its drain runs, and a
		// job's own retries stall against that one job: neither is two jobs.
		hold.Observe(StallHoldFacts{At: stallEpoch.Add(time.Duration(minute) * time.Minute),
			Stalled: []StalledAssignment{stalledOn("a", 1), stalledOn(string(rune('b'+minute)), 1)}})
	}
	if hold.Holding() {
		t.Fatal("stalls against a single job are that job's affair (ADR 0094), not the node's")
	}
}

func TestARunningJobClearsTheEvidenceAndTheHold(t *testing.T) {
	hold := newStallHold()
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1)}, JobRunning: true})
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(time.Minute), Stalled: []StalledAssignment{stalledOn("b", 2)}, JobRunning: true})
	if hold.Holding() {
		t.Fatal("a node running a job is demonstrably able to: stalls there say nothing about the node")
	}
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(2 * time.Minute), Stalled: []StalledAssignment{stalledOn("c", 3), stalledOn("d", 4)}})
	if !hold.Holding() {
		t.Fatal("precondition: two fresh stalls with nothing running hold")
	}
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(3 * time.Minute), JobRunning: true})
	if hold.Holding() {
		t.Fatal("a job that runs on this node ends the hold at once")
	}
}

func TestStallsFurtherApartThanTheWindowDoNotCombine(t *testing.T) {
	hold := newStallHold()
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1)}})
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(StalledAssignmentHold.Window + time.Minute),
		Stalled: []StalledAssignment{stalledOn("b", 2)}})
	if hold.Holding() {
		t.Fatal("two stalls an hour apart are the ordinary background rate, not an outage")
	}
}

func TestRepeatedHoldsDoubleToTheCapAndAJobResetsThem(t *testing.T) {
	hold := newStallHold()
	at := stallEpoch
	var lengths []time.Duration
	for range 5 {
		hold.Observe(StallHoldFacts{At: at, Stalled: []StalledAssignment{stalledOn("x"+at.String(), 1), stalledOn("y"+at.String(), 2)}})
		if !hold.Holding() {
			t.Fatalf("%s: the probe after a hold stalled again and must hold again", at)
		}
		lengths = append(lengths, hold.Until().Sub(at))
		// The probe guests stall at the deadline after the hold ends.
		at = hold.Until().Add(StalledAssignmentHold.Base)
		hold.Observe(StallHoldFacts{At: hold.Until()})
	}
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, 60 * time.Minute, 60 * time.Minute, 60 * time.Minute}
	for index := range want {
		if lengths[index] != want[index] {
			t.Fatalf("hold lengths %v, want %v", lengths, want)
		}
	}
	hold.Observe(StallHoldFacts{At: at, JobRunning: true})
	at = at.Add(time.Minute)
	hold.Observe(StallHoldFacts{At: at, Stalled: []StalledAssignment{stalledOn("p", 1), stalledOn("q", 2)}})
	if got := hold.Until().Sub(at); got != StalledAssignmentHold.Base {
		t.Fatalf("after a job ran the next hold starts over: %s", got)
	}
}

func TestAClockThatMovesBackEndsTheHold(t *testing.T) {
	hold := newStallHold()
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1), stalledOn("b", 2)}})
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(-time.Hour)})
	if hold.Holding() {
		t.Fatal("an instant before the hold began establishes nothing, so it cannot extend a refusal")
	}
}

func TestAZeroPolicyNeverHolds(t *testing.T) {
	hold := &StallHold{}
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1), stalledOn("b", 2), stalledOn("c", 3)}})
	if hold.Holding() {
		t.Fatal("a zero policy states no bound and may hold nothing")
	}
	var absent *StallHold
	absent.Observe(StallHoldFacts{At: stallEpoch})
	if absent.Holding() || !absent.Until().IsZero() {
		t.Fatal("a node without the mechanism never holds")
	}
}

// Council finding on PR 560: guests assigned a minute apart stall in two pairs, the
// second pair while the first pair's hold stands. Those stalls are guests the node
// took before it held, so they say nothing about whether the fault is still there:
// the hold must end at fifteen minutes and wait for a guest assigned after it.
func TestStallsThatSurfaceDuringAHoldDoNotRenewIt(t *testing.T) {
	hold := newStallHold()
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: []StalledAssignment{stalledOn("a", 1), stalledOn("b", 2)}})
	end := hold.Until()
	hold.Observe(StallHoldFacts{At: stallEpoch.Add(2 * time.Minute), Stalled: []StalledAssignment{stalledOn("c", 3), stalledOn("d", 4)}})
	hold.Observe(StallHoldFacts{At: end, Stalled: []StalledAssignment{stalledOn("e", 5), stalledOn("f", 6)}})
	hold.Observe(StallHoldFacts{At: end.Add(10 * time.Second)})
	if hold.Holding() {
		t.Fatalf("evidence from inside the hold renewed it until %v with no probe", hold.Until())
	}
	probe := end.Add(StalledAssignmentHold.Base)
	hold.Observe(StallHoldFacts{At: probe, Stalled: []StalledAssignment{stalledOn("g", 7), stalledOn("h", 8)}})
	if !hold.Holding() || hold.Until().Sub(probe) != 2*StalledAssignmentHold.Base {
		t.Fatalf("a failed probe must escalate: holding=%v until %v", hold.Holding(), hold.Until())
	}
}

// Council finding on PR 560: a stalled reclaim whose drain is planned again on a
// later tick (its commit failed, or the mode never moves it to Draining) is the same
// evidence, not new evidence, so it cannot renew the hold when it expires.
func TestAStalledReclaimPlannedAgainIsNotNewEvidence(t *testing.T) {
	hold := newStallHold()
	pair := []StalledAssignment{stalledOn("a", 1), stalledOn("b", 2)}
	hold.Observe(StallHoldFacts{At: stallEpoch, Stalled: pair})
	end := hold.Until()
	for at := stallEpoch.Add(10 * time.Second); !at.After(end.Add(time.Minute)); at = at.Add(10 * time.Second) {
		hold.Observe(StallHoldFacts{At: at, Stalled: pair})
	}
	if hold.Holding() {
		t.Fatalf("the same two reclaims, planned again, renewed the hold until %v", hold.Until())
	}
}
