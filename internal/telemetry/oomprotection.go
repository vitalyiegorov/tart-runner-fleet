package telemetry

import (
	"strconv"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// OOMProtectionMetric is this node's published answer to one question: does
// the host OOM killer rank its container guests below every root-owned
// process? Guests, conmon and job steps all inherit the daemon's own
// oom_score_adj (ADR 0103), so that one value answers it. On ubuntu-vitalii on
// 2026-11-30 the answer was no: steps at 200 died before a 7.8 GB mysqld at 0
// (issues #546, #548).
type OOMProtectionMetric struct {
	// RunsContainerGuests reports a Linux node with a container backend, the
	// only node whose guests share the host's OOM killer with the owner's load.
	RunsContainerGuests bool
	// GuestOOMScoreAdj is the daemon's /proc/self/oom_score_adj; meaningful
	// only when Measured.
	GuestOOMScoreAdj int
	Measured         bool
}

// SetOOMProtection publishes the node's OOM posture. The adjustment is fixed
// when the daemon starts, so it is stated once at startup.
func (h *Health) SetOOMProtection(metric OOMProtectionMetric) {
	h.mu.Lock()
	h.revision++
	h.oomProtection = &metric
	h.mu.Unlock()
}

// OOMProtection judges the published posture.
func (h *Health) OOMProtection() HealthResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return oomProtectionResult(h.oomProtection)
}

// oomProtectionResult is the judgement itself, shared by the health check and
// the versioned status envelope so the two can never disagree. Guests are
// protected when they run below 0, the value root-owned services run at: the
// setup sizes the value so a guest's largest process still scores below zero
// (ADR 0104). An unread value is unknown, never protected.
func oomProtectionResult(metric *OOMProtectionMetric) HealthResult {
	if metric == nil || !metric.RunsContainerGuests {
		return HealthResult{OK: true, Reasons: []string{}}
	}
	if !metric.Measured {
		return HealthResult{OK: false, Reasons: []string{
			"the daemon could not read its own oom_score_adj, so whether container guests are protected from the host OOM killer is unknown (ADR 0104)"}}
	}
	if metric.GuestOOMScoreAdj < 0 {
		return HealthResult{OK: true, Reasons: []string{}}
	}
	return HealthResult{OK: false, Reasons: []string{
		"guests run at oom_score_adj " + strconv.Itoa(metric.GuestOOMScoreAdj) +
			", not below the 0 of root-owned services: the host OOM killer can take a job step before a larger non-fleet process (#546); " +
			"run deploy/oom-protection/oom-protection.sh as root, then restart the daemon (ADR 0104)"}}
}

// oomProtectionRow projects the posture into the versioned surface.
func oomProtectionRow(snapshot Snapshot) *adminapi.OOMProtection {
	metric := snapshot.OOMProtection
	if metric == nil {
		return nil
	}
	row := &adminapi.OOMProtection{RunsContainerGuests: metric.RunsContainerGuests}
	if metric.Measured {
		adj := metric.GuestOOMScoreAdj
		row.GuestOOMScoreAdj = &adj
	}
	return row
}
