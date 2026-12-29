package adminapi

import (
	"context"
	"time"
)

// FailedJobsPath serves the jobs that ended on this node without success, which
// `fleet lost-jobs` checks with GitHub (ADR 0113). An older daemon answers 404,
// never an empty list.
const (
	FailedJobsPath = "/v1/failed-jobs"
	FailedJobsKind = "FailedJobs"
	// MaxFailedJobs bounds one response under MaxResponseBytes.
	MaxFailedJobs = 1500
)

type FailedJobsEnvelope struct {
	APIVersion  string     `json:"apiVersion"`
	Kind        string     `json:"kind"`
	GeneratedAt time.Time  `json:"generatedAt"`
	Data        FailedJobs `json:"data"`
}

type FailedJobs struct {
	Since time.Time `json:"since"`
	// Truncated means the window held more than MaxFailedJobs; Jobs has the newest.
	Truncated bool        `json:"truncated"`
	Jobs      []FailedJob `json:"jobs"`
}

type FailedJob struct {
	EndedAt time.Time `json:"endedAt"`
	Repo    string    `json:"repo"`
	RunID   int64     `json:"runId"`
	Job     string    `json:"job"`
	Result  string    `json:"result"`
	// Instance is empty for a job that no runner took.
	Instance string `json:"instance,omitempty"`
	// Drain is the drain phase that ended the runner; "event" is the ordinary one.
	Drain string `json:"drain,omitempty"`
	// DrainedAt is when that drain began.
	DrainedAt time.Time `json:"drainedAt,omitzero"`
	// Elsewhere reports that the runner is another node's, which ran a job that
	// waited here (ADR 0115). Such a job may still be running.
	Elsewhere bool `json:"elsewhere,omitempty"`
}

// FailedJobs reads the jobs that ended without success in the last window.
func (c *Client) FailedJobs(ctx context.Context, window time.Duration) (FailedJobsEnvelope, error) {
	var failed FailedJobsEnvelope
	if err := c.getWindow(ctx, FailedJobsPath, window, &failed); err != nil {
		return FailedJobsEnvelope{}, err
	}
	if failed.APIVersion != APIVersion || failed.Kind != FailedJobsKind {
		return FailedJobsEnvelope{}, ErrInvalidResponse
	}
	return failed, nil
}
