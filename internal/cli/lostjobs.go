package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
)

// runReader reads one run at GitHub.
type runReader interface {
	LostJobs(ctx context.Context, repo githubscaleset.Repository, runID int64) (map[string]githubscaleset.RunnerJob, error)
}

type lostJobs struct {
	Since     time.Time `json:"since"`
	Truncated bool      `json:"truncated"`
	// Unchecked counts the failed jobs that GitHub no longer has or has not ended yet,
	// those whose runner this node never learned or GitHub does not name, and those whose
	// repository is not in the configuration any more.
	Unchecked int       `json:"unchecked"`
	Jobs      []lostJob `json:"jobs"`
}

type lostJob struct {
	adminapi.FailedJob
	Cause       string `json:"cause"`
	FleetCaused bool   `json:"fleetCaused"`
}

// runLostJobs is `fleet lost-jobs`: the jobs GitHub gave up on because it stopped
// hearing from their runner, and whether the fleet is to blame (ADR 0113). The
// daemon names the jobs that failed here, and GitHub says which of them were lost.
func runLostJobs(ctx context.Context, connectionArgs, args []string, stdout, stderr io.Writer, deps dependencies) int {
	flags := flag.NewFlagSet("fleet lost-jobs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	since := flags.Duration("since", 14*24*time.Hour, "window to report, at most 720h")
	configPath := flags.String("config", hostpaths.Default().ConfigPath, "fleet configuration, for access to GitHub")
	opts, code := parseRemoteInto(flags, append(connectionArgs, args...), stderr)
	if code != exitSuccess {
		return code
	}
	if *since <= 0 || *since > adminapi.MaxReportWindow {
		fmt.Fprintln(stderr, "invalid --since: use a duration between 0 and 720h")
		return exitUsage
	}
	cfg, code := readConfig(*configPath, stderr, deps)
	if code != exitSuccess {
		return code
	}
	client, err := deps.newClient(opts.endpoint, opts.timeout)
	if err != nil {
		fmt.Fprintf(stderr, "connect: %v\n", err)
		return exitUnavailable
	}
	failed, err := client.FailedJobs(ctx, *since)
	if err != nil {
		return remoteError(stderr, err)
	}
	report, err := findLostJobs(ctx, cfg, failed.Data, deps)
	if err != nil {
		fmt.Fprintf(stderr, "ask GitHub about the failed jobs: %v\n", err)
		return exitUnavailable
	}
	if opts.output == "json" {
		if err := writeJSON(stdout, report); err != nil {
			return remoteError(stderr, err)
		}
		return exitSuccess
	}
	renderLostJobs(stdout, report)
	return exitSuccess
}

func findLostJobs(ctx context.Context, cfg config.Config, failed adminapi.FailedJobs, deps dependencies) (lostJobs, error) {
	report := lostJobs{Since: failed.Since, Truncated: failed.Truncated, Jobs: []lostJob{}}
	key, err := deps.loadPrivateKey(ctx, cfg.GitHub.App.KeychainService, cfg.GitHub.App.KeychainAccount, cfg.GitHub.App.PrivateKeyFile)
	if err != nil {
		return report, fmt.Errorf("load GitHub App key: %w", err)
	}
	defer key.Destroy()
	readers := map[string]runReader{}
	runs := map[string]map[string]githubscaleset.RunnerJob{}
	for _, job := range failed.Jobs {
		scope, served := scopeOf(cfg, job.Repo)
		if !served {
			report.Unchecked++
			continue
		}
		if readers[scope.Installation] == nil {
			var installation int64
			for _, candidate := range cfg.GitHub.Installations {
				if strings.EqualFold(candidate.Name, scope.Installation) {
					installation = candidate.InstallationID
				}
			}
			if readers[scope.Installation], err = deps.openRunReader(githubscaleset.GitHubAppAdminConfig{GitHubConfigURL: scope.ConfigURL,
				ClientID: cfg.GitHub.App.ClientID, InstallationID: installation, PrivateKey: key}); err != nil {
				return report, fmt.Errorf("open GitHub scope %q: %w", scope.Name, err)
			}
		}
		run := fmt.Sprintf("%s/%d", job.Repo, job.RunID)
		if _, read := runs[run]; !read {
			owner, name, _ := strings.Cut(job.Repo, "/")
			// One dropped connection among hundreds must not cost the whole report.
			for try := 1; ; try++ {
				jobs, err := readers[scope.Installation].LostJobs(ctx, githubscaleset.Repository{Owner: owner, Name: name}, job.RunID)
				var api *githubscaleset.APIError
				if err == nil || errors.As(err, &api) && api.Kind == githubscaleset.NotFound {
					runs[run] = jobs
					break
				}
				if try == 3 {
					return report, fmt.Errorf("read run %s: %w", run, err)
				}
			}
		}
		end, named := runs[run][job.Instance]
		if job.Elsewhere && named && end.Conclusion == "" {
			continue // another node still runs it
		}
		checked := end.Conclusion != ""
		if job.Instance == "" { // such jobs share one entry, and one that failed did have a runner
			checked = checked && (job.Result == "canceled" || job.Result == "unknown" && !end.GaveUp.IsZero())
		} else if !named && job.Result == "canceled" {
			// GitHub names the runner of every job that began. It took this one back, which
			// lost nothing unless the job is the one that waits, or waited in vain, in its run.
			queued, waits := runs[run][""]
			checked = runs[run] != nil && (!waits || queued.Conclusion != "" && queued.GaveUp.IsZero())
		}
		switch {
		case !checked:
			report.Unchecked++
		case !end.GaveUp.IsZero(): // perhaps before the window, if the node was offline
			job.EndedAt = end.GaveUp
			// A drain that began after GitHub gave up, or nobody knows when, is not what lost the job.
			entry := lostJob{FailedJob: job, Cause: "runner_silent", FleetCaused: true}
			if job.Instance == "" {
				entry.Cause = "never_started"
			} else if job.Drain != "" && job.Drain != "event" && !job.DrainedAt.IsZero() && job.DrainedAt.Before(end.GaveUp) {
				entry.Cause, entry.FleetCaused = job.Drain, job.Drain != "occupancy_budget"
			} else if end.Conclusion == "cancelled" {
				// GitHub does not wait for a runner whose job a person ends by force.
				entry.Cause, entry.FleetCaused = "canceled", false
			}
			report.Jobs = append(report.Jobs, entry)
		}
	}
	return report, nil
}

// scopeOf is the configured scope whose App installation can read the repository.
func scopeOf(cfg config.Config, repo string) (config.GitHubScope, bool) {
	for _, scope := range cfg.GitHub.Scopes {
		if slices.ContainsFunc(scope.Targets, func(target string) bool { return strings.EqualFold(target, repo) }) {
			return scope, true
		}
	}
	return config.GitHubScope{}, false
}

func renderLostJobs(output io.Writer, report lostJobs) {
	if report.Truncated {
		fmt.Fprintf(output, "truncated: only the newest %d failed jobs were checked\n", adminapi.MaxFailedJobs)
	}
	if report.Unchecked > 0 {
		fmt.Fprintf(output, "%d failed jobs could not be checked: GitHub no longer has them, has not ended them yet or never named their runner, or their repository left the configuration\n", report.Unchecked)
	}
	caused := 0
	for _, job := range report.Jobs {
		if job.FleetCaused {
			caused++
		}
	}
	fmt.Fprintf(output, "%d jobs lost since %s, %d because of the fleet\n", len(report.Jobs),
		report.Since.Format(time.RFC3339), caused)
	if len(report.Jobs) == 0 {
		return
	}
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "ENDED AT\tFLEET\tCAUSE\tRESULT\tJOB\tRUN")
	for _, job := range report.Jobs {
		blame := "no"
		if job.FleetCaused {
			blame = "yes"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\thttps://github.com/%s/actions/runs/%d\n",
			job.EndedAt.Format(time.RFC3339), blame, job.Cause, job.Result, job.Job, job.Repo, job.RunID)
	}
	_ = table.Flush()
}
