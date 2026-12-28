package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// queuedJobLimit is how long GitHub lets a job wait for a self-hosted runner
// before it cancels it. The minute allows for the two clocks.
const queuedJobLimit = 24*time.Hour - time.Minute

// FailedJobs is every job that ended at or after since without success, newest
// first, at most limit rows. A job cancelled in the queue is one only when it had
// waited as long as GitHub allows.
func (s *Store) FailedJobs(ctx context.Context, since time.Time, limit int) ([]operations.FailedJob, error) {
	if limit <= 0 {
		return nil, operations.ErrInvalid
	}
	rows, err := s.dbQuery(ctx, "jobs.failed", `SELECT d.owner||'/'||d.repository,d.workflow_run_id,d.display_name,d.result,
			d.runner_name,COALESCE(i.drain_phase,0),d.updated_at
		FROM runner_demands d LEFT JOIN instances i ON i.id=d.runner_name
		WHERE d.status_rank=? AND d.result<>'succeeded' AND d.updated_at>=?
			AND (d.runner_name<>'' OR (d.queue_time>0 AND d.updated_at-d.queue_time>=?))
		ORDER BY d.updated_at DESC LIMIT ?`,
		demandRank(operations.DemandJobCompleted), since.UTC().UnixNano(), int64(queuedJobLimit), limit)
	if err != nil {
		return nil, fmt.Errorf("query failed jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	jobs := []operations.FailedJob{}
	for rows.Next() {
		var job operations.FailedJob
		if err := rows.Scan(&job.Repo, &job.RunID, &job.Name, &job.Result, &job.InstanceID, &job.DrainPhase,
			(*nanosTime)(&job.EndedAt)); err != nil {
			return nil, fmt.Errorf("scan failed job: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read failed jobs: %w", err)
	}
	return jobs, nil
}
