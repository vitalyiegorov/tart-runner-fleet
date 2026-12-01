package replay_test

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/linux"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
)

// Replay of ubuntu-vitalii on 2026-11-30, issue #546.
//
// Non-fleet load (two mysqld, vite and Nest dev servers) filled the host. Swap
// was exhausted, 8191 of 8191 MiB, so the kernel had nothing left to page out
// to and pswpout stood still: the swap-out rate read zero. PSI read
// `full avg10=39.76`. The swap-pressure gate decides on the page-out rate, so
// it opened onto a host that killed processes in seven CI containers with the
// global OOM killer that day (every kill CONSTRAINT_NONE).
//
// This drives the real Linux probe over five 20-second ticks, so the replay
// includes how the swap total is read and how the rate is derived.
func issue546Ticks(t *testing.T, pressure string) []domain.Observation[domain.Host] {
	t.Helper()
	files := fstest.MapFS{
		"proc/meminfo": {Data: []byte("MemTotal: 62327344 kB\nMemAvailable: 11878400 kB\n" +
			"SwapTotal: 8388604 kB\nSwapFree: 188 kB\n")},
		"proc/stat":            {Data: []byte("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 100 0 100 800 0 0 0 0 0 0\n")},
		"proc/loadavg":         {Data: []byte("9.02 8.88 8.40 3/2048 88123\n")},
		"proc/vmstat":          {Data: []byte("pswpout 296185580\n")},
		"proc/pressure/memory": {Data: []byte(pressure)},
	}
	now := time.Date(2026, 11, 30, 18, 20, 0, 0, time.UTC)
	probe := &linux.Probe{FS: files, Disk: inodeDisk{inodes: btrfsInodeBody}, Now: func() time.Time { return now }}
	inventory := app.ProductionInventory{Store: nodeCStore{}, Executor: nodeCExecutor{}, Host: probe,
		Capacity: domain.Resources{CPU: 12, MemoryMB: 28_672, Slots: 6},
		Guards: executor.Guardrails{MinFreeDiskGB: 20, MinAvailableMemoryMB: 1024, MaxSwapUsedMB: 1024,
			MinFreeSwapMB: 1024, MaxLoadAverage: 22, MinCPUidlePercent: 15}}
	var observations []domain.Observation[domain.Host]
	for range 5 {
		_, host := inventory.Observe(context.Background())
		observations = append(observations, host)
		now = now.Add(20 * time.Second)
	}
	return observations
}

// TestIssue546ExhaustedSwapClosesTheGate: every tick refuses, including the
// ones after the first, whose measured swap-out rate is zero.
func TestIssue546ExhaustedSwapClosesTheGate(t *testing.T) {
	for tick, host := range issue546Ticks(t, "some avg10=41.20 avg60=30.11 avg300=12.40 total=25779648423\n"+
		"full avg10=39.76 avg60=28.02 avg300=11.93 total=22687625812\n") {
		pressure := host.Value.Pressure
		if !host.Usable() || pressure.SwapUsedMB != 8191 || pressure.AvailableMemoryMB != 11_600 {
			t.Fatalf("tick %d: the 2026-11-30 sample was not reproduced: %#v", tick, host)
		}
		if tick > 0 && (!pressure.SwapOutRateObserved || pressure.SwapOutRatePerSecond != 0) {
			t.Fatalf("tick %d: rate = %v observed=%v, want 0 measured", tick,
				pressure.SwapOutRatePerSecond, pressure.SwapOutRateObserved)
		}
		if pressure.AdmissionAllowed || host.Value.Available.MemoryMB != 0 {
			t.Fatalf("tick %d: a host with no swap left admitted work: %q, available %d MiB", tick,
				pressure.AdmissionReason, host.Value.Available.MemoryMB)
		}
	}
}

// TestIssue546ColdResidueStillAdmits: the same exhausted swap with no task
// waiting on memory is issue #480's cold residue, and stays open.
func TestIssue546ColdResidueStillAdmits(t *testing.T) {
	for tick, host := range issue546Ticks(t, "some avg10=0.54 avg60=0.61 avg300=0.48 total=912837465\n"+
		"full avg10=0.21 avg60=0.25 avg300=0.19 total=401928374\n") {
		if !host.Value.Pressure.AdmissionAllowed {
			t.Fatalf("tick %d: cold swap residue closed the gate: %q", tick, host.Value.Pressure.AdmissionReason)
		}
	}
}
