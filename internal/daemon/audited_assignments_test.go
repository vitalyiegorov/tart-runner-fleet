package daemon

import (
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

// GitHub leaves a job for five minutes with a runner that died, and the set reads
// zero assigned meanwhile (measured, ADR 0115). Canceling the run then would end
// a job that GitHub is about to hand out again.
func TestAZeroAssignmentCountsOnceItHasStood(t *testing.T) {
	start := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	health, _ := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{Profiles: []string{"small"}})
	ingester := &restQueueIngester{health: health, interval: time.Minute, auditInterval: 15 * time.Minute}
	for _, step := range []struct {
		name     string
		after    time.Duration
		assigned int
		usable   bool
	}{
		{"first zero", 0, 0, false},
		{"zero for five minutes", 5 * time.Minute, 0, false},
		{"zero for longer", 6 * time.Minute, 0, true},
		{"work counts at once", 7 * time.Minute, 1, true},
		{"zero again", 8 * time.Minute, 0, false},
		{"stood again", 14 * time.Minute, 0, true},
	} {
		at := start.Add(step.after)
		row := telemetry.ParkedScaleSetMetric{Scope: "owner", ScaleSetID: 2, Name: "trf-small", Assigned: step.assigned, ObservedAt: at}
		// Set IDs repeat between organizations; the busy one must not hide the other's run.
		namesake := telemetry.ParkedScaleSetMetric{Scope: "other", ScaleSetID: 2, Name: "trf-small", Assigned: 1, ObservedAt: at}
		if err := health.SetScaleSetAudit([]telemetry.ParkedScaleSetMetric{row, namesake}, nil, at); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the same reading, read twice, stands no longer
			if rows := ingester.auditedAssignments(at); len(rows) != 2 || !rows[1].Fresh || rows[0].Assigned != step.assigned || rows[0].Fresh != step.usable {
				t.Fatalf("%s: %+v", step.name, rows)
			}
		}
	}
	if rows := ingester.auditedAssignments(start.Add(2 * time.Hour)); rows != nil {
		t.Fatalf("a stale audit says nothing: %+v", rows)
	}
}
