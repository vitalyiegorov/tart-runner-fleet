package telemetry

import (
	"strings"
	"testing"
)

// The OOM-protection check is issue #548's doctor row: whether the host OOM
// killer ranks this node's container guests below processes at 0 or above.
// The root-level setup is applied by hand on each Linux host (ADR 0104), so
// the lapse has to be visible from the node rather than remembered.

const setupCommand = "sudo deploy/oom-protection/oom-protection.sh --unit tart-runner-fleet-authority.service 1000 16384"

// ubuntuVitalii is a podman node whose largest profile needs -239.
func ubuntuVitalii(adj int) OOMProtectionMetric {
	return OOMProtectionMetric{RunsContainerGuests: true, GuestOOMScoreAdj: adj, Measured: true,
		Target: func() (int, bool) { return -239, true }, Command: setupCommand}
}

func oomEnvelope(t *testing.T, metric *OOMProtectionMetric) (row *int, required *int, ok bool, reasons []string) {
	t.Helper()
	health := drainHealth(t)
	if metric != nil {
		health.SetOOMProtection(*metric)
	}
	envelope := statusEnvelope(health.Snapshot(), "v", "authority", HealthResult{OK: true}, HealthResult{OK: true},
		HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true},
		HealthResult{OK: true}, HealthResult{OK: true}, HealthResult{OK: true})
	check := envelope.Data.EffectiveOOMProtectionCheck()
	if envelope.Data.OOMProtection == nil {
		return nil, nil, check.OK, check.Reasons
	}
	return envelope.Data.OOMProtection.GuestOOMScoreAdj, envelope.Data.OOMProtection.RequiredOOMScoreAdj, check.OK, check.Reasons
}

func TestOOMProtectionPassesUnpublishedAndOnANodeWithNoContainerGuests(t *testing.T) {
	if _, _, ok, _ := oomEnvelope(t, nil); !ok {
		t.Fatal("an older daemon's silence became a measured failure")
	}
	if _, _, ok, reasons := oomEnvelope(t, &OOMProtectionMetric{GuestOOMScoreAdj: 200, Measured: true}); !ok {
		t.Fatalf("a node with no container guests failed the check: %v", reasons)
	}
}

func TestOOMProtectionPassesAtOrBelowTheTarget(t *testing.T) {
	for _, adj := range []int{-239, -500} {
		metric := ubuntuVitalii(adj)
		row, required, ok, reasons := oomEnvelope(t, &metric)
		if !ok || row == nil || *row != adj || required == nil || *required != -239 {
			t.Fatalf("guests at %d: ok=%v row=%v required=%v %v", adj, ok, row, required, reasons)
		}
	}
}

// Every value weaker than the target fails and names the exact command.
func TestOOMProtectionFailsAValueWeakerThanTheTarget(t *testing.T) {
	for name, adj := range map[string]int{
		"stock user unit":  200,
		"parity with root": 0,
		"-1":               -1,
		// The pre-#550 script sized from the free envelope: 4096 MiB free on a
		// busy ubuntu-vitalii gave -60.
		"sized on a busy node": -60,
		// Sized for linux-4x8 on this host, before linux-4x16 was added.
		"stale after a profile change": -120,
	} {
		metric := ubuntuVitalii(adj)
		_, _, ok, reasons := oomEnvelope(t, &metric)
		if ok || len(reasons) != 1 {
			t.Fatalf("%s: guests at %d passed: %v", name, adj, reasons)
		}
		for _, want := range []string{"needs -239 or lower", setupCommand, "ADR 0104"} {
			if !strings.Contains(reasons[0], want) {
				t.Fatalf("%s: reason %q does not name %q", name, reasons[0], want)
			}
		}
	}
}

// -1000 exempts guests from their own container's limit too: the cgroup OOM
// then has nothing it may kill.
func TestOOMProtectionFailsMinus1000(t *testing.T) {
	metric := ubuntuVitalii(-1000)
	if _, _, ok, reasons := oomEnvelope(t, &metric); ok || !strings.Contains(reasons[0], "-1000") {
		t.Fatalf("guests at -1000 rendered as ok=%v %v", ok, reasons)
	}
}

// An adjustment or a target the daemon could not read is unknown, never
// protected and never an empty value (AGENTS.md rule 4).
func TestOOMProtectionFailsWhenAnInputIsUnknown(t *testing.T) {
	row, _, ok, reasons := oomEnvelope(t, &OOMProtectionMetric{RunsContainerGuests: true})
	if ok || row != nil || !strings.Contains(reasons[0], "could not read") {
		t.Fatalf("an unread adjustment rendered as ok=%v row=%v %v", ok, row, reasons)
	}
	metric := ubuntuVitalii(-239)
	metric.Target = func() (int, bool) { return 0, false }
	_, required, ok, reasons := oomEnvelope(t, &metric)
	if ok || required != nil || !strings.Contains(reasons[0], "target is unknown") {
		t.Fatalf("an unknown target rendered as ok=%v required=%v %v", ok, required, reasons)
	}
}
