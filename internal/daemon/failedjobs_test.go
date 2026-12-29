package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type failedJobsStoreFake struct {
	jobs []operations.FailedJob
	err  error
}

func (s failedJobsStoreFake) FailedJobs(context.Context, time.Time, int) ([]operations.FailedJob, error) {
	return s.jobs, s.err
}

func TestAFailedJobCarriesTheDrainThatEndedItsRunner(t *testing.T) {
	read := func(store failedJobsStoreFake) ([]adminapi.FailedJob, bool, error) {
		return failedJobsReader{Store: store}.FailedJobs(context.Background(), time.Time{})
	}
	jobs, truncated, err := read(failedJobsStoreFake{jobs: []operations.FailedJob{
		{InstanceID: "trf-a", DrainPhase: operations.DrainPhaseOccupancyBudget, DrainedAt: time.Unix(9, 0)}, {Result: "canceled", Elsewhere: true}}})
	if err != nil || truncated || len(jobs) != 2 || jobs[0].Drain != "occupancy_budget" || !jobs[0].DrainedAt.Equal(time.Unix(9, 0)) || jobs[1].Drain != "" || jobs[0].Elsewhere || !jobs[1].Elsewhere {
		t.Fatalf("FailedJobs() = %+v, %t, %v", jobs, truncated, err)
	}
	if jobs, truncated, _ := read(failedJobsStoreFake{jobs: make([]operations.FailedJob, adminapi.MaxFailedJobs+1)}); !truncated || len(jobs) != adminapi.MaxFailedJobs {
		t.Fatalf("%d jobs, truncated %t", len(jobs), truncated)
	}
	if _, _, err := read(failedJobsStoreFake{err: errors.New("locked")}); err == nil {
		t.Fatal("an unreadable store must be an error")
	}
}
