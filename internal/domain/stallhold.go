package domain

import "time"

// StalledAssignment is one instance the scheduler is reclaiming as a stalled
// assignment: its runner was registered for a job this node had already acquired
// from its own scale set, and sat past the assignment deadline without the job
// ever starting.
type StalledAssignment struct {
	Instance string
	Demand   DemandKey
}

// StallHoldAdmissionReason is the admission refusal a stalled-assignment hold
// imposes, as `fleet status` and `fleet doctor` name it (ADR 0105).
const StallHoldAdmissionReason = "stalled assignments"

// StallHoldPolicy bounds when a node concludes its guests cannot start jobs, and for
// how long it then stops taking new work (issue #558, ADR 0105).
//
// A zero policy needs no stalls and holds for nothing, so it never holds.
type StallHoldPolicy struct {
	// MinDemands is how many different jobs must have stalled. A job's own retries
	// stalling against that one job are ADR 0094's per-demand backoff, not the node's.
	MinDemands int
	// Window is how close together they must be. The ordinary background rate of
	// stalls on a healthy node is a few a day, far further apart than this.
	Window time.Duration
	// Base is the first hold, doubled per further hold with no job run in between,
	// up to Cap. Each hold ends by time alone; the node then tries again.
	Base, Cap time.Duration
}

// StalledAssignmentHold is the fleet's policy. It is deliberately not configurable,
// as EmptyExitBackoff is not.
//
// Base matches EmptyExitBackoff's cap, the longest the fleet will keep a job from a
// runner on evidence that might be wrong. A false hold therefore costs a node's
// queue at most what ADR 0094 already accepts for one job, and any job running here
// ends it at once.
var StalledAssignmentHold = StallHoldPolicy{MinDemands: 2, Window: 30 * time.Minute, Base: 15 * time.Minute, Cap: time.Hour}

// StallHoldFacts is one tick's evidence.
type StallHoldFacts struct {
	At time.Time
	// Stalled are the stalled-assignment reclaims this tick planned. The scheduler
	// plans the same one every tick until its drain runs, so they are deduplicated
	// by instance.
	Stalled []StalledAssignment
	// JobRunning reports that some instance on this node is executing a job. It is
	// the proof the node can run one, and it ends the hold and its evidence.
	JobRunning bool
}

type stallRecord struct {
	demand DemandKey
	at     time.Time
	// spent marks evidence that can no longer start a hold: it already started one,
	// or it surfaced while the node held. The record stays, so the same reclaim
	// planned again on a later tick is still recognized and never counts afresh.
	spent bool
}

// StallHold is a node's stalled-assignment hold (issue #558, ADR 0105): pure, fed
// one tick at a time, and with no clock of its own. The zero value with a policy
// holds nothing until evidence arrives; a nil hold never holds.
type StallHold struct {
	Policy StallHoldPolicy
	stalls map[string]stallRecord
	// holds counts the holds since a job last ran here, which sets the next length.
	holds        int
	since, until time.Time
	holding      bool
}

// Observe folds one tick into the hold. It is total: the same facts in the same
// order always produce the same hold.
func (h *StallHold) Observe(facts StallHoldFacts) {
	if h == nil {
		return
	}
	if facts.JobRunning {
		h.stalls, h.holds, h.holding = nil, 0, false
		h.since, h.until = time.Time{}, time.Time{}
		return
	}
	// A stall that surfaces while the node holds, the tick the hold ends included,
	// is a guest the node took before it held. It repeats the evidence that started
	// the hold and says nothing about whether the fault outlived it: only a guest
	// taken after the hold ends is the probe.
	duringHold := h.holding
	if h.holding {
		// An instant before the hold began establishes nothing, so it can neither
		// keep a refusal standing nor put its end further away.
		if facts.At.Before(h.since) || !facts.At.Before(h.until) {
			h.holding = false
		}
	}
	if h.Policy.MinDemands <= 0 || h.Policy.Base <= 0 {
		return
	}
	if h.stalls == nil {
		h.stalls = map[string]stallRecord{}
	}
	for _, stalled := range facts.Stalled {
		if _, seen := h.stalls[stalled.Instance]; !seen {
			h.stalls[stalled.Instance] = stallRecord{demand: stalled.Demand, at: facts.At, spent: duringHold}
		}
	}
	demands := map[DemandKey]bool{}
	for instance, record := range h.stalls {
		if record.at.After(facts.At) || facts.At.Sub(record.at) > h.Policy.Window {
			delete(h.stalls, instance)
			continue
		}
		if !record.spent {
			demands[record.demand] = true
		}
	}
	if h.holding || len(demands) < h.Policy.MinDemands {
		return
	}
	// The probe that follows a hold is what finds out whether the fault is still
	// there. A hold that ended long before these stalls is not the same outage, so
	// the length starts over rather than escalating on evidence from another hour.
	if !h.until.IsZero() && facts.At.Sub(h.until) > h.Policy.Window {
		h.holds = 0
	}
	length := h.Policy.Base
	for range h.holds {
		if length >= h.Policy.Cap {
			break
		}
		length *= 2
	}
	if h.Policy.Cap > 0 {
		length = min(length, h.Policy.Cap)
	}
	h.holds++
	h.since, h.until, h.holding = facts.At, facts.At.Add(length), true
	// The evidence is spent: the next hold needs fresh stalls from the probe.
	for instance, record := range h.stalls {
		record.spent = true
		h.stalls[instance] = record
	}
}

// Holding reports whether the node refuses new work, as of the last tick observed.
func (h *StallHold) Holding() bool { return h != nil && h.holding }

// Until is when the current or most recent hold ends. Zero when none has been taken
// since a job last ran.
func (h *StallHold) Until() time.Time {
	if h == nil {
		return time.Time{}
	}
	return h.until
}
