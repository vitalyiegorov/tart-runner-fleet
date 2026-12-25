package simulation_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

const (
	simOperationLease = time.Minute
	simBusyTimeout    = 5 * time.Second
	// simRenewalMargin is the lease that may be left when a worker gives up: too
	// little for one more attempt.
	simRenewalMargin = 2 * time.Second
)

type diskStall struct{ from, until time.Time }

// leaseWorld runs the real worker on the real store through seeded disk stalls.
// The fleet world steps operations itself and claims them for an hour, so it
// never renews one: a world-model blind spot that hid issue #577. Time moves only
// in the worker's waits and in stalled renewals.
type leaseWorld struct {
	*sqlite.Store
	now, lease, finishAt time.Time
	stalls               []diskStall
	finished             chan struct{}
	runs, failed         int
	violation            string
}

func (w *leaseWorld) after(delay time.Duration) <-chan time.Time {
	if next := w.now.Add(delay); next.Before(w.finishAt) {
		w.now = next
		fired := make(chan time.Time, 1)
		fired <- next
		return fired
	}
	if w.now.Before(w.finishAt) {
		w.now = w.finishAt
	}
	if !w.now.Before(w.lease) {
		w.violation = "the operation ran past its lease"
	}
	close(w.finished)
	return nil
}

func (w *leaseWorld) Claim(ctx context.Context, owner string, limit int, now time.Time, leaseFor time.Duration) ([]operations.Operation, error) {
	claimed, err := w.Store.Claim(ctx, owner, limit, now, leaseFor)
	if len(claimed) == 1 {
		w.lease = claimed[0].LeaseUntil
	}
	return claimed, err
}

// RenewOperation waits out a stall for at most SQLite's busy timeout, and never
// past the lease, where the worker's own deadline ends the attempt.
func (w *leaseWorld) RenewOperation(ctx context.Context, id, owner string, now time.Time, leaseFor time.Duration) error {
	if !now.Before(w.lease) {
		w.violation = "a renewal began after the lease had expired"
	}
	for _, stall := range w.stalls {
		if now.Before(stall.from) || !now.Before(stall.until) {
			continue
		}
		gaveUp := now.Add(simBusyTimeout)
		if w.lease.Before(gaveUp) {
			gaveUp = w.lease
		}
		if !stall.until.Before(gaveUp) {
			w.now = gaveUp
			w.failed++
			return errors.New("injected: database is locked")
		}
		w.now = stall.until
	}
	err := w.Store.RenewOperation(ctx, id, owner, now, leaseFor)
	if err == nil {
		w.lease = now.Add(leaseFor)
	}
	return err
}

func newLeaseWorld(t *testing.T, seed int64) *leaseWorld {
	t.Helper()
	random := rand.New(rand.NewSource(seed))
	start := time.Date(2026, 12, 25, 8, 14, 0, 0, time.UTC)
	w := &leaseWorld{now: start, finished: make(chan struct{})}
	w.finishAt = start.Add(time.Duration(1+random.Intn(405)) * time.Second)
	for at := start; at.Before(w.finishAt); {
		from := at.Add(time.Duration(random.Intn(120)) * time.Second)
		at = from.Add(time.Duration(1+random.Intn(70)) * time.Second)
		w.stalls = append(w.stalls, diskStall{from: from, until: at})
	}
	store, err := sqlite.Open(context.Background(), ":memory:", sqlite.WithClock(func() time.Time { return w.now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w.Store = store
	if _, err := store.ApplyPlan(context.Background(), operations.Plan{ID: "plan", CreatedAt: start, Scheduler: operations.SchedulerState{Version: 1},
		Operations: []operations.Operation{{ID: "removal", IdempotencyKey: "removal", EffectKey: "removal", Kind: "remove",
			ResourceID: "guest", Payload: []byte(`{}`), AvailableAt: start}}}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *leaseWorld) worker() operations.Worker {
	return operations.Worker{Store: w, Owner: simOwner, LeaseFor: simOperationLease, OperationDeadline: -1,
		Now: func() time.Time { return w.now }, After: w.after,
		Executors: map[string]operations.Executor{"remove": operations.ExecutorFunc(func(ctx context.Context, _ operations.Operation) error {
			w.runs++
			select {
			case <-w.finished:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})}}
}

// A running operation survives every stall its lease can absorb, never runs
// without a lease, and is run again once a stall did cost it the lease.
func TestSimOperationOutlivesDiskStallsItsLeaseCanAbsorb(t *testing.T) {
	t.Parallel()
	survived, ended := 0, 0
	for seed := int64(1); seed <= 60; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			ctx := context.Background()
			w := newLeaseWorld(t, seed)
			completed, err := w.worker().RunOnce(ctx)
			if w.violation != "" {
				t.Fatal(w.violation)
			}
			if err == nil && completed == 1 {
				if w.failed > 0 {
					survived++
				}
				return
			}
			ended++
			if left := w.lease.Sub(w.now); left < 0 || left > simRenewalMargin {
				t.Fatalf("operation ended with %v of its lease left: %v", left, err)
			}
			w.stalls = nil
			if w.now.Before(w.lease) {
				if _, err := w.worker().RunOnce(ctx); err != nil || w.runs != 1 {
					t.Fatalf("operation ran again inside its old lease: runs=%d err=%v", w.runs, err)
				}
			}
			w.now, w.finishAt, w.finished = w.lease, w.lease.Add(3*time.Minute), make(chan struct{})
			if completed, err := w.worker().RunOnce(ctx); err != nil || completed != 1 || w.runs != 2 {
				t.Fatalf("operation did not recover: completed=%d runs=%d err=%v", completed, w.runs, err)
			}
		})
	}
	if survived == 0 || ended == 0 {
		t.Fatalf("the seeds reached no contrast: survived=%d ended=%d", survived, ended)
	}
	t.Logf("operations that survived a failed renewal: %d, ended by a stall: %d", survived, ended)
}
