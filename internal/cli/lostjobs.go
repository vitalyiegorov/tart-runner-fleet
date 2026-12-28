package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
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
	SilentRunners(ctx context.Context, repo githubscaleset.Repository, runID int64) (map[string]bool, error)
}

type lostJobs struct {
	Since     time.Time `json:"since"`
	Truncated bool      `json:"truncated"`
	// Unchecked counts the failed jobs whose run GitHub no longer has, or whose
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
	silent := map[string]map[string]bool{}
	for _, job := range failed.Jobs {
		if job.Instance == "" {
			report.Jobs = append(report.Jobs, lostJob{FailedJob: job, Cause: "never_started", FleetCaused: true})
			continue
		}
		scope, served := scopeOf(cfg, job.Repo)
		if !served {
			report.Unchecked++
			continue
		}
		if readers[scope.Name] == nil {
			var installation int64
			for _, candidate := range cfg.GitHub.Installations {
				if candidate.Name == scope.Installation {
					installation = candidate.InstallationID
				}
			}
			if readers[scope.Name], err = deps.openRunReader(githubscaleset.GitHubAppAdminConfig{GitHubConfigURL: scope.ConfigURL,
				ClientID: cfg.GitHub.App.ClientID, InstallationID: installation, PrivateKey: key}); err != nil {
				return report, fmt.Errorf("open GitHub scope %q: %w", scope.Name, err)
			}
		}
		run := fmt.Sprintf("%s/%d", job.Repo, job.RunID)
		if _, read := silent[run]; !read {
			owner, name, _ := strings.Cut(job.Repo, "/")
			runners, err := readers[scope.Name].SilentRunners(ctx, githubscaleset.Repository{Owner: owner, Name: name}, job.RunID)
			var api *githubscaleset.APIError
			if err != nil && (!errors.As(err, &api) || api.Kind != githubscaleset.NotFound) {
				return report, fmt.Errorf("read run %s: %w", run, err)
			}
			silent[run] = runners
		}
		if silent[run] == nil {
			report.Unchecked++
		} else if silent[run][job.Instance] {
			lost := lostJob{FailedJob: job, Cause: job.Drain, FleetCaused: job.Drain != "occupancy_budget"}
			if job.Drain == "" || job.Drain == "event" {
				lost.Cause = "runner_silent"
			}
			report.Jobs = append(report.Jobs, lost)
		}
	}
	return report, nil
}

// scopeOf is the configured scope whose App installation can read the repository.
func scopeOf(cfg config.Config, repo string) (config.GitHubScope, bool) {
	for _, scope := range cfg.GitHub.Scopes {
		if strings.HasPrefix(strings.ToLower("https://github.com/"+repo+"/"), strings.ToLower(strings.TrimRight(scope.ConfigURL, "/")+"/")) {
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
		fmt.Fprintf(output, "%d failed jobs could not be checked: GitHub no longer has the run, or the repository left the configuration\n", report.Unchecked)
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
