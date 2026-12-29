package simulation_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// takeBackTicks is GitHub's five minutes with a runner that died (ADR 0115).
const takeBackTicks = 10

// helpUntil is the last tick with help. This node must finish the rest itself.
const helpUntil = 85

// helpedNode is one node whose waiting jobs other nodes run, as measured on
// GitHub: their runner takes a job that waits in this node's set, and a runner
// that dies with a job loses it after five minutes. Some of the dead runners are
// this node's own.
type helpedNode struct {
	world                             *world
	random                            *rand.Rand
	helped, takenHere, takenElsewhere int
	dead                              map[*simJob]int
}

func (h *helpedNode) step() {
	w := h.world
	for job, died := range h.dead {
		if w.tick-died < takeBackTicks {
			continue
		}
		delete(h.dead, job)
		job.handedToDead = false
		if job.status != jobAcquired {
			continue // its guest was already gone, and with it the job's assignment
		}
		job.takenFrom, job.runner, job.status = job.runner, "", jobQueued
		job.announced = map[operations.DemandEventKind]bool{}
		if strings.HasPrefix(job.takenFrom, "trf-elsewhere-") {
			h.takenElsewhere++
		} else {
			h.takenHere++
		}
	}
	for _, job := range w.jobs {
		switch {
		case job.status == jobQueued && w.tick <= helpUntil && h.random.IntN(8) == 0:
			h.helped++
			job.runner = fmt.Sprintf("trf-elsewhere-%d", h.helped)
			job.status, job.startedAt, job.remaining = jobRunning, w.now, simJobTicks
			if h.random.IntN(4) == 0 {
				job.status, job.handedToDead = jobAcquired, true
				w.stalledRunner[job.runner] = true
				h.dead[job] = w.tick
			}
		case job.status == jobAcquired && h.random.IntN(16) == 0:
			if !job.handedToDead {
				job.handedToDead = true
				w.stalledRunner[job.runner] = true
				h.dead[job] = w.tick
			}
		}
	}
	if w.tick <= 80 && h.random.IntN(3) == 0 {
		repo := w.cfg.Repos[h.random.IntN(len(w.cfg.Repos))]
		w.arrive(repo, w.cfg.Profiles[h.random.IntN(len(w.cfg.Profiles))], "push")
	}
}

// Whatever other nodes do with the jobs that wait here, this node keeps every
// property it has, loses no session over it, ends with every job done and holds
// no guest.
func TestOtherNodesMayRunTheJobsThatWaitHere(t *testing.T) {
	t.Parallel()
	const parts, seeds = 8, 3
	for part := range uint64(parts) {
		t.Run(fmt.Sprint(part), func(t *testing.T) {
			t.Parallel()
			helped, takenHere, takenElsewhere := 0, 0, 0
			for seed := part * seeds; seed < (part+1)*seeds; seed++ {
				cfg := containerNodeWorld()
				w := newWorld(t, cfg, simTrace{Seed: int64(seed), Ticks: 180, Config: cfg.Name})
				node := &helpedNode{world: w, random: rand.New(rand.NewPCG(seed, 535)), dead: map[*simJob]int{}}
				w.elsewhere = node.step
				findings := w.run()
				live, err := w.store.LiveInstances(w.ctx)
				if len(findings) > 0 || w.refusedBatches > 0 || err != nil || len(live) > 0 {
					t.Fatalf("seed %d: findings %v, %d messages refused, guests left %v, %v", seed, findings, w.refusedBatches, live, err)
				}
				for _, job := range w.jobs {
					if job.status != jobDone {
						t.Fatalf("seed %d: job %d ended %v on %q", seed, job.requestID, job.status, job.runner)
					}
				}
				spare := map[string]time.Time{}
				for _, observation := range w.observations {
					for _, guest := range observation.Instances {
						if _, seen := spare[guest.ID]; !seen && guest.JobElsewhere {
							spare[guest.ID] = observation.Now
						}
						if guest.JobElsewhere && observation.Now.Sub(spare[guest.ID]) > 2*time.Minute {
							t.Fatalf("seed %d: spare guest %s still waits at %s", seed, guest.ID, observation.Now)
						}
					}
				}
				helped, takenHere, takenElsewhere = helped+node.helped, takenHere+node.takenHere, takenElsewhere+node.takenElsewhere
				w.close()
			}
			if helped < seeds || takenHere == 0 || takenElsewhere == 0 {
				t.Fatalf("too little happened: %d jobs helped, %d taken back here and %d elsewhere", helped, takenHere, takenElsewhere)
			}
		})
	}
}
