package operations

import "time"

// FailedJob is a job that ended on this node without success, or that GitHub
// cancelled because no runner took it. It is a candidate for a lost job; GitHub
// says which of them are (ADR 0113).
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
