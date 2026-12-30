package simulation_test

import (
	"testing"
	"time"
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
