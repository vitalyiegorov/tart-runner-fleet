package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/membership"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

// The REST loop asks how many jobs wait in the equal set of another node, in its own
// scope only, once a job is old enough, and says so when GitHub does not answer.
func TestTheRESTLoopLooksForJobsThatWaitAtOtherNodes(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ctx := context.Background()
	for name, test := range map[string]struct {
		waited             time.Duration
		restErr, readErr   error
		stale, observeOnly bool
		asked              []int
	}{
		"a job is old enough":         {waited: 2 * time.Minute, asked: []int{1, 20}},
		"it is not":                   {waited: time.Minute},
		"GitHub does not say":         {waited: 2 * time.Minute, readErr: errors.New("down"), asked: []int{1, 20}},
		"the jobs cannot be listed":   {waited: 2 * time.Minute, restErr: errors.New("down")},
		"the last audit is too old":   {waited: 2 * time.Minute, stale: true},
		"this process has no mandate": {waited: 2 * time.Minute, observeOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "fleet.db"), sqlite.WithClock(clock))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			observer, err := githubscaleset.NewObserver(githubscaleset.ObserverConfig{BaseURL: "https://api.test",
				Repositories: []githubscaleset.Repository{{Owner: "owner", Name: "repo"}},
				Tokens:       githubscaleset.TokenSourceFunc(func(context.Context) (string, error) { return "test", nil }),
				HTTP: runtimeDoerFunc(func(req *http.Request) (*http.Response, error) {
					if test.restErr != nil {
						return nil, test.restErr
					}
					if strings.HasSuffix(req.URL.Path, "/jobs") {
						return runtimeResponse(fmt.Sprintf(`{"jobs":[{"id":42,"name":"test","status":"queued","labels":["self-hosted","linux-small"],"created_at":%q}]}`,
							now.Add(-test.waited).Format(time.RFC3339))), nil
					}
					return runtimeResponse(`{"workflow_runs":[{"id":420,"run_attempt":1,"status":"queued"}]}`), nil
				})})
			if err != nil {
				t.Fatal(err)
			}
			health, err := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{Profiles: []string{"small"}, FailureComponents: failureComponents})
			if err != nil {
				t.Fatal(err)
			}
			audited := now
			if test.stale {
				audited = now.Add(-time.Hour)
			}
			labels := []string{"self-hosted", "linux-small"}
			var sets []telemetry.ParkedScaleSetMetric
			for _, set := range []telemetry.ParkedScaleSetMetric{{Scope: "s", ScaleSetID: 1, Name: "here"}, {Scope: "s", ScaleSetID: 20, Name: "there"}, {Scope: "other", ScaleSetID: 30, Name: "elsewhere"}} {
				set.Labels, set.ObservedAt = append([]string{set.Name}, labels...), audited
				sets = append(sets, set)
			}
			if err := health.SetScaleSetAudit(sets, sets[1:], audited); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			reporter := newFailureReporter(&log, clock)
			reporter.counter = health
			var asked []int
			ingester := restQueueIngester{coordinator: app.DemandCoordinator{Store: store, Now: clock}, observer: observer, now: clock, reporter: reporter,
				bindings: []app.Binding{{Scope: "s", ScaleSetID: 1, ScaleSetLabels: append([]string{"here"}, labels...), Profile: domain.Profile{ID: "small", Route: "linux-small", Platform: domain.PlatformLinux}}},
				interval: 30 * time.Second, auditInterval: 15 * time.Minute, health: health, help: &app.Helping{},
				peerSet: func(_ context.Context, id int) (githubscaleset.ScaleSetSummary, error) {
					asked = append(asked, id)
					return githubscaleset.ScaleSetSummary{ID: id, Name: "there", Labels: labels, Statistics: &githubscaleset.ScaleSetStatistics{AssignedJobs: 1}}, test.readErr
				}}
			if test.observeOnly {
				ingester.help = nil
			}
			if _, err := ingester.IngestChanged(ctx); (err != nil) != (test.restErr != nil) {
				t.Fatal(err)
			}
			if !slices.Equal(asked, test.asked) {
				t.Fatalf("asked for the counters of %v, want %v", asked, test.asked)
			}
			if said := strings.Contains(log.String(), reasonPeerSurveyFailed) && len(health.Snapshot().ComponentFailures) == 1; said != (test.readErr != nil) {
				t.Fatalf("said %q, counted %+v", log.String(), health.Snapshot().ComponentFailures)
			}
		})
	}
}

func TestEngineTickerNamesTheJobItHelpsWith(t *testing.T) {
	var log bytes.Buffer
	ticker := engineTicker{health: reservationHealthForTest(t), reporter: newFailureReporter(&log, nil)}
	ticker.recordHelped(app.TickResult{})
	engineTicker{}.recordHelped(app.TickResult{Helped: []domain.Demand{{}}})
	if log.Len() != 0 {
		t.Fatalf("said %q about nothing", log.String())
	}
	ticker.recordHelped(app.TickResult{Helped: []domain.Demand{{Key: domain.DemandKey{Repo: "owner/repo", RunID: 420, JobID: 42}, Profile: "small", HelpsSet: 20}}})
	for _, want := range []string{"helping another node", "repo=owner/repo", "run=420", "job=42", "profile=small", "scaleSet=20"} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log misses %q: %q", want, log.String())
		}
	}
}

// A set whose session is not open lends no connection, so no guest can register with it.
func TestOnlyAnOpenSessionIsConnected(t *testing.T) {
	for name, test := range map[string]struct {
		source    *recoveringScaleSetSource
		connected bool
	}{
		"open":      {source: &recoveringScaleSetSource{source: &fakeSource{}}, connected: true},
		"deferred":  {source: &recoveringScaleSetSource{}},
		"released":  {source: &recoveringScaleSetSource{source: &fakeSource{}, released: true}},
		"closed":    {source: &recoveringScaleSetSource{source: &fakeSource{}, closed: true}},
		"withdrawn": {source: &recoveringScaleSetSource{source: &fakeSource{}, suspended: true}},
	} {
		connected := connectedAmong(map[membership.Key]yieldableSource{{Scope: "s", ID: 1}: test.source})
		if connected(app.Binding{Scope: "s", ScaleSetID: 1}) != test.connected || connected(app.Binding{Scope: "other", ScaleSetID: 1}) {
			t.Errorf("%s: connected = %t", name, !test.connected)
		}
	}
}
