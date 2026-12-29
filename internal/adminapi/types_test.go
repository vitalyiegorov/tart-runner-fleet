package adminapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStatusEnvelopeJSONContract(t *testing.T) {
	now := time.Date(2026, 7, 12, 20, 0, 0, 0, time.UTC)
	status := StatusEnvelope{APIVersion: APIVersion, Kind: "Status", GeneratedAt: now, Revision: 7, Data: Status{
		ControllerVersion: "v1", ControllerMode: "observe", HostMode: "idle",
		Live: Check{OK: true}, Ready: Check{Reasons: []string{"tick_missing"}}, QueueSLO: &Check{OK: true},
		HostPressure: HostPressure{AvailableMemoryMiB: 8192, FreeDiskGiB: 200, AdmissionAllowed: true, AdmissionReason: "capacity available"},
		Queues:       []Queue{}, Instances: []Instance{}, Observations: []Observation{}, Operations: OperationSummary{},
	}, Warnings: []Warning{}}
	encoded, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"apiVersion", "kind", "generatedAt", "revision", "data", "warnings"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing %s: %s", key, encoded)
		}
	}
}

// TestEffectiveOccupancySupportsFleetV1Handoff pins the compatibility rule
// EffectiveOccupancy documents. An older daemon never measured occupancy, so it
// omits the field; a CLI that rendered that absence as a failing check would
// report an incident on every fleet that has not been upgraded yet. Absence is
// an unspecified check — OK with no reasons — while a daemon that did measure is
// reported verbatim, including the reasons that name the starving hold.
func TestEffectiveOccupancySupportsFleetV1Handoff(t *testing.T) {
	assertHandoffCheck(t, "occupancy", Status.EffectiveOccupancy,
		func(check *Check) Status { return Status{OccupancyCheck: check} },
		"instance trf-xl-05bbe1c83f21fcd6 of profile xl has held 6 cpu")
}

// assertHandoffCheck pins the compatibility rule every Effective* accessor
// shares: an omitted check is UNSPECIFIED — OK with an empty, non-nil reason
// list — and a measured one is passed through verbatim. The distinction is the
// whole point of these accessors. A daemon that cannot see a condition must
// never render as a daemon that looked and found none.
func assertHandoffCheck(t *testing.T, name string, effective func(Status) Check,
	measured func(*Check) Status, reason string) {
	t.Helper()
	if got := effective(Status{}); !got.OK || got.Reasons == nil || len(got.Reasons) != 0 {
		t.Fatalf("omitted %s check = %#v, want an empty non-nil reason list", name, got)
	}
	want := Check{Reasons: []string{reason}}
	if got := effective(measured(&want)); got.OK || len(got.Reasons) != 1 || got.Reasons[0] != reason {
		t.Fatalf("reported %s check = %#v", name, got)
	}
}

