package telemetry

import (
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

// studioPressure is the mac studio at the moment of the 2026-08-25 incident:
// admitting nothing on its disk reserve, with roughly 58 GiB free against a
// 60 GiB floor, while every other guardrail was comfortable.
func studioPressure() HostPressureMetric {
	return HostPressureMetric{AvailableMemoryMiB: 8192, FreeDiskGiB: 58, SwapUsedMiB: 1024,
		CPUIdlePercent: 62, LoadAverage: 4.1, AdmissionAllowed: false, AdmissionReason: "disk reserve"}
}

func studioFloors() AdmissionFloors {
	return AdmissionFloors{MinFreeDiskGiB: 60, MinAvailableMemoryMiB: 2048,
		MaxSwapUsedMiB: 8192, MaxLoadAverage: 24}
}

// TestANodeAdmittingNothingIsAFinding is issue #286.
//
// The studio starved the whole fleet for about two and a half hours while
// `admissionAllowed: false` and `admissionReason: "disk reserve"` sat in
// `fleet status` and `fleet doctor` reported 10 of 11 checks OK, naming only the
// downstream queue-SLO symptom. The operator learned that jobs were slow. What
// was true is that the node was refusing every job, and why.
func TestANodeAdmittingNothingIsAFinding(t *testing.T) {
	result := admissionResult(Snapshot{HostPressure: studioPressure(), AdmissionFloors: studioFloors()})

	if result.OK {
		t.Fatal("a node refusing every job must not report a passing check")
	}
	detail := strings.Join(result.Reasons, " ")
	for _, want := range []string{"admitting no work", "disk reserve", "58", "60"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("the finding must name the reason and the measurement against its floor, missing %q: %q", want, detail)
		}
	}
}

// A blocked node reports the guard its OWN reason names, not whichever guard
// happens to have the least headroom. The reason is what refused it.
func TestABlockedNodeReportsTheGuardThatRefusedIt(t *testing.T) {
	pressure := studioPressure()
	pressure.AdmissionReason = "memory reserve"
	pressure.AvailableMemoryMiB = 1024

	detail := strings.Join(admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: studioFloors()}).Reasons, " ")

	if !strings.Contains(detail, "memory") || !strings.Contains(detail, "1024") {
		t.Fatalf("the refusing guard must be the one measured: %q", detail)
	}
}

// TestAnAdmittingNodeStillShowsHowCloseItIs is the warning half.
//
// The studio's free disk slid 72 -> 54 GiB over about six hours. That was
// obvious in hindsight and invisible at the time. A margin printed on every
// passing doctor run is the cheapest form of a warning and costs no threshold
// nobody would agree on.
func TestAnAdmittingNodeStillShowsHowCloseItIs(t *testing.T) {
	pressure := studioPressure()
	pressure.AdmissionAllowed = true
	pressure.AdmissionReason = "capacity available"
	pressure.FreeDiskGiB = 72

	result := admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: studioFloors()})

	if !result.OK {
		t.Fatal("an admitting node passes")
	}
	detail := strings.Join(result.Reasons, " ")
	if !strings.Contains(detail, "nearest floor") || !strings.Contains(detail, "disk 72") {
		t.Fatalf("a passing check must still show the tightest margin: %q", detail)
	}
}

// The nearest floor is the guard with the least RELATIVE headroom, so a node
// close on memory is not reported as close on disk merely because the numbers
// are larger.
func TestTheNearestFloorIsTheTightestOneNotTheLargestNumber(t *testing.T) {
	pressure := studioPressure()
	pressure.AdmissionAllowed = true
	pressure.AdmissionReason = "capacity available"
	pressure.FreeDiskGiB = 600
	pressure.AvailableMemoryMiB = 2100

	detail := strings.Join(admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: studioFloors()}).Reasons, " ")

	if !strings.Contains(detail, "memory") {
		t.Fatalf("the tightest guard is memory here: %q", detail)
	}
}

// A floor the operator never configured is not rendered. A node with no disk
// floor is not zero GiB away from one.
func TestAnUnconfiguredFloorIsNotReported(t *testing.T) {
	pressure := studioPressure()
	pressure.AdmissionAllowed = true
	pressure.AdmissionReason = "capacity available"

	result := admissionResult(Snapshot{HostPressure: pressure})

	if !result.OK || len(result.Reasons) != 0 {
		t.Fatalf("with no configured floors there is nothing to report: %#v", result)
	}
}

// A refusal whose reason is outside the closed vocabulary is still a refusal.
// The check must never render upstream text, and must never pass because it
// failed to recognise a word.
func TestAnUnrecognisedRefusalIsStillAFinding(t *testing.T) {
	pressure := studioPressure()
	pressure.AdmissionReason = "Bearer AAABBBCCC"

	result := admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: studioFloors()})

	if result.OK {
		t.Fatal("an unrecognised reason must not turn a refusal into a pass")
	}
	if strings.Contains(strings.Join(result.Reasons, " "), "Bearer") {
		t.Fatalf("unclassified text reached the finding: %v", result.Reasons)
	}
}

