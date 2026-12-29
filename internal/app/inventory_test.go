package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

type fakeInstances struct {
	values []operations.Instance
	err    error
}

func (f fakeInstances) LiveInstances(context.Context) ([]operations.Instance, error) {
	return f.values, f.err
}

type fakeTart struct {
	values []executor.Instance
	err    error
}

func (f fakeTart) List(context.Context) ([]executor.Instance, error) { return f.values, f.err }

type fakeHost struct{ value executor.HostSnapshot }

func (f fakeHost) Snapshot(context.Context) executor.HostSnapshot { return f.value }

type fakeRecoveryObserver struct {
	confirmation operations.DeletionConfirmation
	err          error
	jobActive    bool
	jobActiveErr error
	elsewhere    bool
	elsewhereErr error
}

func (f fakeRecoveryObserver) ConfirmDeletion(context.Context, string) (operations.DeletionConfirmation, error) {
	return f.confirmation, f.err
}

func (f fakeRecoveryObserver) JobActive(context.Context, operations.Instance) (bool, error) {
	return f.jobActive, f.jobActiveErr
}

func (f fakeRecoveryObserver) JobElsewhere(context.Context, operations.Instance) (bool, error) {
	return f.elsewhere, f.elsewhereErr
}

func inventoryInstance(state operations.State) operations.Instance {
	return operations.Instance{ID: "trf-small-1", Repo: "o/r", Platform: domain.PlatformLinux, Profile: "small", Route: "tiered",
		Resources: domain.Resources{CPU: 2, MemoryMB: 4096, Slots: 1}, Demand: domain.DemandKey{Repo: "o/r", RunID: 1, Attempt: 1, JobID: 1},
		State: state, Ownership: operations.Ownership{ControllerID: "c", ResourceID: "r", OperationID: "o"}}
}

func healthySnapshot(now time.Time) executor.HostSnapshot {
	return executor.HostSnapshot{Freshness: executor.Fresh, ObservedAt: now, AvailableMemoryMB: 12000, FreeDiskGB: 100, CPUidlePercent: 80, LoadAverage: 1}
}

func TestProductionInventoryFreshSnapshot(t *testing.T) {
	now := time.Now().UTC()
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateRunning)}},
		Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1", Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}, Guards: executor.Guardrails{MinFreeDiskGB: 60, MinAvailableMemoryMB: 2048}}
	instances, host := inv.Observe(context.Background())
	if !instances.Usable() || len(instances.Value) != 1 || instances.Value[0].State != domain.InstanceRunning || instances.Value[0].Power != domain.InstancePowerRunning {
		t.Fatalf("instances = %#v", instances)
	}
	if !host.Usable() || host.Value.Available.CPU != 8 || host.Value.Available.MemoryMB != 9952 || host.Value.Available.Slots != 4 {
		t.Fatalf("host = %#v", host)
	}
	if host.Value.Pressure.FreeDiskGB != 100 || host.Value.Pressure.AvailableMemoryMB != 12000 ||
		host.Value.Pressure.CPUIdlePercent != 80 || host.Value.Pressure.AdmissionReason != "capacity available" {
		t.Fatalf("host pressure = %#v", host.Value.Pressure)
	}
}

func TestProductionInventoryMarksStoppedOwnedRunner(t *testing.T) {
	now := time.Now().UTC()
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateAssigned)}},
		Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1", Power: domain.InstancePowerStopped}}}, Host: fakeHost{healthySnapshot(now)},
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
	instances, _ := inv.Observe(context.Background())
	if !instances.Usable() || len(instances.Value) != 1 || instances.Value[0].Power != domain.InstancePowerStopped {
		t.Fatalf("stopped instance = %#v", instances)
	}
}

