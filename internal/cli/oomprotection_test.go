package cli

import (
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// Issue #548: whether the host OOM killer ranks this node's container guests
// below root-owned processes is a doctor row, because the root-level setup is
// applied by hand on each Linux host (ADR 0104).

func TestDoctorFailsWhenContainerGuestsAreNotProtectedFromTheHostOOMKiller(t *testing.T) {
	const reason = "guests run at oom_score_adj 200: OOM protection is missing"
	adj := 200
	status := healthyStatus()
	status.Data.OOMProtection = &adminapi.OOMProtection{RunsContainerGuests: true, GuestOOMScoreAdj: &adj}
	status.Data.OOMProtectionCheck = &adminapi.Check{Reasons: []string{reason}}
	assertDoctorNames(t, status, "oom protection", "OOM protection is missing")
}

func TestDoctorPassesAndStatesTheGuestsAdjustment(t *testing.T) {
	adj, required := -239, -239
	status := healthyStatus()
	status.Data.OOMProtection = &adminapi.OOMProtection{RunsContainerGuests: true, GuestOOMScoreAdj: &adj,
		RequiredOOMScoreAdj: &required}
	status.Data.OOMProtectionCheck = &adminapi.Check{OK: true}
	assertDoctorPasses(t, status, "oom protection")
	if got := oomProtectionDetail(status.Data, adminapi.Check{OK: true}); got != "guests run at oom_score_adj -239 (needs -239 or lower)" {
		t.Fatalf("protected node rendered as %q", got)
	}
}

func TestDoctorSaysWhyOOMProtectionDoesNotApply(t *testing.T) {
	status := healthyStatus()
	assertDoctorPasses(t, status, "oom protection")
	if got := oomProtectionDetail(status.Data, adminapi.Check{OK: true}); got != "not reported by this daemon" {
		t.Fatalf("older daemon rendered as %q", got)
	}
	status.Data.OOMProtection = &adminapi.OOMProtection{}
	if got := oomProtectionDetail(status.Data, adminapi.Check{OK: true}); !strings.Contains(got, "not applicable") {
		t.Fatalf("a node with no container guests rendered as %q", got)
	}
}