// The accessor and the status document are the same function of one snapshot,
// so they can never disagree about whether this node is taking work.
func TestTheAccessorAgreesWithTheDocument(t *testing.T) {
	health, _ := newTestHealth(t)
	if err := health.SetHostPressure(studioPressure()); err != nil {
		t.Fatalf("SetHostPressure: %v", err)
	}

	if health.Admission().OK {
		t.Fatal("the accessor must report the same refusal the document does")
	}
}

// A host that has not been observed yet has not refused anything. A fresh
// observe-mode daemon sits in exactly this state, and reading its zero-valued
// pressure as "admitting no work" turned every observe smoke run red -- which is
// the silence-read-as-fault this check exists to end, committed by the check.
func TestAnUnobservedHostIsNotARefusal(t *testing.T) {
	result := admissionResult(Snapshot{AdmissionFloors: studioFloors()})

	if !result.OK {
		t.Fatalf("an unobserved host must not be reported as refusing work: %v", result.Reasons)
	}
	if strings.Join(result.Reasons, " ") != "host pressure not yet observed" {
		t.Fatalf("silence must be reported as silence, not as health: %v", result.Reasons)
	}
}

// TestANodeOutOfInodesNamesInodes is issue #423. ubuntu-vitalii ran out of
// inodes with 29 GiB free, and the finding must say inodes: "disk reserve" or a
// generic refusal would send the operator to look for bytes that are there.
func TestANodeOutOfInodesNamesInodes(t *testing.T) {
	pressure := HostPressureMetric{AvailableMemoryMiB: 40960, FreeDiskGiB: 29, FreeInodes: 0, TotalInodes: 60850176,
		CPUIdlePercent: 80, LoadAverage: 2, AdmissionReason: "inode reserve"}
	floors := AdmissionFloors{MinFreeDiskGiB: 20, MinFreeInodePercent: 5, MinAvailableMemoryMiB: 1024}

	result := admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: floors})

	if result.OK {
		t.Fatal("a node out of inodes must not pass its admission check")
	}
	detail := strings.Join(result.Reasons, " ")
	for _, want := range []string{"admitting no work: inode reserve", "inodes 0 free of 60850176", "floor 5%"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing %q: %q", want, detail)
		}
	}
}

// TestAShortDiskIsNamed is issue #616: a node can measure more than one disk.
func TestAShortDiskIsNamed(t *testing.T) {
	pressure := HostPressureMetric{FreeDiskGiB: 4, DiskMount: "/srv", FreeInodes: 1, TotalInodes: 100, InodeMount: "/home"}
	floors := AdmissionFloors{MinFreeDiskGiB: 20, MinFreeInodePercent: 5}
	for reason, want := range map[string]string{
		"disk reserve":  "disk 4 GiB free on /srv, floor 20",
		"inode reserve": "inodes 1 free of 100 (1.0%) on /home, floor 5%",
	} {
		pressure.AdmissionReason = reason
		if got := admissionMargin(pressure, floors); got != want {
			t.Errorf("margin = %q, want %q", got, want)
		}
	}
}

// TestAnInodeFloorIsTheNearestWhenItIsTightest shows the slide toward the inode
// floor before it arrives, and never measures a filesystem with no inode limit.
func TestAnInodeFloorIsTheNearestWhenItIsTightest(t *testing.T) {
	pressure := HostPressureMetric{AvailableMemoryMiB: 40960, FreeDiskGiB: 200, FreeInodes: 4_000_000,
		TotalInodes: 60_000_000, CPUIdlePercent: 80, LoadAverage: 2, AdmissionAllowed: true,
		AdmissionReason: "capacity available"}
	floors := AdmissionFloors{MinFreeDiskGiB: 20, MinFreeInodePercent: 5, MinAvailableMemoryMiB: 1024}

	detail := strings.Join(admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: floors}).Reasons, " ")
	if !strings.Contains(detail, "nearest floor: inodes 4000000 free of 60000000 (6.7%), floor 5%") {
		t.Fatalf("the inode floor is the tightest: %q", detail)
	}

	pressure.FreeInodes, pressure.TotalInodes = 0, 0
	detail = strings.Join(admissionResult(Snapshot{HostPressure: pressure, AdmissionFloors: floors}).Reasons, " ")
	if strings.Contains(detail, "inodes") {
		t.Fatalf("a filesystem with no inode limit has no inode margin: %q", detail)
	}
}