// A VM that a SUCCESSFUL `tart list` does not enumerate is a proven per-instance
// fact, not a host-wide probe failure. While an instance is tearing down it is
// also an expected intermediate observation: DrainExecutor deletes the VM and
// only then advances the row to deleted, and the tick reads the durable rows and
// Tart at two different instants, so any interleaving observes a live cleanup row
// with no VM. Turning the whole observation Unavailable there stops planning for
// every profile on the host over one instance whose cleanup is already finishing
// (Stop and Delete are absent-idempotent), so absence during cleanup is reported
// per instance and the rest of the inventory stays fresh.
func TestAbsentOwnedVMDuringCleanupIsPerInstanceNotHostWide(t *testing.T) {
	now := time.Now().UTC()
	for _, state := range []operations.State{operations.StateDraining, operations.StateDeregistering, operations.StateStopping} {
		t.Run(string(state), func(t *testing.T) {
			absent := inventoryInstance(state)
			healthy := inventoryInstance(operations.StateRunning)
			healthy.ID = "trf-small-2"
			inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{absent, healthy}},
				Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-2", Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
				Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
			instances, _ := inv.Observe(context.Background())
			if instances.State != domain.ObservationFresh || len(instances.Value) != 2 {
				t.Fatalf("observation = %#v", instances)
			}
			if got := instances.Value[0]; got.Power != domain.InstancePowerAbsent || got.ConsumesHostResources() {
				t.Fatalf("absent instance = %#v", got)
			}
			if got := instances.Value[1]; got.Power != domain.InstancePowerRunning {
				t.Fatalf("healthy instance = %#v", got)
			}
		})
	}
}

// The narrowing is bounded by the controller invariant that produces it: a row
// has reached registration, so its missing VM may still have a runner receiving
// jobs. Those states remain host-wide fail-closed; the bounded provisioning
// recovery is restricted to earlier states. A failed Tart probe also remains
// unavailable instead of being treated as proven absence.
func TestAbsentOwnedVMOutsideCleanupStaysHostWideUnavailable(t *testing.T) {
	now := time.Now().UTC()
	for _, state := range []operations.State{operations.StateRegistering, operations.StateOnlineIdle, operations.StateAssigned, operations.StateRunning, operations.StateFailed} {
		t.Run(string(state), func(t *testing.T) {
			inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(state)}},
				Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
			instances, _ := inv.Observe(context.Background())
			if instances.State != domain.ObservationUnavailable || instances.Reason != "owned VM trf-small-1 missing from Tart" {
				t.Fatalf("observation = %#v", instances)
			}
		})
	}
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateDraining)}},
		Executor: fakeTart{err: errors.New("tart is unreachable")}, Host: fakeHost{healthySnapshot(now)},
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
	instances, _ := inv.Observe(context.Background())
	if instances.State != domain.ObservationUnavailable || instances.Reason != "Tart inventory unavailable" {
		t.Fatalf("unreadable probe = %#v", instances)
	}
}

func TestProductionInventoryMarksRunningCompletedRunnerRecoverableFromFreshEvidence(t *testing.T) {
	now := time.Now().UTC()
	confirmation := operations.DeletionConfirmation{Fresh: true, RunnerInactive: true, JobsInactive: true, ObservedAt: now}
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateRunning)}},
		Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1", Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
		Recovery: fakeRecoveryObserver{confirmation: confirmation}, RecoveryConfirmationMaxAge: time.Minute,
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
	instances, _ := inv.Observe(context.Background())
	if !instances.Usable() || len(instances.Value) != 1 || !instances.Value[0].RecoveryReady {
		t.Fatalf("fresh completed recovery evidence = %#v", instances)
	}
	inv.Recovery = fakeRecoveryObserver{err: errors.New("unavailable")}
	instances, _ = inv.Observe(context.Background())
	if !instances.Usable() || instances.Value[0].RecoveryReady {
		t.Fatalf("unavailable evidence inferred inactive = %#v", instances)
	}
}

