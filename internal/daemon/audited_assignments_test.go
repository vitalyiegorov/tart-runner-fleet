package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scalesetaudit"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

// GitHub leaves a job for five minutes with a runner that died, and the set reads
// zero assigned meanwhile (measured, ADR 0115). Canceling the run then would end
// a job that GitHub is about to hand out again.
func TestAZeroAssignmentCountsOnceItHasStood(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	start := now
	health, err := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{Profiles: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeAuditClient{}
	auditor := parkedScaleSetAuditor{config: auditConfig(), key: githubscaleset.NewPrivateKeySecret("pem"),
		open:     func(githubscaleset.GitHubAppAdminConfig) (scalesetaudit.Client, error) { return client, nil },
		interval: 15 * time.Minute, health: health, now: func() time.Time { return now }}
	ingester := &restQueueIngester{health: health, interval: time.Minute, auditInterval: 15 * time.Minute}
	for _, step := range []struct {
		name     string
		after    time.Duration
		assigned int
		failed   bool
		unread   bool // the job list failed, so nobody asked for the audit
		usable   bool
		since    time.Duration // of the reading the zero stands since
	}{
		{name: "first zero", after: 0},
		{name: "zero for five minutes", after: 5 * time.Minute},
		{name: "zero for longer", after: 6 * time.Minute, usable: true},
		{name: "work counts at once", after: 7 * time.Minute, assigned: 1, usable: true},
		{name: "zero again", after: 8 * time.Minute, since: 8 * time.Minute},
		{name: "stood again", after: 14 * time.Minute, usable: true, since: 8 * time.Minute},
		{name: "work that nobody read", after: 15 * time.Minute, assigned: 1, unread: true},
		{name: "zero after it", after: 16 * time.Minute, since: 16 * time.Minute},
		{name: "stood after it", after: 22 * time.Minute, usable: true, since: 16 * time.Minute},
		{name: "since the latest that is old enough", after: 28 * time.Minute, usable: true, since: 22 * time.Minute},
		{name: "an audit that failed", after: 29 * time.Minute, failed: true, unread: true},
		{name: "zero after the gap", after: 35 * time.Minute, since: 35 * time.Minute},
	} {
		now = start.Add(step.after)
		client.listErr = nil
		if step.failed {
			client.listErr = errors.New("GitHub is down")
		}
		client.listed = []githubscaleset.ScaleSetSummary{{ID: 2, Name: "trf-small",
			Statistics: &githubscaleset.ScaleSetStatistics{AssignedJobs: step.assigned}}}
		if err := auditor.audit(context.Background(), now); (err != nil) != step.failed {
			t.Fatalf("%s: %v", step.name, err)
		}
		if step.unread {
			continue
		}
		rows := ingester.auditedAssignments(now)
		if len(rows) != 1 || rows[0].Assigned != step.assigned || rows[0].Fresh != step.usable {
			t.Fatalf("%s: %+v", step.name, rows)
		}
		if step.assigned == 0 && !rows[0].UnassignedSince.Equal(start.Add(step.since)) {
			t.Fatalf("%s: a zero since %s", step.name, rows[0].UnassignedSince)
		}
	}
	if rows := ingester.auditedAssignments(start.Add(2 * time.Hour)); rows != nil {
		t.Fatalf("a stale audit says nothing: %+v", rows)
	}
}

// An audit takes time, and nobody knows when in it GitHub counted. Two audits are
// as far apart as the first one's end and the second one's start.
func TestASlowAuditDoesNotAgeAZero(t *testing.T) {
	start := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	set := scalesetaudit.ScaleSet{Scope: "owner", ID: 2}
	result := scalesetaudit.Result{ScaleSets: []scalesetaudit.ScaleSet{set}}
	first, second := start.Add(20*time.Second), start.Add(takeBack+20*time.Second)
	readings := trackUnassigned(nil, result, start, first)
	readings = trackUnassigned(readings, result, second, second)
	third := second.Add(time.Second)
	if rows := scaleSetMetrics(result, readings, false); !rows[0].UnassignedSince.Equal(first) || second.Sub(first) > takeBack {
		t.Fatalf("zero since %s, want the first audit's end %s", rows[0].UnassignedSince, first)
	}
	readings = trackUnassigned(readings, result, second.Add(takeBack), third.Add(takeBack))
	if since := readings[scalesetaudit.Key{Scope: "owner", ID: 2}][0]; !since.Equal(first) {
		t.Fatalf("an audit that starts within the five minutes moved the run's start to %s", since)
	}
}
