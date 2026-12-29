package operations

import "time"

// QueuedJobLimit is how long GitHub lets a job wait for a self-hosted runner before
// it cancels it. The minute allows for the two clocks.
const QueuedJobLimit = 24*time.Hour - time.Minute

// PreassignedRequestIDFloor starts the range of the request ids that this node gives
// a job which GitHub assigned to it without one.
const PreassignedRequestIDFloor int64 = 1 << 62

// FailedJob is a job that is not known to have passed: it ended on this node
// without success, its runner is gone and no result ever arrived, or no runner took
// it in time. It is a candidate for a lost job; GitHub says which of them are
// (ADR 0113).
type FailedJob struct {
	Repo   string
	RunID  int64
	Name   string
	Result string
	// InstanceID, DrainPhase and DrainedAt name the runner, and why and when the node
	// began to end it. They are zero for a job that never got one.
	InstanceID string
	DrainPhase int
	DrainedAt  time.Time
	// Elsewhere reports a runner that never had a guest on this node.
	Elsewhere bool
	EndedAt   time.Time
}