func TestProductionInventoryObservesLingeringRunnerEvidence(t *testing.T) {
	now := time.Now().UTC()
	entered := now.Add(-30 * time.Minute)
	running := inventoryInstance(operations.StateRunning)
	running.UpdatedAt = entered
	base := func() ProductionInventory {
		return ProductionInventory{Store: fakeInstances{values: []operations.Instance{running}},
			Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1", Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
			RecoveryConfirmationMaxAge: time.Minute, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
	}
	for _, test := range []struct {
		name            string
		recovery        RecoveryObserver
		wantJobInactive bool
		wantJobStarted  bool
	}{
		// A job actively executing (JobActive true) is never a lingerer, whatever
		// its age; a terminal/absent demand (JobActive false) marks it inactive; an
		// unreadable demand fails closed to "active job present, do not touch".
		{name: "active job is healthy", recovery: fakeRecoveryObserver{jobActive: true}, wantJobInactive: false, wantJobStarted: true},
		{name: "no active job is a lingerer", recovery: fakeRecoveryObserver{jobActive: false}, wantJobInactive: true},
		{name: "unreadable demand fails closed", recovery: fakeRecoveryObserver{jobActiveErr: errors.New("uncertain")}, wantJobInactive: false},
		{name: "absent recovery observer fails closed", recovery: nil, wantJobInactive: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			inv := base()
			inv.Recovery = test.recovery
			instances, _ := inv.Observe(context.Background())
			if !instances.Usable() || len(instances.Value) != 1 {
				t.Fatalf("observation = %#v", instances)
			}
			got := instances.Value[0]
			if !got.RunningSince.Equal(entered) || got.JobInactive != test.wantJobInactive || got.JobStarted != test.wantJobStarted {
				t.Fatalf("runningSince=%s jobInactive=%v jobStarted=%v; want since=%s inactive=%v started=%v", got.RunningSince,
					got.JobInactive, got.JobStarted, entered, test.wantJobInactive, test.wantJobStarted)
			}
		})
	}
}

func TestProductionInventoryObservesAJobThatRunsElsewhere(t *testing.T) {
	now := time.Now().UTC()
	for name, test := range map[string]struct {
		recovery RecoveryObserver
		power    domain.InstancePower
		want     bool
	}{
		"another runner started it": {fakeRecoveryObserver{elsewhere: true}, domain.InstancePowerRunning, true},
		"it still waits":            {fakeRecoveryObserver{}, domain.InstancePowerRunning, false},
		"unreadable demand":         {fakeRecoveryObserver{elsewhere: true, elsewhereErr: errors.New("uncertain")}, domain.InstancePowerRunning, false},
		"stopped guest":             {fakeRecoveryObserver{elsewhere: true}, domain.InstancePowerStopped, false},
		"no recovery observer":      {nil, domain.InstancePowerRunning, false},
	} {
		inventory := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateAssigned)}},
			Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1", Power: test.power}}}, Host: fakeHost{healthySnapshot(now)},
			Recovery: test.recovery, RecoveryConfirmationMaxAge: time.Minute, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
		instances, _ := inventory.Observe(context.Background())
		if !instances.Usable() || len(instances.Value) != 1 || instances.Value[0].JobElsewhere != test.want {
			t.Errorf("%s: %+v", name, instances)
		}
	}
}

