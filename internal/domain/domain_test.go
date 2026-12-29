package domain

import (
	"strings"
	"testing"
	"time"
)

func TestDemandKeyIdentityAndValidation(t *testing.T) {
	key := DemandKey{Repo: "owner/repo", RunID: 42, Attempt: 3, JobID: 99}
	if got, want := key.String(), "owner/repo/42/3/99"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if err := key.Validate(); err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}

	invalid := []DemandKey{
		{},
		{Repo: "owner/repo", RunID: 0, Attempt: 1, JobID: 1},
		{Repo: "owner/repo", RunID: 1, Attempt: 0, JobID: 1},
		{Repo: "owner/repo", RunID: 1, Attempt: 1, JobID: 0},
	}
	for _, candidate := range invalid {
		if err := candidate.Validate(); err == nil {
			t.Fatalf("invalid key accepted: %#v", candidate)
		}
	}
}

func TestObservationFreshnessIsExplicit(t *testing.T) {
	now := time.Date(2026, 7, 12, 18, 0, 0, 0, time.UTC)
	fresh := Fresh([]int{1, 2}, now)
	if !fresh.Usable() || fresh.State != ObservationFresh || len(fresh.Value) != 2 {
		t.Fatalf("unexpected fresh observation: %#v", fresh)
	}
	stale := Stale([]int{1}, now.Add(-time.Minute), "deadline exceeded")
	if stale.Usable() || stale.State != ObservationStale || stale.Reason == "" {
		t.Fatalf("unexpected stale observation: %#v", stale)
	}
	unavailable := Unavailable[[]int]("GitHub unavailable")
	if unavailable.Usable() || unavailable.State != ObservationUnavailable || unavailable.ObservedAt != (time.Time{}) {
		t.Fatalf("unexpected unavailable observation: %#v", unavailable)
	}
}

func TestResourceVectorArithmetic(t *testing.T) {
	capacity := Resources{CPU: 8, MemoryMB: 16_384, Slots: 4}
	used := Resources{CPU: 6, MemoryMB: 12_288, Slots: 3}
	if !capacity.CanFit(used) {
		t.Fatal("capacity should fit used resources")
	}
	remaining, ok := capacity.Sub(used)
	if !ok || remaining != (Resources{CPU: 2, MemoryMB: 4_096, Slots: 1}) {
		t.Fatalf("remaining = %#v, %v", remaining, ok)
	}
	if _, ok := used.Sub(capacity); ok {
		t.Fatal("underflow must be rejected")
	}
	if got := used.Add(remaining); got != capacity {
		t.Fatalf("sum = %#v, want %#v", got, capacity)
	}
}

