package simulation_test

import (
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

// A repository at its cap of one always has another small job, and one large job that
// needs the whole node. The small ones held its slot for as long as they came.
func TestIssue625ARepositoryDoesNotStarveItsOwnLargeJob(t *testing.T) {
	node := multiScopeLinuxNode("node", 0, 4, 16_384, 3)
	node.Scheduler.RepoCaps["a/repo"], node.PhysicalCPU = 1, 8
	fleet := newMultiNodeFleet(t, []worldConfig{node}, 260, false)
	defer fleet.close()
	fleet.arriveOnNode(0, "a/repo", "small", "push", 0)
	var large *simJob
	handed := 0
	for tick := 1; tick <= 240; tick++ {
		fleet.step(t, tick)
		switch {
		case tick == 6:
			large = fleet.queueAt(0, "a/repo", "large")
		case tick > 6 && tick <= 200:
			// GitHub hands the next one over as soon as the set offers a slot.
			if fleet.arriveOnNode(0, "a/repo", "small", "push", 0) != nil {
				handed++
			}
		}
	}
	waited := large.startedAt.Sub(large.queuedAt)
	t.Logf("the large job waited %s, and %d small jobs were handed over", waited, handed)
	if large.startedAt.IsZero() || waited > 30*time.Minute || handed < 10 {
		t.Fatal("the small jobs of its own repository starved it")
	}
}

// A scope that holds nothing here is not passed over while the only slot of its
// repository is kept for its own large job. With a second slot it is, and also when that
// large job is gone.
func TestIssue625AKeptSlotIsNoPassOver(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		limit    int
		headGone bool
		reported bool
	}{"the only slot": {limit: 1}, "a second slot": {limit: 2, reported: true}, "the head is gone": {limit: 1, headGone: true, reported: true}} {
		cfg := containerNodeWorld()
		cfg.ScopeShareN = 0
		cfg.Scheduler.RepoCaps = map[string]int{"a/repo": test.limit, "c/repo": 4}
		live := []domain.Instance{oracleInstance(cfg, "trf-large-1", "c/repo", "large"), oracleInstance(cfg, "trf-large-2", "c/repo", "large")}
		head, small, other := oracleDemand(cfg, "a/repo", 8, 25*time.Minute, "xl"), oracleDemand(cfg, "a/repo", 9, 24*time.Minute, "small"), oracleDemand(cfg, "c/repo", 10, 23*time.Minute, "small")
		demands := []domain.Demand{head, small, other}
		if test.headGone {
			demands = demands[1:]
		}
		observation := admitting(oracleObservation(0, demands, live, domain.Resources{CPU: 4, MemoryMB: 16_384, Slots: 2}, reservationOf(cfg, head)), other)
		if findings := scopeShareChecker(cfg)(&world{}, observation); (len(findings) > 0) != test.reported {
			t.Errorf("%s: %d findings, want one = %t", name, len(findings), test.reported)
		}
	}
}

// A head that comes and goes does not wipe out the pass-overs before it.
func TestIssue625AKeptSlotKeepsTheCount(t *testing.T) {
	t.Parallel()
	cfg := containerNodeWorld()
	cfg.ScopeShareN = 1
	cfg.Scheduler.RepoCaps = map[string]int{"a/repo": 1, "c/repo": 4}
	live := []domain.Instance{oracleInstance(cfg, "trf-large-1", "c/repo", "large"), oracleInstance(cfg, "trf-large-2", "c/repo", "large")}
	head, small := oracleDemand(cfg, "a/repo", 8, 25*time.Minute, "xl"), oracleDemand(cfg, "a/repo", 9, 24*time.Minute, "small")
	check := scopeShareChecker(cfg)
	var findings []finding
	for tick, reservation := range []*domain.Reservation{nil, reservationOf(cfg, head), nil} {
		other := oracleDemand(cfg, "c/repo", int64(10+tick), 23*time.Minute, "small")
		demands := []domain.Demand{small, other}
		if reservation != nil {
			demands = append(demands, head)
		}
		findings = append(findings, check(&world{}, admitting(oracleObservation(tick, demands, live, domain.Resources{CPU: 4, MemoryMB: 16_384, Slots: 2}, reservation), other))...)
	}
	if len(findings) != 1 || findings[0].Tick != 2 {
		t.Fatalf("%+v, want one finding, for the second pass-over", findings)
	}
}

// The macOS remainder pass keeps the slot from an older macOS job as well. That is issue
// #627, and until it is fixed this check must not report it as an inverted tier.
func TestIssue625AKeptSlotIsNoTierInversion(t *testing.T) {
	t.Parallel()
	for limit, want := range map[int]int{2: 0, 3: 1} {
		cfg := tieredWorld()
		cfg.Scheduler.RepoCaps["c/repo"] = limit
		live := []domain.Instance{oracleInstance(cfg, "trf-small-1", "c/repo", "small")}
		head := oracleDemand(cfg, "c/repo", 3, 13*time.Minute, "xl")
		older, younger := oracleDemand(cfg, "c/repo", 6, 19*time.Minute, "maestro"), oracleDemand(cfg, "a/repo", 2, 7*time.Minute, "maestro")
		observation := oracleObservation(0, []domain.Demand{head, older, younger}, live, domain.Resources{CPU: 5, MemoryMB: 14_336, Slots: 3}, reservationOf(cfg, head))
		if findings := tierInversionChecker(cfg)(&world{}, admitting(observation, younger)); len(findings) != want {
			t.Errorf("cap %d: %d findings, want %d", limit, len(findings), want)
		}
	}
}
