package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// notReady is a node whose readiness fails with the given observations.
func notReady(observations ...adminapi.Observation) adminapi.StatusEnvelope {
	status := healthyStatus()
	status.Data.Observations = append(observations, adminapi.Observation{Name: "operations", Freshness: "fresh"})
	status.Data.Ready = adminapi.Check{Reasons: []string{"critical_observation_unavailable", "successful_tick_missing"}}
	return status
}

// Issue #160: on 2026-08-04 the Mac Studio took no work for 40 minutes. The daemon
// knew why, and neither command an operator runs first said it.
func TestStatusAndDoctorSayWhyANodeIsNotReady(t *testing.T) {
	session := func(name string) adminapi.Observation {
		return adminapi.Observation{Name: name, Freshness: "unavailable", Detail: "session_create_failed cause=dns"}
	}
	const symptoms = " (critical_observation_unavailable,successful_tick_missing)"
	hung := notReady(adminapi.Observation{Name: "github-7", Freshness: "fresh", AgeSeconds: 180},
		adminapi.Observation{Name: "github-8", Freshness: "stale", AgeSeconds: 600})
	hung.Data.Ready.Reasons = []string{"critical_observation_expired"}
	for name, test := range map[string]struct {
		status adminapi.StatusEnvelope
		want   string
	}{
		"blocked plan": {notReady(adminapi.Observation{Name: "scheduler", Freshness: "stale",
			Detail: "instances unavailable: Tart inventory unavailable"}),
			"scheduler stale: instances unavailable: Tart inventory unavailable" + symptoms},
		"network outage": {notReady(session("github-1"), session("github-2"),
			adminapi.Observation{Name: "github-rest-home", Freshness: "unavailable"}),
			"2 x GitHub session unavailable: session_create_failed cause=dns; GitHub queue unavailable" + symptoms},
		"a loop that hangs":     {hung, "GitHub session stale; github-7 last renewed 3m0s ago (critical_observation_expired)"},
		"no observation failed": {notReady(), "critical_observation_unavailable,successful_tick_missing"},
	} {
		t.Run(name, func(t *testing.T) {
			var screen bytes.Buffer
			renderStatus(&screen, test.status)
			if !strings.Contains(screen.String(), "\nblocked: "+test.want+"\n") {
				t.Fatalf("status does not say %q:\n%s", test.want, screen.String())
			}
			screen.Reset()
			runDoctor(context.Background(), fakeClient{status: test.status}, "table", &screen, &screen)
			line := ""
			for _, row := range strings.Split(screen.String(), "\n") {
				if strings.Contains(row, "scheduler ready") {
					line = row
				}
			}
			if !strings.HasPrefix(line, "FAIL") || !strings.HasSuffix(strings.TrimSpace(line), " "+test.want) {
				t.Fatalf("doctor does not say %q: %q", test.want, line)
			}
		})
	}
}

// A node can be ready and still refuse every job. The header alone then reads as
// health.
func TestStatusSaysWhenAReadyNodeAdmitsNothing(t *testing.T) {
	status := healthyStatus()
	reason := "node is admitting no work: cpu pressure (load 15.88, ceiling 11.00)"
	status.Data.AdmissionCheck = &adminapi.Check{Reasons: []string{reason}}
	var screen bytes.Buffer
	renderStatus(&screen, status)
	if !strings.Contains(screen.String(), "\n"+reason+"\n") {
		t.Fatalf("status hides the refusal:\n%s", screen.String())
	}
}
