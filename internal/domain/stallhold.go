package domain

import "time"

// StalledAssignment is one instance the scheduler is reclaiming because its runner
// sat registered for a job past the assignment deadline and never started it.
type StalledAssignment struct {
	Instance string
	Demand   DemandKey
}

// StallHoldPolicy bounds the stalled-assignment hold (issue #558).
type StallHoldPolicy struct {
	MinDemands int
	Window     time.Duration
	Base, Cap  time.Duration
}

// StalledAssignmentHold is the fleet's policy.
var StalledAssignmentHold = StallHoldPolicy{MinDemands: 2, Window: 30 * time.Minute, Base: 15 * time.Minute, Cap: time.Hour}

// StallHoldFacts is one tick's evidence.
type StallHoldFacts struct {
	At         time.Time
	Stalled    []StalledAssignment
	JobRunning bool
}

// StallHold is the node's stalled-assignment hold.
type StallHold struct {
	Policy StallHoldPolicy
}

// Observe folds one tick into the hold.
func (h *StallHold) Observe(StallHoldFacts) {}

// Holding reports whether the node refuses new work.
func (h *StallHold) Holding() bool { return false }

// Until is when the current hold ends.
func (h *StallHold) Until() time.Time { return time.Time{} }

// Since is when the current hold began.
func (h *StallHold) Since() time.Time { return time.Time{} }
