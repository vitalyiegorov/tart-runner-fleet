package telemetry

import (
	"context"
	"net/http"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// FailedJobsReader is the daemon's read of the jobs that ended at or after since without success, newest
// first, with whether there were more than adminapi.MaxFailedJobs.
type FailedJobsReader interface {
	FailedJobs(context.Context, time.Time) ([]adminapi.FailedJob, bool, error)
}

func failedJobsHandler(health *Health, reader FailedJobsReader) http.HandlerFunc {
	return windowHandler(health, "failed_jobs_unavailable", func(ctx context.Context, since, now time.Time) (any, error) {
		jobs, truncated, err := reader.FailedJobs(ctx, since)
		return adminapi.FailedJobsEnvelope{APIVersion: adminapi.APIVersion, Kind: adminapi.FailedJobsKind, GeneratedAt: now,
			Data: adminapi.FailedJobs{Since: since, Truncated: truncated, Jobs: jobs}}, err
	})
}
