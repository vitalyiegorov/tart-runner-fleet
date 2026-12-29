package daemon

import (
	"context"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type failedJobsStore interface {
	FailedJobs(context.Context, time.Time, int) ([]operations.FailedJob, error)
}

// failedJobsReader is telemetry.FailedJobsReader over the store.
type failedJobsReader struct{ Store failedJobsStore }

func (r failedJobsReader) FailedJobs(ctx context.Context, since time.Time) ([]adminapi.FailedJob, bool, error) {
	records, err := r.Store.FailedJobs(ctx, since, adminapi.MaxFailedJobs+1)
	if err != nil {
		return nil, false, err
	}
	truncated := len(records) > adminapi.MaxFailedJobs
	if truncated {
		records = records[:adminapi.MaxFailedJobs]
	}
	jobs := make([]adminapi.FailedJob, 0, len(records))
	for _, record := range records {
		job := adminapi.FailedJob{EndedAt: record.EndedAt, Repo: record.Repo, RunID: record.RunID, Job: record.Name,
			Result: record.Result, Instance: record.InstanceID, DrainedAt: record.DrainedAt, Elsewhere: record.Elsewhere}
		if record.DrainPhase != 0 {
			job.Drain = lifecycle.DrainPhaseName(record.DrainPhase)
		}
		jobs = append(jobs, job)
	}
	return jobs, truncated, nil
}