// A guest that helps another node has no job row here, so nothing the row says may
// recover it, and no deadline of a job that never started runs for it (ADR 0115).
func TestProductionInventoryLeavesAHelpingGuestToGitHub(t *testing.T) {
	now := time.Now().UTC()
	for _, state := range []operations.State{operations.StateAssigned, operations.StateRunning} {
		guest := inventoryInstance(state)
		guest.HelpsSet, guest.UpdatedAt = 12, now.Add(-time.Hour)
		instances, _ := ProductionInventory{Store: fakeInstances{values: []operations.Instance{guest}},
			Executor: fakeTart{values: []executor.Instance{{Name: guest.ID, Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
			Recovery: fakeRecoveryObserver{elsewhere: true, confirmation: operations.DeletionConfirmation{Fresh: true, RunnerInactive: true,
				JobsInactive: true, ObservedAt: now}}, RecoveryConfirmationMaxAge: time.Minute, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}.Observe(context.Background())
		if !instances.Usable() || len(instances.Value) != 1 {
			t.Fatalf("observation = %#v", instances)
		}
		if got := instances.Value[0]; got.HelpsSet != 12 || got.RecoveryReady || got.JobInactive || got.JobStarted || got.JobElsewhere || !got.AssignedSince.IsZero() {
			t.Fatalf("%s: %+v", state, got)
		}
	}
}

func TestProductionInventoryUsesBoundedDefaultRecoveryEvidenceAge(t *testing.T) {
	if got := (ProductionInventory{}).recoveryConfirmationMaxAge(); got != 30*time.Second {
		t.Fatalf("default recovery evidence age = %v", got)
	}
}

func TestProductionInventoryKnownPressureReturnsFreshZeroCapacity(t *testing.T) {
	now := time.Now().UTC()
	snapshot := healthySnapshot(now)
	snapshot.FreeDiskGB = 1
	inv := ProductionInventory{Store: fakeInstances{}, Executor: fakeTart{}, Host: fakeHost{snapshot}, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}, Guards: executor.Guardrails{MinFreeDiskGB: 60}}
	_, host := inv.Observe(context.Background())
	if !host.Usable() || host.Value.Available != (domain.Resources{}) || host.Reason != "disk reserve" {
		t.Fatalf("host = %#v", host)
	}
	if host.Value.Pressure.AdmissionAllowed || host.Value.Pressure.AdmissionReason != "disk reserve" || host.Value.Pressure.FreeDiskGB != 1 {
		t.Fatalf("pressure = %#v", host.Value.Pressure)
	}
}

func TestHostObservationCapsMemoryAndRejectsInvalidFreshness(t *testing.T) {
	now := time.Now().UTC()
	snapshot := healthySnapshot(now)
	snapshot.AvailableMemoryMB = 99_999
	got := hostObservation(snapshot, domain.Resources{CPU: 8, MemoryMB: 16_000, Slots: 4}, executor.Guardrails{}, false, domain.Resources{}, "")
	if got.Value.Available.MemoryMB != 16_000 {
		t.Fatalf("available memory = %d", got.Value.Available.MemoryMB)
	}
	snapshot.Freshness = "bad"
	if got := hostObservation(snapshot, domain.Resources{}, executor.Guardrails{}, false, domain.Resources{}, ""); got.State != domain.ObservationUnavailable {
		t.Fatalf("invalid freshness = %#v", got)
	}
}

func TestProductionInventoryFailsClosedOnUncertainty(t *testing.T) {
	now := time.Now().UTC()
	want := errors.New("down")
	tests := []struct {
		name      string
		inv       ProductionInventory
		wantState domain.ObservationState
	}{
		{name: "store", inv: ProductionInventory{Store: fakeInstances{err: want}, Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}}, wantState: domain.ObservationUnavailable},
		{name: "tart", inv: ProductionInventory{Store: fakeInstances{}, Executor: fakeTart{err: want}, Host: fakeHost{healthySnapshot(now)}}, wantState: domain.ObservationUnavailable},
		{name: "stale host", inv: ProductionInventory{Store: fakeInstances{}, Executor: fakeTart{}, Host: fakeHost{executor.HostSnapshot{Freshness: executor.Stale, ObservedAt: now}}}, wantState: domain.ObservationStale},
		{name: "unavailable host", inv: ProductionInventory{Store: fakeInstances{}, Executor: fakeTart{}, Host: fakeHost{executor.HostSnapshot{Freshness: executor.Unavailable}}}, wantState: domain.ObservationUnavailable},
		{name: "missing vm", inv: ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateRunning)}}, Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}}, wantState: domain.ObservationUnavailable},
		{name: "orphan vm", inv: ProductionInventory{Store: fakeInstances{}, Executor: fakeTart{values: []executor.Instance{{Name: "trf-orphan", Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)}}, wantState: domain.ObservationUnavailable},
		{name: "bad metadata", inv: ProductionInventory{Store: fakeInstances{values: []operations.Instance{{ID: "trf-bad", State: operations.StatePlanned}}}, Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}}, wantState: domain.ObservationUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.inv.Capacity = domain.Resources{CPU: 8, MemoryMB: 16000, Slots: 4}
			instances, host := tt.inv.Observe(context.Background())
			if tt.name == "stale host" || tt.name == "unavailable host" {
				if host.State != tt.wantState {
					t.Fatalf("host=%#v", host)
				}
			} else if instances.State != tt.wantState {
				t.Fatalf("instances=%#v", instances)
			}
		})
	}
}

