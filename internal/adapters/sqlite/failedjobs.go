package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// FailedJobs is every job that stopped at or after since and is not known to have
// passed, newest first, at most limit rows. GitHub's last word on a job can get
// lost, so a job whose instance no longer runs counts without one, and so does a
// job that failed or expired here and never had its runner named. One that another
// node's runner started counts once it has ended (ADR 0115).
func (s *Store) FailedJobs(ctx context.Context, since time.Time, limit int) ([]operations.FailedJob, error) {
	if limit <= 0 {
		return nil, operations.ErrInvalid
	}
	rows, err := s.dbQuery(ctx, "jobs.failed", `SELECT d.owner||'/'||d.repository,d.workflow_run_id,d.display_name,
			COALESCE(NULLIF(d.result,''),'unknown'),d.runner_name,COALESCE(i.drain_phase,0),COALESCE(o.drained,0),
			MAX(d.updated_at,COALESCE(i.updated_at,0)) AS ended
		FROM runner_demands d LEFT JOIN instances i ON i.id=d.runner_name
		LEFT JOIN (SELECT resource_id,MAX(created_at) AS drained FROM operations WHERE kind=? GROUP BY resource_id) o
			ON o.resource_id=i.id
		WHERE ended>=? AND d.result<>'succeeded' AND CASE
			WHEN d.runner_name='' THEN (d.status_rank=? AND d.result<>'canceled')
				OR (d.expired_at>0 AND (d.status_rank IN (?,?) OR d.runner_request_id>=?))
				OR (d.queue_time>0 AND d.updated_at-COALESCE(NULLIF(d.first_queue_time,0),d.queue_time)>=?)
			WHEN d.status_rank=? THEN i.state<>?
			ELSE d.status_rank=? END
		ORDER BY ended DESC LIMIT ?`, lifecycle.OperationDrain, since.UTC().UnixNano(), demandRank(operations.DemandJobCompleted),
		demandRank(operations.DemandJobAssigned), demandRank(operations.DemandJobStarted), operations.PreassignedRequestIDFloor, int64(operations.QueuedJobLimit), demandRank(operations.DemandJobStarted),
		operations.StateRunning, demandRank(operations.DemandJobCompleted), limit)
	if err != nil {
		return nil, fmt.Errorf("query failed jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	jobs := []operations.FailedJob{}
	for rows.Next() {
		var job operations.FailedJob
		if err := rows.Scan(&job.Repo, &job.RunID, &job.Name, &job.Result, &job.InstanceID, &job.DrainPhase,
			(*nanosTime)(&job.DrainedAt), (*nanosTime)(&job.EndedAt)); err != nil {
			return nil, fmt.Errorf("scan failed job: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read failed jobs: %w", err)
	}
	return jobs, nil
}
