package telemetry

import (
	"strconv"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// OOMProtectionMetric is this node's published answer to one question: does
// the host OOM killer rank its container guests below every process at
// oom_score_adj 0 or above? Guests, conmon and job steps all inherit the
// daemon's own value (ADR 0103), so that one value answers it, against a
// target sized from the largest Linux profile (ADR 0104). On ubuntu-vitalii on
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
	// Target is the highest value that protects the largest profile's guest
	// on this host, read fresh each time status is published because the
	// host's swap can change under a running daemon; false when unknown.
	Target func() (int, bool)
	// Command is the exact setup command for this node's unit and profiles.
	Command string
}

// SetOOMProtection publishes the node's OOM posture. The adjustment is fixed
// when the daemon starts, so it is stated once at startup.
func (h *Health) SetOOMProtection(metric OOMProtectionMetric) {
	h.mu.Lock()
	h.revision++
	h.oomProtection = &metric
	h.mu.Unlock()
}

// oomPosture is one reading of the posture: the metric and its target, read
// once so the check and the row of one status document agree.
type oomPosture struct {
	metric   *OOMProtectionMetric
	required int
	sized    bool
}

func readOOMPosture(metric *OOMProtectionMetric) oomPosture {
	posture := oomPosture{metric: metric}
	if metric != nil && metric.RunsContainerGuests && metric.Target != nil {
		posture.required, posture.sized = metric.Target()
	}
	return posture
}

// frozen returns the metric with its target fixed at this reading, so every
// part of one status document sees the same target.
func (p oomPosture) frozen() *OOMProtectionMetric {
	if p.metric == nil {
		return nil
	}
	metric := *p.metric
	required, sized := p.required, p.sized
	metric.Target = func() (int, bool) { return required, sized }
	return &metric
}

// etagSuffix names the target in the status ETag; empty where none applies.
func (p oomPosture) etagSuffix() string {
	switch {
	case p.metric == nil || !p.metric.RunsContainerGuests:
		return ""
	case p.sized:
		return "-oom" + strconv.Itoa(p.required)
	default:
		return "-oom?"
	}
}

// oomProtectionResult judges the published posture for the versioned status
// envelope. Guests are protected at or below the target. An unread value or
// target is unknown, never protected, and -1000 is refused because it also
// exempts guests from their own container's limit.
func oomProtectionResult(posture oomPosture) HealthResult {
	metric := posture.metric
	if metric == nil || !metric.RunsContainerGuests {
		return HealthResult{OK: true, Reasons: []string{}}
	}
	fail := func(reason string) HealthResult { return HealthResult{OK: false, Reasons: []string{reason}} }
	if !metric.Measured {
		return fail("the daemon could not read its own oom_score_adj, so whether container guests are protected from the host OOM killer is unknown (ADR 0104)")
	}
	adj := strconv.Itoa(metric.GuestOOMScoreAdj)
	if metric.GuestOOMScoreAdj == -1000 {
		return fail("guests run at oom_score_adj -1000, which also exempts them from their own container's memory limit: the cgroup OOM has nothing it may kill; run " +
			metric.Command + " (ADR 0104)")
	}
	if !posture.sized {
		return fail("guests run at oom_score_adj " + adj +
			", and the target is unknown: the daemon could not size it from its largest Linux profile and /proc/meminfo (ADR 0104)")
	}
	if metric.GuestOOMScoreAdj <= posture.required {
		return HealthResult{OK: true, Reasons: []string{}}
	}
	return fail("guests run at oom_score_adj " + adj + "; the largest profile on this host needs " +
		strconv.Itoa(posture.required) + " or lower, or the host OOM killer can take a job step before a process at 0 (#546); run " +
		metric.Command + ", and the daemon takes it at its next restart (ADR 0104)")
}

// oomProtectionRow projects the posture into the versioned surface.
func oomProtectionRow(posture oomPosture) *adminapi.OOMProtection {
	metric := posture.metric
	if metric == nil {
		return nil
	}
	row := &adminapi.OOMProtection{RunsContainerGuests: metric.RunsContainerGuests}
	if metric.Measured {
		adj := metric.GuestOOMScoreAdj
		row.GuestOOMScoreAdj = &adj
	}
	if posture.sized {
		required := posture.required
		row.RequiredOOMScoreAdj = &required
	}
	return row
}
