package executor

import "testing"

// issue546Guard is ubuntu-vitalii's deployed configuration with the swap
// reserve at its shipped default.
func issue546Guard() Guardrails {
	return Guardrails{MinFreeDiskGB: 20, MinAvailableMemoryMB: 1024, MaxSwapUsedMB: 1024, MinFreeSwapMB: 1024,
		MaxLoadAverage: 22, MinCPUidlePercent: 15}
}

// issue546Snapshot is ubuntu-vitalii on 2026-11-30 (issue #546): swap
// exhausted at 8191 of 8191 MiB, so the kernel has nothing left to page out to
// and the swap-out rate reads zero, while `/proc/pressure/memory` reports tasks
// stalled on memory 39.76% of the last ten seconds. Every CI container on the
// host lost processes to the global OOM killer that day.
func issue546Snapshot() HostSnapshot {
	return HostSnapshot{Freshness: Fresh, AvailableMemoryMB: 11_600, FreeDiskGB: 400,
		SwapUsedMB: 8191, SwapTotalMB: 8191, CPUidlePercent: 45, LoadAverage: 9,
		SwapOutRatePerSecond: 0, SwapOutRateObserved: true,
		MemoryStallPercent: 39.76, MemoryStallObserved: true}
}

// TestSwapReserveRefusesAHostWithNoSwapLeft is issue #546. The swap-pressure
// gate reads the page-out rate, and a host whose swap is exhausted cannot page
// out at all: the rate falls to zero exactly when the host has no cushion
// left, and the gate opened onto a host that was OOM-killing its guests.
func TestSwapReserveRefusesAHostWithNoSwapLeft(t *testing.T) {
	decision := issue546Guard().Evaluate(issue546Snapshot(), AdmissionRequest{})
	if decision.Allowed || decision.Reason != "swap reserve" {
		t.Fatalf("decision = %#v, want refused on swap reserve", decision)
	}
}

// TestSwapReserveKeepsColdResidueOpen is issue #480's guarantee, kept: swap
// full of cold pages on a host whose tasks are not waiting on memory is not
// pressure, so the reserve, like the swap ceiling, is corroborated by the
// observed memory stall.
func TestSwapReserveKeepsColdResidueOpen(t *testing.T) {
	snapshot := issue546Snapshot()
	snapshot.AvailableMemoryMB, snapshot.MemoryStallPercent = 38_402, 0.54
	if decision := issue546Guard().Evaluate(snapshot, AdmissionRequest{}); !decision.Allowed {
		t.Fatalf("cold residue closed the gate: %#v", decision)
	}
}

func TestSwapReserveBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Guardrails, *HostSnapshot)
		allowed bool
	}{
		{"exhausted and stalled", func(*Guardrails, *HostSnapshot) {}, false},
		{"just under the floor", func(_ *Guardrails, s *HostSnapshot) { s.SwapUsedMB = s.SwapTotalMB - 1023 }, false},
		{"exactly at the floor", func(_ *Guardrails, s *HostSnapshot) { s.SwapUsedMB = s.SwapTotalMB - 1024 }, true},
		// A host that does not report a stall fails closed, as the swap ceiling does.
		{"stall unobserved", func(_ *Guardrails, s *HostSnapshot) { s.MemoryStallObserved, s.MemoryStallPercent = false, 0 }, false},
		{"stall threshold is the configured one", func(g *Guardrails, _ *HostSnapshot) { g.MemoryStallPercent = 50 }, true},
		// No swap configured, or a platform that does not report a fixed total
		// (macOS grows swap on demand): there is no reserve to fall below.
		{"no swap total", func(_ *Guardrails, s *HostSnapshot) { s.SwapTotalMB = 0 }, true},
		// A swap smaller than the floor has no reserve to keep: the floor would
		// close the node for as long as it holds a single page.
		{"swap smaller than the floor", func(_ *Guardrails, s *HostSnapshot) { s.SwapTotalMB, s.SwapUsedMB = 512, 512 }, true},
		// A swap exactly the size of the floor is a reserve the host can fall
		// below: only a smaller one is exempt.
		{"swap equal to the floor", func(_ *Guardrails, s *HostSnapshot) { s.SwapTotalMB, s.SwapUsedMB = 1024, 1024 }, false},
		{"floor unset", func(g *Guardrails, _ *HostSnapshot) { g.MinFreeSwapMB = 0 }, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			guard, snapshot := issue546Guard(), issue546Snapshot()
			test.mutate(&guard, &snapshot)
			decision := guard.Evaluate(snapshot, AdmissionRequest{})
			if decision.Allowed != test.allowed {
				t.Fatalf("decision = %#v, want allowed=%v", decision, test.allowed)
			}
			if !test.allowed && decision.Reason != "swap reserve" {
				t.Fatalf("reason = %q, want swap reserve", decision.Reason)
			}
		})
	}
}
