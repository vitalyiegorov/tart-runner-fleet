package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

type fakeRuns struct {
	lost  map[int64]map[string]githubscaleset.RunnerJob
	err   error
	reads *int
}

func (r fakeRuns) LostJobs(_ context.Context, _ githubscaleset.Repository, run int64) (map[string]githubscaleset.RunnerJob, error) {
	*r.reads++
	if r.err != nil || *r.reads == 1 {
		return nil, errors.Join(errors.New("stream error"), r.err)
	}
	if lost, ok := r.lost[run]; ok {
		return lost, nil
	}
	return nil, &githubscaleset.APIError{Kind: githubscaleset.NotFound}
}

var lostJobsEnd = time.Date(2026, 12, 28, 7, 17, 20, 0, time.UTC)

func lostJobsDeps(t *testing.T, runs fakeRuns, failed ...adminapi.FailedJob) dependencies {
	configuration := encodedFleetConfig(t)
	for index := range failed {
		failed[index].EndedAt = lostJobsEnd.Add(time.Minute) // the node hears of it later
		if failed[index].Repo == "" {
			failed[index].Repo = "owner/repo"
		}
	}
	deps := trafficDeps(fakeClient{failedJobs: adminapi.FailedJobsEnvelope{Data: adminapi.FailedJobs{
		Since: lostJobsEnd.Add(-336 * time.Hour), Truncated: true, Jobs: failed}}})
	deps.openConfig = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(configuration)), nil }
	deps.loadPrivateKey = func(context.Context, string, string, string) (*githubscaleset.PrivateKeySecret, error) {
		return githubscaleset.NewPrivateKeySecret("pem"), nil
	}
	deps.openRunReader = func(cfg githubscaleset.GitHubAppAdminConfig) (runReader, error) {
		if cfg.GitHubConfigURL != "https://github.com/owner/repo" || cfg.InstallationID != 7 || cfg.ClientID != "client" {
			t.Errorf("opened %+v", cfg)
		}
		return runs, nil
	}
	return deps
}

func runLost(deps dependencies, args ...string) (string, int) {
	var stdout, stderr bytes.Buffer
	code := executeWith(context.Background(), append([]string{"lost-jobs"}, args...), &stdout, &stderr, deps)
	return stdout.String() + stderr.String(), code
}

func TestLostJobsAreTheOnesGitHubGaveUpOn(t *testing.T) {
	reads, before := 0, lostJobsEnd.Add(-10*time.Minute)
	gaveUp := githubscaleset.RunnerJob{Conclusion: "failure", GaveUp: lostJobsEnd}
	forced := githubscaleset.RunnerJob{Conclusion: "cancelled", GaveUp: lostJobsEnd}
	deps := lostJobsDeps(t, fakeRuns{reads: &reads, lost: map[int64]map[string]githubscaleset.RunnerJob{
		1: {"trf-died": gaveUp, "trf-frozen": gaveUp},
		2: {"trf-too-long": gaveUp, "trf-blind": gaveUp, "trf-long-ago": {Conclusion: "failure", GaveUp: lostJobsEnd.Add(-400 * time.Hour)}},
		3: {"": {Conclusion: "cancelled"}, "trf-fine": {Conclusion: "failure"}, "trf-running": {}},
		6: {"": forced}, 7: {"trf-forced": forced, "trf-forced-unheard": forced, "trf-died-first": forced}, 8: {"": {}}}},
		adminapi.FailedJob{RunID: 1, Job: "iOS tests", Result: "failed", Instance: "trf-died", Drain: "stopped_recovery", DrainedAt: before},
		adminapi.FailedJob{RunID: 1, Job: "Android tests", Result: "failed", Instance: "trf-frozen", Drain: "occupancy_budget"}, // began at an unknown time
		adminapi.FailedJob{RunID: 2, Job: "snapshot", Result: "failed", Instance: "trf-too-long", Drain: "occupancy_budget", DrainedAt: before},
		adminapi.FailedJob{RunID: 2, Job: "blind node", Result: "unknown", Instance: "trf-blind", Drain: "occupancy_budget", DrainedAt: lostJobsEnd.Add(time.Hour)},
		adminapi.FailedJob{RunID: 2, Job: "lost while the node was offline", Result: "failed", Instance: "trf-long-ago"},
		adminapi.FailedJob{RunID: 3, Job: "red test", Result: "failed", Instance: "trf-fine", Drain: "stopped_recovery", DrainedAt: before},
		adminapi.FailedJob{RunID: 4, Job: "deleted run", Result: "failed", Instance: "trf-x"},
		adminapi.FailedJob{RunID: 5, Job: "other repository", Repo: "owner/repo-two", Result: "failed", Instance: "trf-y"},
		adminapi.FailedJob{RunID: 3, Job: "missing from the answer", Result: "unknown", Instance: "trf-z"},
		adminapi.FailedJob{RunID: 3, Job: "no runner was ever named", Result: "unknown"},
		adminapi.FailedJob{RunID: 6, Job: "waited", Result: "canceled"},
		adminapi.FailedJob{RunID: 6, Job: "failed beside it on a runner never named", Result: "failed"},
		// Budgie run 51670566527: a person forced its end, and the runner had been fine.
		adminapi.FailedJob{RunID: 7, Job: "forced", Result: "canceled", Instance: "trf-forced", Drain: "event", DrainedAt: lostJobsEnd.Add(time.Second)},
		adminapi.FailedJob{RunID: 7, Job: "forced, but the node never heard", Result: "unknown", Instance: "trf-forced-unheard"},
		adminapi.FailedJob{RunID: 7, Job: "no runner on either side", Result: "canceled"},
		adminapi.FailedJob{RunID: 3, Job: "not ended at GitHub", Result: "canceled", Instance: "trf-running"},
		adminapi.FailedJob{RunID: 3, Job: "still runs on another node", Result: "unknown", Instance: "trf-running", Elsewhere: true},
		adminapi.FailedJob{RunID: 7, Job: "died first", Result: "canceled", Instance: "trf-died-first", Drain: "stopped_recovery", DrainedAt: before},
		// Budgie run 52214592414: GitHub took the job back, and another runner passed it.
		adminapi.FailedJob{RunID: 7, Job: "given to another runner", Result: "canceled", Instance: "trf-not-started"},
		adminapi.FailedJob{RunID: 3, Job: "cancelled in the queue", Result: "canceled", Instance: "trf-not-started"},
		adminapi.FailedJob{RunID: 6, Job: "taken back, and perhaps the one that waited", Result: "canceled", Instance: "trf-not-started"},
		adminapi.FailedJob{RunID: 8, Job: "taken back, and perhaps the one that still waits", Result: "canceled", Instance: "trf-not-started"},
		adminapi.FailedJob{RunID: 4, Job: "deleted and canceled", Result: "canceled", Instance: "trf-w"})
	output, code := runLost(deps)
	if code != exitSuccess {
		t.Fatalf("exit %d: %s", code, output)
	}
	got := strings.Join(strings.Fields(output), " ")
	for _, want := range []string{
		"only the newest 1500 failed jobs were checked", "10 failed jobs could not be checked",
		"9 jobs lost since 2026-12-14T07:17:20Z, 6 because of the fleet",
		"2026-12-28T07:17:20Z yes stopped_recovery failed iOS tests https://github.com/owner/repo/actions/runs/1",
		"yes runner_silent failed Android tests", "no occupancy_budget failed snapshot", "yes runner_silent unknown blind node", "yes never_started canceled waited", "yes runner_silent failed lost while the node was offline",
		"no canceled canceled forced", "no canceled unknown forced, but the node never heard", "yes stopped_recovery canceled died first",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report does not say %q:\n%s", want, output)
		}
	}
	if strings.Contains(got, "red test") || reads != 8 {
		t.Errorf("an ordinary failure is not a lost job, a dropped connection is tried again, and a run is read once; %d reads:\n%s", reads, output)
	}
	output, code = runLost(deps, "--output", "json")
	var report lostJobs
	if err := json.Unmarshal([]byte(output), &report); err != nil || code != exitSuccess || report.Unchecked != 10 ||
		len(report.Jobs) != 9 || !report.Jobs[0].FleetCaused || report.Jobs[0].Instance != "trf-died" {
		t.Fatalf("exit %d, %v: %s", code, err, output)
	}
	if output, _ := runLost(lostJobsDeps(t, fakeRuns{reads: &reads})); !strings.HasSuffix(output, "0 jobs lost since 2026-12-14T07:17:20Z, 0 because of the fleet\n") {
		t.Fatalf("a clean window = %q", output)
	}
}

