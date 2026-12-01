package telemetry

import (
	"strings"
	"testing"
)

// The OOM-protection check is issue #548's doctor row: whether the host OOM
// killer ranks this node's container guests below every root-owned process.
// The root-level setup is applied by hand on each Linux host (ADR 0104), so
// the lapse has to be visible from the node rather than remembered.

func oomEnvelope(snapshot Snapshot) (*int, bool, []string) {
	envelope := statusEnvelope(snapshot, "v", "authority", HealthResult{OK: true}, HealthResult{OK: true},
		HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true},
		HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true})
	check := envelope.Data.EffectiveOOMProtectionCheck()
	if envelope.Data.OOMProtection == nil {
		return nil, check.OK, check.Reasons
	}
	return envelope.Data.OOMProtection.GuestOOMScoreAdj, check.OK, check.Reasons
}

func TestOOMProtectionPassesUnpublishedAndOnANodeWithNoContainerGuests(t *testing.T) {
	health := drainHealth(t)
	if result := health.OOMProtection(); !result.OK {
		t.Fatalf("an unpublished posture failed the check: %v", result.Reasons)
	}
	if _, ok, _ := oomEnvelope(health.Snapshot()); !ok {
		t.Fatal("an older daemon's silence became a measured failure")
	}
	health.SetOOMProtection(OOMProtectionMetric{GuestOOMScoreAdj: 200, Measured: true})
	if result := health.OOMProtection(); !result.OK {
		t.Fatalf("a node with no container guests failed the check: %v", result.Reasons)
	}
	if snapshot := health.Snapshot(); snapshot.OOMProtection == nil {
		t.Fatal("the published posture never reached the snapshot")
	}
}

func TestOOMProtectionFailsWhileGuestsRankAboveRootServices(t *testing.T) {
	health := drainHealth(t)
	health.SetOOMProtection(OOMProtectionMetric{RunsContainerGuests: true, GuestOOMScoreAdj: 200, Measured: true})
	result := health.OOMProtection()
	if result.OK || len(result.Reasons) != 1 {
		t.Fatalf("guests at 200 passed the check: %v", result)
	}
	for _, want := range []string{"oom_score_adj 200", "deploy/oom-protection/oom-protection.sh", "ADR 0104"} {
		if !strings.Contains(result.Reasons[0], want) {
			t.Fatalf("reason %q does not name %q", result.Reasons[0], want)
		}
	}
	adj, ok, _ := oomEnvelope(health.Snapshot())
	if ok || adj == nil || *adj != 200 {
		t.Fatalf("the versioned surface reported ok=%v adj=%v", ok, adj)
	}
	// Zero is the root services' own value: parity, not protection.
	health.SetOOMProtection(OOMProtectionMetric{RunsContainerGuests: true, Measured: true})
	if result := health.OOMProtection(); result.OK {
		t.Fatal("guests at 0 passed the check")
	}
}

func TestOOMProtectionPassesOnceGuestsRankBelowRootServices(t *testing.T) {
	health := drainHealth(t)
	health.SetOOMProtection(OOMProtectionMetric{RunsContainerGuests: true, GuestOOMScoreAdj: -416, Measured: true})
	if result := health.OOMProtection(); !result.OK {
		t.Fatalf("guests at -416 failed the check: %v", result.Reasons)
	}
	adj, ok, _ := oomEnvelope(health.Snapshot())
	if !ok || adj == nil || *adj != -416 {
		t.Fatalf("the versioned surface reported ok=%v adj=%v", ok, adj)
	}
}

// An adjustment the daemon could not read is unknown, never protected and
// never an empty value (AGENTS.md rule 4).
func TestOOMProtectionFailsWhenTheAdjustmentIsUnreadable(t *testing.T) {
	health := drainHealth(t)
	health.SetOOMProtection(OOMProtectionMetric{RunsContainerGuests: true})
	result := health.OOMProtection()
	if result.OK || !strings.Contains(result.Reasons[0], "could not read") {
		t.Fatalf("an unread adjustment rendered as %v", result)
	}
	adj, ok, _ := oomEnvelope(health.Snapshot())
	if ok || adj != nil {
		t.Fatalf("an unread adjustment was published as ok=%v adj=%v", ok, adj)
	}
}
