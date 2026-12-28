package operations

import "time"

// QueuedJobLimit is how long GitHub lets a job wait for a self-hosted runner before
// it cancels it. The minute allows for the two clocks.
const QueuedJobLimit = 24*time.Hour - time.Minute

// FailedJob is a job that is not known to have passed: it ended on this node
// without success, its runner is gone and no result ever arrived, or no runner took
// it in time. It is a candidate for a lost job; GitHub says which of them are
// (ADR 0113).
type FailedJob struct {
	Repo   string
	RunID  int64
	Name   string
	Result string
	// InstanceID and DrainPhase name the runner and why the node ended it. Both are
	// zero for a job that never got one.
	InstanceID string
	DrainPhase int
	EndedAt    time.Time
}
