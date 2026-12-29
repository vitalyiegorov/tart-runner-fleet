package githubscaleset

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// NewRunReader is an Observer for a command that reads single runs of one scope.
func NewRunReader(c GitHubAppAdminConfig) (*Observer, error) {
	base, err := APIBaseURL(c.GitHubConfigURL)
	if err != nil {
		return nil, err
	}
	tokens, err := NewInstallationTokenSource(InstallationTokenConfig{APIBaseURL: base, ClientID: c.ClientID,
		InstallationID: c.InstallationID, PrivateKey: c.PrivateKey})
	if err != nil {
		return nil, err
	}
	return NewObserver(ObserverConfig{BaseURL: base, HTTP: http.DefaultClient, Tokens: tokens})
}

// LostJobs says for each runner of a run, over all its attempts, when GitHub gave up
// on its job, or the zero time if it did not. GitHub gave up if it ended the job while the runner still had steps to report. Such a
// step stays unfinished, or ends after the job did when the runner comes back and
// uploads what it has. A runner that died at once reported no step at all. The
// minute allows for the clocks of GitHub and the runner. The empty name stands for
// the jobs that no runner took in time. A runner whose job has not ended is left out.
//
// The report is optional work, so it stops at the reserve that CompletedRuns keeps.
func (o *Observer) LostJobs(ctx context.Context, repo Repository, runID int64) (map[string]time.Time, error) {
	if o.budget.Scarce() {
		return nil, errors.New("almost all requests of this hour are used, try again later")
	}
	var page struct {
		Jobs []struct {
			RunnerName  string    `json:"runner_name"`
			Conclusion  string    `json:"conclusion"`
			CreatedAt   time.Time `json:"created_at"`
			CompletedAt time.Time `json:"completed_at"`
			Steps       []struct {
				CompletedAt time.Time `json:"completed_at"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	lost := map[string]time.Time{}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=all&per_page=100", url.PathEscape(repo.Owner),
		url.PathEscape(repo.Name), runID)
	err := o.pages(ctx, path, &page, func() {
		for _, job := range page.Jobs {
			if job.CompletedAt.IsZero() || job.Conclusion == "skipped" {
				continue
			}
			silent := job.Conclusion == "failure" && len(job.Steps) == 0
			if job.RunnerName == "" {
				silent = job.CompletedAt.Sub(job.CreatedAt) >= operations.QueuedJobLimit
			}
			for _, step := range job.Steps {
				silent = silent || step.CompletedAt.IsZero() || step.CompletedAt.After(job.CompletedAt.Add(time.Minute))
			}
			if silent {
				lost[job.RunnerName] = job.CompletedAt
			} else if _, known := lost[job.RunnerName]; !known {
				lost[job.RunnerName] = time.Time{}
			}
		}
		page.Jobs = nil
		clear(o.cache) // a run is read once, and a report covers hundreds
	})
	if err != nil {
		return nil, err
	}
	return lost, nil
}