func TestInodeReserveIsAPublishableReasonAndCountsAreValidated(t *testing.T) {
	health, _ := newTestHealth(t)
	valid := HostPressureMetric{FreeDiskGiB: 29, TotalInodes: 10, AdmissionReason: "inode reserve"}
	if err := health.SetHostPressure(valid); err != nil {
		t.Fatalf("inode reserve refused: %v", err)
	}
	for name, metric := range map[string]HostPressureMetric{
		"negative free":      {FreeInodes: -1, TotalInodes: 10, AdmissionReason: "inode reserve"},
		"negative total":     {TotalInodes: -1, AdmissionReason: "inode reserve"},
		"more free than all": {FreeInodes: 11, TotalInodes: 10, AdmissionReason: "inode reserve"},
	} {
		if err := health.SetHostPressure(metric); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestSwapReserveIsAPublishableReason is issue #546: a refusal the guard can
// return must be one health accepts, or the last published pressure, which may
// read "capacity available", would stand for a node that is admitting nothing.
// It is measured like every other floor: what is left of the swap against the
// reserve, not whichever other floor happens to be nearest.
func TestSwapReserveIsAPublishableReason(t *testing.T) {
	refused := HostPressureMetric{AvailableMemoryMiB: 11_600, FreeDiskGiB: 400, SwapUsedMiB: 8191, SwapTotalMiB: 8191,
		AdmissionReason: "swap reserve"}
	health, _ := newTestHealth(t)
	if err := health.SetHostPressure(refused); err != nil {
		t.Fatalf("swap reserve refused: %v", err)
	}
	floors := AdmissionFloors{MinFreeDiskGiB: 20, MinAvailableMemoryMiB: 1024, MaxSwapUsedMiB: 1024, MinFreeSwapMiB: 1024}
	detail := strings.Join(admissionResult(Snapshot{HostPressure: refused, AdmissionFloors: floors}).Reasons, " ")
	if detail != "node is admitting no work: swap reserve (swap 0 MiB free, floor 1024)" {
		t.Fatalf("a swap-reserve refusal must be measured against its own floor: %q", detail)
	}
	// A host with no fixed swap total, or less swap than the floor, has no
	// reserve to be near.
	for _, total := range []int64{0, 512} {
		admitting := refused
		admitting.SwapUsedMiB, admitting.SwapTotalMiB = total, total
		admitting.AdmissionAllowed, admitting.AdmissionReason = true, "capacity available"
		margin := admissionMargin(admitting, AdmissionFloors{MinFreeSwapMiB: 1024, MinAvailableMemoryMiB: 1024})
		if strings.Contains(margin, "swap") {
			t.Fatalf("swap total %d rendered a reserve margin: %q", total, margin)
		}
	}
	if err := health.SetHostPressure(HostPressureMetric{SwapTotalMiB: -1, AdmissionReason: "swap reserve"}); err == nil {
		t.Fatal("a negative swap total was accepted")
	}
}

// TestMetricsPublishTheSwapTotal: the free swap the reserve decides on is
// reproducible from the metrics and from the status document.
func TestMetricsPublishTheSwapTotal(t *testing.T) {
	metric := issue480PressureMetric()
	metric.SwapTotalMiB = 8191
	if rendered := swapRateMetrics(t, metric); !strings.Contains(rendered, "fleet_host_swap_total_mib 8191\n") {
		t.Fatalf("metrics missing the swap total:\n%s", rendered)
	}
	health, _ := newTestHealth(t)
	if err := health.SetHostPressure(metric); err != nil {
		t.Fatal(err)
	}
	ok := HealthResult{OK: true}
	status := statusEnvelope(health.Snapshot(), "v", "authority", ok, ok, ok, ok, ok, ok, ok, ok, ok).Data.HostPressure
	if status.SwapTotalMiB != 8191 {
		t.Fatalf("status host pressure lost the swap total: %+v", status)
	}
}

// TestAStalledAssignmentHoldIsAPublishableReason is issue #558: a node whose guests
// stopped starting its jobs refuses admission by name, and that name must reach
// `fleet status` and fail the admission row, or the hold is the silent refusal
// issue #286 exists to forbid.
func TestAStalledAssignmentHoldIsAPublishableReason(t *testing.T) {
	held := HostPressureMetric{AvailableMemoryMiB: 20_000, FreeDiskGiB: 76, AdmissionReason: domain.StallHoldAdmissionReason}
	health, _ := newTestHealth(t)
	if err := health.SetHostPressure(held); err != nil {
		t.Fatalf("a stalled-assignment hold was refused: %v", err)
	}
	result := admissionResult(Snapshot{HostPressure: held, AdmissionFloors: AdmissionFloors{MinFreeDiskGiB: 25}})
	if result.OK {
		t.Fatal("a node holding for stalled assignments admits no work and must say so")
	}
	if detail := strings.Join(result.Reasons, " "); !strings.HasPrefix(detail, "node is admitting no work: stalled assignments") {
		t.Fatalf("the refusal must carry its own name: %q", detail)
	}
}