func TestPlannedInstanceMayPrecedeTartCloneAndValidation(t *testing.T) {
	now := time.Now().UTC()
	planned := inventoryInstance(operations.StatePlanned)
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{planned}}, Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}, Capacity: domain.Resources{CPU: 8, MemoryMB: 16000, Slots: 4}}
	instances, _ := inv.Observe(context.Background())
	if !instances.Usable() || len(instances.Value) != 1 {
		t.Fatalf("instances=%#v", instances)
	}
	if got, _ := (ProductionInventory{}).Observe(context.Background()); got.State != domain.ObservationUnavailable {
		t.Fatalf("nil adapters=%#v", got)
	}
}

// The occupancy clock is the durable row's creation instant, and it must survive
// the state change that resets every other per-instance deadline. Reading
// UpdatedAt here is what made the 2026-08-09 leak unmeasurable: an instance that
// had held six cores for seventy-five minutes looked one state change old
// (issue #223).
func TestInventoryCarriesTheOccupancyClockFromRowCreation(t *testing.T) {
	now := time.Now().UTC()
	stored := inventoryInstance(operations.StateRunning)
	stored.CreatedAt = now.Add(-75 * time.Minute)
	stored.UpdatedAt = now.Add(-90 * time.Second)
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{stored}},
		Executor: fakeTart{values: []executor.Instance{{Name: stored.ID, Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}

	instances, _ := inv.Observe(context.Background())

	observed := instances.Value[0]
	if !observed.OccupiedSince.Equal(stored.CreatedAt) {
		t.Fatalf("occupancy must start at row creation; got %s, want %s", observed.OccupiedSince, stored.CreatedAt)
	}
	if !observed.RunningSince.Equal(stored.UpdatedAt) {
		t.Fatalf("the idle-runner deadline must still read the last state change; got %s", observed.RunningSince)
	}
	if age, measured := observed.Occupancy(now); !measured || age < 75*time.Minute {
		t.Fatalf("occupancy = %s, measured=%t", age, measured)
	}
}

// TestTheBackendsUnreadablePowerTravelsIntactThroughTheInventory is issue #252 at
// the seam that used to manufacture the premise.
//
// This function derived `Stopped` from a bool that meant either "powered off" or
// "I could not look", because the port had nowhere to put the second one. It now
// carries the backend's own classification through untouched — including the
// reason and the latency, which nothing decides on and which are the only
// evidence an operator will have the next time the trigger appears.
func TestTheBackendsUnreadablePowerTravelsIntactThroughTheInventory(t *testing.T) {
	now := time.Now().UTC()
	unreadable := domain.PowerReadFailure{Reason: domain.PowerReadDescriptors, Latency: 250 * time.Millisecond}
	inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(operations.StateRunning)}},
		Executor: fakeTart{values: []executor.Instance{{Name: "trf-small-1",
			Power: domain.InstancePowerUnknown, Unreadable: unreadable}}},
		Host: fakeHost{healthySnapshot(now)}, Power: &PowerCorroborator{},
		Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
	instances, _ := inv.Observe(context.Background())
	if !instances.Usable() || len(instances.Value) != 1 {
		t.Fatalf("observation = %#v", instances)
	}
	got := instances.Value[0]
	if got.Power != domain.InstancePowerUnknown {
		t.Fatalf("power = %q; a reading the backend could not take is not a stopped VM", got.Power)
	}
	if got.PowerUnreadable != unreadable {
		t.Fatalf("unreadable = %#v, want %#v", got.PowerUnreadable, unreadable)
	}
	// And it accumulates nothing: an unread power state must never fill the run a
	// destructive premise is corroborated from (ADR 0042).
	if got.PowerRun.Refusals != 0 {
		t.Fatalf("an unreadable reading accumulated %d refusals toward a reclaim", got.PowerRun.Refusals)
	}
	// It also still charges the host, which is the conservative direction: the
	// fleet has not established that this VM gave its vector back either.
	if !got.ConsumesHostResources() {
		t.Fatal("an instance whose power could not be read stopped charging the host")
	}
}

