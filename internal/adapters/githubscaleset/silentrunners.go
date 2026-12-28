package githubscaleset

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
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

// SilentRunners names the runners of a run, over all its attempts, that GitHub gave
// up on: it ended the job while the runner still had steps to report. Such a step
// stays unfinished, or ends after the job did when the runner comes back and
// uploads what it has. The minute allows for the clocks of GitHub and the runner.
func (o *Observer) SilentRunners(ctx context.Context, repo Repository, runID int64) (map[string]bool, error) {
	var page struct {
		Jobs []struct {
			RunnerName  string    `json:"runner_name"`
			CompletedAt time.Time `json:"completed_at"`
			Steps       []struct {
				CompletedAt time.Time `json:"completed_at"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	silent := map[string]bool{}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=all&per_page=100", url.PathEscape(repo.Owner),
		url.PathEscape(repo.Name), runID)
	err := o.pages(ctx, path, &page, func() {
		for _, job := range page.Jobs {
			for _, step := range job.Steps {
				if step.CompletedAt.IsZero() || step.CompletedAt.After(job.CompletedAt.Add(time.Minute)) {
					silent[job.RunnerName] = true
				}
			}
		}
		page.Jobs = nil
	})
	if err != nil {
		return nil, err
	}
	return silent, nil
}
