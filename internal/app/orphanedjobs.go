package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
)

// ScaleSetAssignment is one audit reading, including whether its timestamp is fresh.
// A missing or stale reading is unknown, never evidence of zero assignment.
type ScaleSetAssignment struct {
	ObservedAt time.Time
	Scope      string
	ID         int64
	Name       string
	Labels     []string
	Assigned   int
	Fresh      bool
	// UnassignedSince is an earlier reading since which every audit saw no job
	// assigned to the set, for longer than scalesetaudit.TakeBack; zero if none is.
	UnassignedSince time.Time
}

// speaksFor reports whether the reading can settle a job, so that no recovery
// cancels one that GitHub is taking back from a dead runner. A zero must have stood
// since after the job came: a set that waited with it reads one, and an audit from
// before it cannot tell a job nobody holds from one GitHub is taking back (ADR 0115).
// REST cuts the job's time to the second.
func (row ScaleSetAssignment) speaksFor(createdAt time.Time) bool {
	return row.Fresh && (row.Assigned > 0 || !row.UnassignedSince.Before(createdAt.Add(time.Second)))
}

func (row ScaleSetAssignment) freshForRecovery(now, createdAt time.Time, threshold, maxAge time.Duration) bool {
	return row.speaksFor(createdAt) && recoveryAuditFresh(row.ObservedAt, now, createdAt.Add(threshold), maxAge)
}

// orphanCandidates is the shared ADR 0098 predicate; REST cannot identify concurrency holds.
func (c DemandCoordinator) orphanCandidates(ctx context.Context, bindings []Binding, snapshot GitHubQueueSnapshot, slo time.Duration) ([]githubscaleset.WorkflowJob, error) {
	candidates, _, err := c.classifyOrphans(ctx, bindings, snapshot, slo, 0)
	return candidates, err
}

// classifyOrphans partitions threshold-aged queued REST jobs matching local
// bindings into ADR 0098 candidates (every matching audited set fresh and
// assigned=0, no local vouched demand) and jobs whose audit coverage is missing
// or stale while no local demand vouches for them (issue #520).
func (c DemandCoordinator) classifyOrphans(ctx context.Context, bindings []Binding, snapshot GitHubQueueSnapshot, threshold, auditMaxAge time.Duration) (candidates, needAudit []githubscaleset.WorkflowJob, err error) {
	if snapshot == nil || threshold <= 0 {
		return nil, nil, nil
	}
	now := c.now()
	readings := map[int64]map[string]bool{}
	for _, job := range snapshot.QueuedJobs() {
		if job.Status != "queued" || !job.QueueTimeExact || job.CreatedAt.IsZero() || now.Sub(job.CreatedAt) < threshold {
			continue
		}
		matched, err := matchingBindings(bindings, job)
		if err != nil {
			return nil, nil, err
		}
		if len(matched) == 0 {
			continue
		}
		allUnassigned, anyIncomplete, locallyVouched := true, false, false
		for _, binding := range matched {
			unassigned, complete := c.auditStatus(*binding, job, now, threshold, auditMaxAge)
			if !complete {
				anyIncomplete = true
			}
			if !unassigned {
				allUnassigned = false
			}
			if !unassigned && complete {
				continue
			}
			key := binding.durableKey()
			vouched, seen := readings[key]
			if !seen {
				vouched, err = c.vouchedJobs(ctx, *binding)
				if err != nil {
					return nil, nil, err
				}
				readings[key] = vouched
			}
			if vouched[restJobKey(job.ID)] || vouched[restCorrelationKey(job.Repository.Owner, job.Repository.Name, job.RunID, job.Name)] {
				locallyVouched = true
				allUnassigned = false
			}
		}
		if allUnassigned {
			candidates = append(candidates, job)
		} else if anyIncomplete && !locallyVouched {
			needAudit = append(needAudit, job)
		}
	}
	return candidates, needAudit, nil
}

// UndeliveredJobs retains ADR 0098's read-only candidate diagnosis.
func (c DemandCoordinator) UndeliveredJobs(ctx context.Context, bindings []Binding, snapshot GitHubQueueSnapshot, slo time.Duration) ([]string, error) {
	candidates, err := c.orphanCandidates(ctx, bindings, snapshot, slo)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, job := range candidates {
		repo := job.Repository.Owner + "/" + job.Repository.Name
		findings = append(findings, fmt.Sprintf("%s run %d job %d: queued for %.0fm; unassigned job candidate: every matching audited set reports assigned=0 with no local runner demand. Rule out a concurrency group hold and a sibling backlog first. Operator remedy only after confirming the run is not held by a concurrency group: gh run cancel %d -R %s; then gh run rerun %d --failed -R %s", repo, job.RunID, job.ID, c.now().Sub(job.CreatedAt).Minutes(), job.RunID, repo, job.RunID, repo))
	}
	sort.Strings(findings)
	return findings, nil
}

// auditStatus requires local coverage and fresh readings across all matching
// sets in the scope, including siblings. A fresh non-zero assignment on any
// matching set settles it: unassigned=false with complete=true, wherever it sits
// in the audit, so a healthy sibling backlog never triggers an out-of-cycle
// audit even beside a stale row. Otherwise a missing or stale matching row
// leaves complete=false.
func (c DemandCoordinator) auditStatus(binding Binding, job githubscaleset.WorkflowJob, now time.Time, threshold, auditMaxAge time.Duration) (unassigned, complete bool) {
	local, stale, assigned := false, false, false
	for _, row := range c.AuditedAssignments {
		if !strings.EqualFold(row.Scope, binding.Scope) {
			continue
		}
		if row.ID != binding.ScaleSetID && !containsFold(job.Labels, row.Name) && !advertisesEveryRoutingLabel(row.Labels, job.Labels) {
			continue
		}
		if !row.freshForRecovery(now, job.CreatedAt, threshold, auditMaxAge) {
			stale = true
			continue
		}
		assigned = assigned || row.Assigned != 0
		local = local || row.ID == binding.ScaleSetID
	}
	switch {
	case assigned:
		return false, true
	case stale:
		return false, false
	default:
		return local, local
	}
}