// A report that could not ask is not a clean record.
func TestLostJobsFailsWhenItCannotAsk(t *testing.T) {
	failure := errors.New("down")
	reads := 0
	job := adminapi.FailedJob{RunID: 1, Instance: "trf-a"}
	for name, test := range map[string]struct {
		change func(*dependencies)
		args   []string
		code   int
	}{
		"window":  {func(*dependencies) {}, []string{"--since", "800h"}, exitUsage},
		"grammar": {func(*dependencies) {}, []string{"extra"}, exitUsage},
		"config": {func(d *dependencies) {
			d.openConfig = func(string) (io.ReadCloser, error) { return nil, failure }
		}, nil, exitFailure},
		"endpoint": {func(d *dependencies) {
			d.newClient = func(string, time.Duration) (apiClient, error) { return nil, failure }
		}, nil, exitUnavailable},
		"daemon": {func(d *dependencies) {
			d.newClient = func(string, time.Duration) (apiClient, error) { return fakeClient{err: failure}, nil }
		}, nil, exitUnavailable},
		"key": {func(d *dependencies) {
			d.loadPrivateKey = func(context.Context, string, string, string) (*githubscaleset.PrivateKeySecret, error) {
				return nil, failure
			}
		}, nil, exitUnavailable},
		"scope": {func(d *dependencies) {
			d.openRunReader = func(githubscaleset.GitHubAppAdminConfig) (runReader, error) { return nil, failure }
		}, nil, exitUnavailable},
		"GitHub": {func(d *dependencies) {
			d.openRunReader = func(githubscaleset.GitHubAppAdminConfig) (runReader, error) {
				return fakeRuns{err: failure, reads: &reads}, nil
			}
		}, nil, exitUnavailable},
	} {
		deps := lostJobsDeps(t, fakeRuns{reads: &reads}, job)
		test.change(&deps)
		if output, code := runLost(deps, test.args...); code != test.code {
			t.Errorf("%s: exit %d, want %d: %s", name, code, test.code, output)
		}
	}
	if code := executeWith(context.Background(), []string{"lost-jobs", "-o", "json"}, errorWriter{}, io.Discard,
		lostJobsDeps(t, fakeRuns{reads: &reads})); code == exitSuccess {
		t.Error("a broken stdout must not exit 0")
	}
	if reader, err := defaultDependencies().openRunReader(githubscaleset.GitHubAppAdminConfig{}); err == nil {
		t.Errorf("an empty scope opened %v", reader)
	}
}