func TestExplicitInstanceLifecycleTransitionMatrixIsExhaustive(t *testing.T) {
	states := []InstanceState{
		InstancePlanned, InstanceCloning, InstanceBooting, InstanceReachable,
		InstanceRegistering, InstanceOnlineIdle, InstanceAssigned, InstanceRunning,
		InstanceDraining, InstanceDeregistering, InstanceStopping, InstanceDeleted,
		InstanceFailed,
	}
	allowed := map[[2]InstanceState]bool{
		{InstancePlanned, InstanceCloning}:        true,
		{InstancePlanned, InstanceDraining}:       true,
		{InstanceCloning, InstanceBooting}:        true,
		{InstanceCloning, InstanceDraining}:       true,
		{InstanceBooting, InstanceReachable}:      true,
		{InstanceBooting, InstanceDraining}:       true,
		{InstanceReachable, InstanceRegistering}:  true,
		{InstanceReachable, InstanceDraining}:     true,
		{InstanceRegistering, InstanceOnlineIdle}: true,
		{InstanceRegistering, InstanceAssigned}:   true,
		{InstanceOnlineIdle, InstanceAssigned}:    true,
		{InstanceAssigned, InstanceRunning}:       true,
		{InstanceAssigned, InstanceOnlineIdle}:    true,
		{InstanceAssigned, InstanceDraining}:      true,
		{InstanceRunning, InstanceDraining}:       true,
		{InstanceOnlineIdle, InstanceDraining}:    true,
		{InstanceDraining, InstanceDeregistering}: true,
		// Recovery-drain abort: fresh evidence disproved the drain premise.
		{InstanceDraining, InstanceRunning}:       true,
		{InstanceDeregistering, InstanceStopping}: true,
		{InstanceStopping, InstanceDeleted}:       true,
		{InstanceFailed, InstancePlanned}:         true,
	}
	for _, from := range states {
		if from != InstanceDeleted && from != InstanceFailed {
			allowed[[2]InstanceState{from, InstanceFailed}] = true
		}
		for _, to := range states {
			if got, want := from.CanTransitionTo(to), allowed[[2]InstanceState{from, to}]; got != want {
				t.Errorf("CanTransitionTo(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestFailedInstanceRetrySemantics(t *testing.T) {
	now := time.Date(2026, 7, 12, 18, 0, 0, 0, time.UTC)
	instance := Instance{State: InstanceFailed, Attempts: 2, RetryAt: now}
	if !instance.CanRetry(now, 3) {
		t.Fatal("eligible failed instance should retry")
	}
	instance.RetryAt = now.Add(time.Second)
	if instance.CanRetry(now, 3) {
		t.Fatal("retry before RetryAt was allowed")
	}
	instance.RetryAt = now
	instance.Attempts = 3
	if instance.CanRetry(now, 3) {
		t.Fatal("retry at max attempts was allowed")
	}
	instance.State = InstanceRunning
	instance.Attempts = 0
	if instance.CanRetry(now, 3) || instance.CanRetry(now, 0) {
		t.Fatal("non-failed or disabled retry was allowed")
	}
}

func TestHostModeDerivesFromLiveInstancesIncludingMixedCapacity(t *testing.T) {
	linux := Instance{ID: "linux", Platform: PlatformLinux, State: InstanceRunning}
	mac := Instance{ID: "mac", Platform: PlatformMacOS, State: InstanceOnlineIdle}

	if mode, err := DeriveHostMode(nil); err != nil || mode != HostIdle {
		t.Fatalf("empty mode = %s, %v", mode, err)
	}
	if mode, err := DeriveHostMode([]Instance{linux}); err != nil || mode != HostLinux {
		t.Fatalf("linux mode = %s, %v", mode, err)
	}
	if mode, err := DeriveHostMode([]Instance{mac}); err != nil || mode != HostMacOS {
		t.Fatalf("mac mode = %s, %v", mode, err)
	}
	if mode, err := DeriveHostMode([]Instance{linux, mac}); err != nil || mode != HostMixed {
		t.Fatalf("mixed mode = %s, %v", mode, err)
	}
	terminal := Instance{ID: "done", Platform: PlatformLinux, State: InstanceDeleted}
	if mode, err := DeriveHostMode([]Instance{terminal}); err != nil || mode != HostIdle {
		t.Fatalf("terminal mode = %s, %v", mode, err)
	}
	unknown := Instance{ID: "unknown", Platform: Platform("other"), State: InstanceOnlineIdle}
	if _, err := DeriveHostMode([]Instance{unknown}); err == nil {
		t.Fatal("unknown live platform accepted")
	}
}

// A teardown gives the vector back once the fleet's own stop has landed, which is
// what entering `stopping` means, and not one edge earlier.
//
// The earlier edges are the whole of issue #247. `draining` and `deregistering`
// are states an instance can still LEAVE — the drain re-reads its premise at the
// moment of acting and aborts back to Running (ADR 0033), and the enumeration
// that called the VM stopped can simply tell the truth on the next tick. Either
// way the instance goes on holding the host, and the scheduler has already
// committed the capacity to a replacement, because a released vector cannot be
// taken back.
func TestATeardownReleasesItsVectorOnceTheStopHasLanded(t *testing.T) {
	stopped := Instance{ID: "orphan", Platform: PlatformMacOS, State: InstanceStopping, Power: InstancePowerStopped}
	if stopped.ConsumesHostResources() {
		t.Fatal("a stopped instance past its own stop consumed host resources")
	}
	if mode, err := DeriveHostMode([]Instance{stopped}); err != nil || mode != HostIdle {
		t.Fatalf("stopped-state mode = %s, %v", mode, err)
	}

	for _, instance := range []Instance{
		// The retractable pair: a reading, and a drain that may still abort.
		{ID: "stopped-draining", Platform: PlatformMacOS, State: InstanceDraining, Power: InstancePowerStopped},
		{ID: "stopped-deregistering", Platform: PlatformMacOS, State: InstanceDeregistering, Power: InstancePowerStopped},
		{ID: "running-drain", Platform: PlatformMacOS, State: InstanceDraining, Power: InstancePowerRunning},
		{ID: "unknown-drain", Platform: PlatformMacOS, State: InstanceDraining, Power: InstancePowerUnknown},
		{ID: "stopped-assigned", Platform: PlatformMacOS, State: InstanceAssigned, Power: InstancePowerStopped},
		{ID: "absent-assigned", Platform: PlatformMacOS, State: InstanceAssigned, Power: InstancePowerAbsent},
	} {
		if !instance.ConsumesHostResources() {
			t.Fatalf("unsafe instance stopped consuming resources: %#v", instance)
		}
	}
	for _, instance := range []Instance{
		{ID: "stopped-draining", Platform: PlatformMacOS, State: InstanceDraining, Power: InstancePowerStopped},
		{ID: "stopped-deregistering", Platform: PlatformMacOS, State: InstanceDeregistering, Power: InstancePowerStopped},
	} {
		if mode, err := DeriveHostMode([]Instance{instance}); err != nil || mode != HostMacOS {
			t.Fatalf("%s mode = %s, %v; a vector still held pins its platform", instance.ID, mode, err)
		}
	}
}

// A VM a successful Tart enumeration proves absent occupies strictly less of the
// host than one it proves stopped, and — unlike a stopped reading — nothing can
// retract it: a VM that is gone does not come back, so no later observation and
// no aborted drain can make the fleet owe that vector again. Absence therefore
// frees it from the first cleanup state, which is what keeps a deleted VM from
// pinning the host to its platform harder than a live one. Outside a cleanup
// state, and for an unknown power reading, the fail-closed answer is unchanged
// (asserted above).
func TestAbsentTeardownInstanceDoesNotConsumeHostCapacity(t *testing.T) {
	for _, state := range []InstanceState{InstanceDraining, InstanceDeregistering, InstanceStopping} {
		absent := Instance{ID: "absent", Platform: PlatformMacOS, State: state, Power: InstancePowerAbsent}
		if absent.ConsumesHostResources() {
			t.Fatalf("absent %s instance consumed host resources", state)
		}
		if mode, err := DeriveHostMode([]Instance{absent}); err != nil || mode != HostIdle {
			t.Fatalf("absent %s mode = %s, %v", state, mode, err)
		}
	}
}

// The instance grammar is the fleet's one identity rule, shared by the guest
// name, the GitHub runner name, and the durable row's primary key. It lives here
// rather than in a backend adapter precisely so a second backend inherits it
// unchanged; tests/contract additionally proves it is legal as a container name.
func TestInstanceNameGrammar(t *testing.T) {
	for _, name := range []string{"a", "trf-small-1", "trf-macos-builder-096ffcb3a52d8624", "A.b_c-9",
		strings.Repeat("z", 128)} {
		if err := ValidateInstanceName(name); err != nil {
			t.Fatalf("rejected %q: %v", name, err)
		}
	}
	// "." and ".." match the character class but are path traversal, and a name
	// is interpolated into a filesystem-backed guest identity on at least one
	// backend, so they are refused explicitly rather than by luck.
	for _, name := range []string{"", ".", "..", "-leading", ".leading", "has space", "has/slash",
		strings.Repeat("z", 129)} {
		if err := ValidateInstanceName(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

// TestImageReferenceGrammarAcceptsBothBackendsImages pins the rule issue #139
// moved out of internal/lifecycle. An OCI reference is not an instance name, and
// a lifecycle that validated it as one could never provision a container node.
func TestImageReferenceGrammarAcceptsBothBackendsImages(t *testing.T) {
	for _, image := range []string{
		"linux-runner-base", "macos-tartelet-base",
		"docker.io/library/ubuntu:24.04", "ghcr.io/vitalyiegorov/trf-runner-amd64:2026-08",
		"ghcr.io/o/r@sha256:0123456789abcdef", "localhost/runner", "../relative-but-harmless",
	} {
		if err := ValidateImageReference(image); err != nil {
			t.Errorf("ValidateImageReference(%q) = %v", image, err)
		}
	}
	for _, image := range []string{"", "   ", " padded ", "padded ", "-rm", "--privileged",
		"two words", "line\nbreak", "tab\there", "carriage\rreturn", "null\x00byte"} {
		if err := ValidateImageReference(image); err == nil {
			t.Errorf("ValidateImageReference(%q) accepted", image)
		}
	}
}

// Occupancy is the one per-instance age that must survive a state change: the
// host does not get its cores back when a runner moves from Assigned to
// Running. It answers with a measured flag rather than a zero duration so no
// caller can mistake "not measurable" for "just started" (ADR 0036).
func TestOccupancyIsMeasuredOnlyWhenTheVectorIsProvablyHeld(t *testing.T) {
	now := time.Date(2026, 8, 9, 19, 22, 50, 0, time.UTC)
	held := Instance{ID: "trf-xl-05bbe1c83f21fcd6", State: InstanceRunning, Power: InstancePowerRunning,
		OccupiedSince: now.Add(-75 * time.Minute)}

	if age, measured := held.Occupancy(now); !measured || age != 75*time.Minute {
		t.Fatalf("a held vector must report its age; got %s, measured=%t", age, measured)
	}
	// The state change that ends the occupancy is release, not promotion.
	promoted := held
	promoted.State = InstanceAssigned
	if age, measured := promoted.Occupancy(now); !measured || age != 75*time.Minute {
		t.Fatalf("a state change must not restart the occupancy clock; got %s, measured=%t", age, measured)
	}

	for _, test := range []struct {
		name     string
		instance Instance
	}{
		{name: "released", instance: Instance{State: InstanceDeleted, OccupiedSince: now.Add(-time.Hour)}},
		{name: "tearing down and proven idle", instance: Instance{State: InstanceStopping,
			Power: InstancePowerStopped, OccupiedSince: now.Add(-time.Hour)}},
		{name: "start never recorded", instance: Instance{State: InstanceRunning, Power: InstancePowerRunning}},
		{name: "start ahead of the instant", instance: Instance{State: InstanceRunning,
			Power: InstancePowerRunning, OccupiedSince: now.Add(time.Second)}},
	} {
		if age, measured := test.instance.Occupancy(now); measured || age != 0 {
			t.Fatalf("%s must not report a measured occupancy; got %s, measured=%t", test.name, age, measured)
		}
	}
}

func TestProvisioningIsExactlyThePostCloneSetupStates(t *testing.T) {
	for _, state := range []InstanceState{InstancePlanned, InstanceCloning, InstanceBooting, InstanceReachable,
		InstanceRegistering, InstanceRunning, InstanceDraining, InstanceFailed} {
		want := state == InstanceCloning || state == InstanceBooting || state == InstanceReachable
		if state.Provisioning() != want {
			t.Fatalf("%s.Provisioning() = %v", state, !want)
		}
	}
}

// TestHoldsAssignmentIsALiveIncarnationNotTearingDown is the floor a scale set
// advertises from (issue #397): every state from planned to running holds the
// job GitHub gave the set, while a failed, deleted or tearing-down guest, or one
// with no demand at all, holds nothing.
func TestHoldsAssignmentIsALiveIncarnationNotTearingDown(t *testing.T) {
	demand := DemandKey{Repo: "owner/repo", RunID: 1, Attempt: 1, JobID: 1}
	for state, want := range map[InstanceState]bool{
		InstancePlanned: true, InstanceCloning: true, InstanceBooting: true, InstanceReachable: true,
		InstanceRegistering: true, InstanceOnlineIdle: true, InstanceAssigned: true, InstanceRunning: true,
		InstanceDraining: false, InstanceDeregistering: false, InstanceStopping: false,
		InstanceDeleted: false, InstanceFailed: false,
	} {
		if got := (Instance{State: state, Demand: demand}).HoldsAssignment(); got != want {
			t.Fatalf("%s: HoldsAssignment = %v, want %v", state, got, want)
		}
	}
	if (Instance{State: InstanceRunning}).HoldsAssignment() {
		t.Fatal("an instance with no demand holds no assignment")
	}
	helper := Instance{State: InstanceAssigned, Demand: demand, HelpsSet: 9}
	if helper.IncarnatesDemand() || helper.HoldsAssignment() {
		t.Fatal("a guest that helps another node stands for a job of this node's set")
	}
}