// The provisioning deadline reads the last state change of a provisioning
// instance whose VM has already been created, including one now missing from
// successful enumeration (ADR 0067). A failed
// provisioning attempt does not change the row's state, so UpdatedAt is how long
// provisioning has been stuck at that step.
func TestInventoryCarriesTheProvisioningClockOnlyWhileAVMIsProvisioning(t *testing.T) {
	now := time.Now().UTC()
	for state, want := range map[operations.State]bool{
		operations.StateCloning: true, operations.StateBooting: true, operations.StateReachable: true,
		operations.StatePlanned: false, operations.StateRegistering: false, operations.StateRunning: false,
	} {
		stored := inventoryInstance(state)
		stored.CreatedAt = now.Add(-7 * time.Hour)
		stored.UpdatedAt = now.Add(-6 * time.Hour)
		inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{stored}},
			Executor: fakeTart{values: []executor.Instance{{Name: stored.ID, Power: domain.InstancePowerRunning}}}, Host: fakeHost{healthySnapshot(now)},
			Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
		instances, _ := inv.Observe(context.Background())
		if !instances.Usable() || len(instances.Value) != 1 {
			t.Fatalf("%s: observation = %#v", state, instances)
		}
		got := instances.Value[0].ProvisioningSince
		if want && !got.Equal(stored.UpdatedAt) {
			t.Fatalf("%s: provisioning clock = %s, want the last state change %s", state, got, stored.UpdatedAt)
		}
		if !want && !got.IsZero() {
			t.Fatalf("%s: provisioning clock = %s, want none", state, got)
		}
	}
}

// Issue #380: an absent provisioning guest must reach the existing bounded,
// freshly guarded provision-stalled recovery instead of wedging every profile.
func TestAbsentProvisioningVMRemainsVisibleToDeadlineRecovery(t *testing.T) {
	now := time.Now().UTC()
	for _, state := range []operations.State{operations.StateCloning, operations.StateBooting, operations.StateReachable} {
		t.Run(string(state), func(t *testing.T) {
			instance := inventoryInstance(state)
			instance.UpdatedAt = now.Add(-time.Hour)
			inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{instance}}, Executor: fakeTart{}, Host: fakeHost{healthySnapshot(now)}, Capacity: domain.Resources{CPU: 8, MemoryMB: 16384, Slots: 4}}
			got, _ := inv.Observe(context.Background())
			if !got.Usable() || len(got.Value) != 1 {
				t.Fatalf("missing provisioning VM hid recovery: %#v", got)
			}
			if i := got.Value[0]; i.Power != domain.InstancePowerAbsent || !i.ProvisioningSince.Equal(instance.UpdatedAt) || !i.ConsumesHostResources() {
				t.Fatalf("missing provisioning evidence = %#v", i)
			}
		})
	}
}

func TestUnavailableBackendNeverProvesProvisioningAbsence(t *testing.T) {
	now := time.Now().UTC()
	for _, state := range []operations.State{operations.StateCloning, operations.StateBooting, operations.StateReachable} {
		inv := ProductionInventory{Store: fakeInstances{values: []operations.Instance{inventoryInstance(state)}}, Executor: fakeTart{err: errors.New("unavailable")}, Host: fakeHost{healthySnapshot(now)}}
		got, _ := inv.Observe(context.Background())
		if got.State != domain.ObservationUnavailable || got.Reason != "Tart inventory unavailable" {
			t.Fatalf("unavailable %s backend became absence: %#v", state, got)
		}
	}
}

func TestProductionInventoryObserveHost(t *testing.T) {
	if got := (ProductionInventory{}).ObserveHost(context.Background()); got.State != domain.ObservationUnavailable {
		t.Fatalf("missing host probe = %#v, want unavailable", got)
	}
	now := time.Now().UTC()
	lowDisk := healthySnapshot(now)
	lowDisk.FreeDiskGB = 14
	inv := ProductionInventory{
		Host:   fakeHost{lowDisk},
		Guards: executor.Guardrails{MinFreeDiskGB: 25, MinAvailableMemoryMB: 2048},
	}
	got := inv.ObserveHost(context.Background())
	if !got.Usable() || got.Value.Pressure.AdmissionAllowed || got.Value.Pressure.AdmissionReason == "" {
		t.Fatalf("low-disk ObserveHost = %#v, want usable refusal", got)
	}
}
