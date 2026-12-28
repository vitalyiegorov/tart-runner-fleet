package githubscaleset

import (
	"context"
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

// LostJobs names the runners of a run, over all its attempts, whose job GitHub gave
// up on: it ended the job while the runner still had steps to report. Such a step
// stays unfinished, or ends after the job did when the runner comes back and
// uploads what it has. A runner that died at once reported no step at all. The
// minute allows for the clocks of GitHub and the runner. The empty name stands for
// a job that no runner took in time.
func (o *Observer) LostJobs(ctx context.Context, repo Repository, runID int64) (map[string]bool, error) {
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
	lost := map[string]bool{}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=all&per_page=100", url.PathEscape(repo.Owner),
		url.PathEscape(repo.Name), runID)
	err := o.pages(ctx, path, &page, func() {
		for _, job := range page.Jobs {
			if job.RunnerName == "" {
				if job.CompletedAt.Sub(job.CreatedAt) >= operations.QueuedJobLimit {
					lost[""] = true
				}
				continue
			}
			if job.Conclusion == "failure" && len(job.Steps) == 0 {
				lost[job.RunnerName] = true
			}
			for _, step := range job.Steps {
				if step.CompletedAt.IsZero() || step.CompletedAt.After(job.CompletedAt.Add(time.Minute)) {
					lost[job.RunnerName] = true
				}
			}
		}
		page.Jobs = nil
	})
	if err != nil {
		return nil, err
	}
	return lost, nil
}