// TestOccupancyRowsTravelAsAnAdditiveField proves the new per-instance rows are
// additive: a fleet holding nothing omits them entirely, so an older fleetctl
// parses byte-identically to what it always saw, while a fleet holding a vector
// publishes every field an operator judges the hold by.
func TestOccupancyRowsTravelAsAnAdditiveField(t *testing.T) {
	var empty Status
	encoded, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "occupancy") {
		t.Fatalf("a fleet holding nothing named occupancy: %s", encoded)
	}
	held := Status{Occupancy: []Occupancy{{Instance: "trf-xl-05bbe1c83f21fcd6", Profile: "xl",
		Repo: "rnw-community/rnw-community", CPU: 6, MemoryMiB: 12_288, AgeSeconds: 4500, BudgetSeconds: 2700,
		Warned: true, OverBudget: true, StarvesQueuedDemand: true, HelpsSet: 12}}}
	encoded, err = json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"instance":"trf-xl-05bbe1c83f21fcd6"`, `"profile":"xl"`,
		`"repo":"rnw-community/rnw-community"`, `"cpu":6`, `"memoryMiB":12288`, `"ageSeconds":4500`,
		`"budgetSeconds":2700`, `"warned":true`, `"overBudget":true`, `"starvesQueuedDemand":true`, `"helpsSet":12`} {
		if !strings.Contains(string(encoded), fragment) {
			t.Fatalf("occupancy row missing %s: %s", fragment, encoded)
		}
	}
}

// TestEffectiveProgressSupportsFleetV1Handoff pins the same rule for the drain
// progress check (ADR 0039). An older daemon could not see a stalled drain at
// all — which is the condition issue #233 ran in production unnamed — so its
// absence is an unspecified check rather than a measured pass, and a new CLI
// against it must not start failing every host that has not been upgraded.
func TestEffectiveProgressSupportsFleetV1Handoff(t *testing.T) {
	assertHandoffCheck(t, "drain progress", Status.EffectiveProgress,
		func(check *Check) Status { return Status{ProgressCheck: check} },
		"operation event-drain-x (deregister) has failed 67 times at stop")
}

func TestEffectiveQueueSLOSupportsFleetV1Handoff(t *testing.T) {
	if got := (Status{}).EffectiveQueueSLO(); !got.OK || len(got.Reasons) != 0 {
		t.Fatalf("missing queue SLO = %#v", got)
	}
	want := Check{Reasons: []string{"queue_incident"}}
	if got := (Status{QueueSLO: &want}).EffectiveQueueSLO(); got.OK || len(got.Reasons) != 1 {
		t.Fatalf("reported queue SLO = %#v", got)
	}
}

// TestEffectiveGuestLivenessSupportsFleetV1Handoff pins the same rule for the
// guest-liveness check (ADR 0040). An older daemon never asked a guest anything
// — which is exactly the fleet issue #236's eight runner deaths happened on — so
// its absence is an unspecified check rather than a measured pass. A daemon that
// looked and found nothing and a daemon that never looked must not read alike.
func TestEffectiveGuestLivenessSupportsFleetV1Handoff(t *testing.T) {
	assertHandoffCheck(t, "guest liveness", Status.EffectiveGuestLiveness,
		func(check *Check) Status { return Status{GuestLivenessCheck: check} },
		"instance trf-xl-0aacdbcc6653bd8a of profile xl stopped answering its guest probe 2m0s ago")
}

// A guest silence carries the measurement, the bound it was judged against, and
// the job that dies with it. The bound travels beside the measurement because
// two refusals is a hiccup or a verdict depending only on which bound.
func TestGuestSilenceRowCarriesTheBoundAndTheJob(t *testing.T) {
	encoded, err := json.Marshal(GuestSilence{Instance: "trf-xl-0aacdbcc6653bd8a", Profile: "xl",
		Repo: "rnw-community/rnw-community", CPU: 6, MemoryMiB: 12_288, Refusals: 5, SilenceSeconds: 120,
		RequiredRefusals: 5, WindowSeconds: 90, Unresponsive: true, RunID: 31_939_037_119, JobID: 93_540_000_001})
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"refusals":5`, `"silenceSeconds":120`, `"requiredRefusals":5`,
		`"windowSeconds":90`, `"unresponsive":true`, `"runId":31939037119`, `"jobId":93540000001`} {
		if !strings.Contains(string(encoded), fragment) {
			t.Fatalf("guest silence row missing %s: %s", fragment, encoded)
		}
	}
}

// TestEffectiveRunnerVersionCheckTreatsAbsenceAsAPass is the fleet.v1 handoff
// rule for the runner-version floor: a daemon that predates the check published
// no judgement, and the CLI must not invent a compliance answer it never gave.
func TestEffectiveRunnerVersionCheckTreatsAbsenceAsAPass(t *testing.T) {
	var status Status
	absent := status.EffectiveRunnerVersionCheck()
	if !absent.OK || len(absent.Reasons) != 0 {
		t.Fatalf("an unpublished check is an unspecified pass, got %+v", absent)
	}
	if absent.Reasons == nil {
		t.Fatal("reasons must render as an empty array, never as null")
	}
	reason := "linux base image carries actions/runner 2.335.1, below the 2.336.0 floor"
	status.RunnerVersionCheck = &Check{Reasons: []string{reason}}
	published := status.EffectiveRunnerVersionCheck()
	if published.OK || len(published.Reasons) != 1 || published.Reasons[0] != reason {
		t.Fatalf("a published judgement must pass through untouched, got %+v", published)
	}
}
