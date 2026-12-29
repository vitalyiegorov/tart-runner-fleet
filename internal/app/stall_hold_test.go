package app

import (
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
)

// A stalled-assignment hold refuses admission on a host whose guardrails pass, by
// its own name, and never masks a real pressure refusal (issue #558, ADR 0105).
func TestAStallHoldRefusesAdmissionByNameAndNeverMasksPressure(t *testing.T) {
	held := hostObservation(productionSnapshot(), configuredCapacity(), productionGuards(), false, domain.Resources{},
		domain.StallHoldAdmissionReason)
	if held.Value.Pressure.AdmissionAllowed || held.Value.Pressure.AdmissionReason != domain.StallHoldAdmissionReason {
		t.Fatalf("a held node admitted or hid why: %+v", held.Value.Pressure)
	}
	if !hostHealthy(held) {
		t.Fatal("a hold is not host pressure: the host's own guardrails passed")
	}
	pressured := productionSnapshot()
	pressured.FreeDiskGB = 1
	refused := hostObservation(pressured, configuredCapacity(), productionGuards(), false, domain.Resources{},
		domain.StallHoldAdmissionReason)
	if refused.Value.Pressure.AdmissionReason != "disk reserve" {
		t.Fatalf("admission reason = %q, want the pressure that actually blocks", refused.Value.Pressure.AdmissionReason)
	}
}

// The inventory consults the hold exactly as it consults an update drain. The hold
// names itself first: an update drain keeps the node's standing offer, a hold must
// not (council finding on PR 560).
func TestTheInventoryReadsTheStallHoldGate(t *testing.T) {
	inventory := ProductionInventory{Host: fakeHost{value: productionSnapshot()}, Capacity: configuredCapacity(),
		Guards: productionGuards(), StallHold: func() bool { return true }}
	if reason := inventory.ObserveHost(t.Context()).Value.Pressure.AdmissionReason; reason != domain.StallHoldAdmissionReason {
		t.Fatalf("admission reason = %q", reason)
	}
	inventory.UpdateDrain = func() bool { return true }
	if reason := inventory.ObserveHost(t.Context()).Value.Pressure.AdmissionReason; reason != domain.StallHoldAdmissionReason {
		t.Fatalf("admission reason = %q: an overlapping update drain masked the hold, and with it the gating that "+
			"withdraws the node's standing offer", reason)
	}
}

// The engine's facts come from its own plan: a stalled-assignment reclaim names the
// demand its instance was reserved for, and only a Running instance proves a job ran.
func TestStallHoldFactsComeFromThePlan(t *testing.T) {
	now := time.Date(2026, 12, 17, 13, 34, 0, 0, time.UTC)
	demand := domain.DemandKey{Repo: "budgie-at/budgie", RunID: 1, Attempt: 1, JobID: 7}
	taken := now.Add(-20 * time.Minute)
	instances := []domain.Instance{
		{ID: "stalled", Demand: demand, State: domain.InstanceAssigned, OccupiedSince: taken, AssignedSince: taken.Add(time.Minute)},
		{ID: "idle", State: domain.InstanceAssigned},
	}
	plan := scheduler.Plan{Operations: []scheduler.Operation{
		{Kind: scheduler.OperationDrain, Instance: "stalled", StalledAssignment: true},
		{Kind: scheduler.OperationDrain, Instance: "idle", LingeringRunner: true},
		{Kind: scheduler.OperationDrain, Instance: "gone", StalledAssignment: true},
	}}
	facts := stallHoldFacts(now, 15*time.Minute, plan, instances)
	if facts.JobRunning || len(facts.Stalled) != 1 || facts.Stalled[0] != (domain.StalledAssignment{Instance: "stalled", Demand: demand, Taken: taken,
		At: taken.Add(time.Minute + 15*time.Minute)}) {
		t.Fatalf("facts = %+v", facts)
	}
	instances[0].JobElsewhere = true
	if spare := stallHoldFacts(now, 15*time.Minute, plan, instances); len(spare.Stalled) != 0 {
		t.Fatalf("a guest whose job another runner started is no stall: %+v", spare)
	}
	idle := append(instances, domain.Instance{ID: "aborted", State: domain.InstanceRunning, Power: domain.InstancePowerRunning, JobInactive: true},
		domain.Instance{ID: "unread", State: domain.InstanceRunning, Power: domain.InstancePowerUnknown},
		domain.Instance{ID: "lookup failed", State: domain.InstanceRunning, Power: domain.InstancePowerRunning})
	if stallHoldFacts(now, 15*time.Minute, plan, idle).JobRunning {
		t.Fatal("a Running instance whose job is inactive (an aborted recovery drain), whose power is unread so its job " +
			"was never checked, or whose job lookup failed, proves nothing ran (CodeRabbit review of PR 560)")
	}
	instances = append(instances, domain.Instance{ID: "busy", State: domain.InstanceRunning, Power: domain.InstancePowerRunning, JobStarted: true})
	if !stallHoldFacts(now, 15*time.Minute, plan, instances).JobRunning {
		t.Fatal("a Running instance is a job this node started")
	}
}
