package operations

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type workerStore struct {
	Store
	mutex          sync.Mutex
	claimed        []Operation
	claimErr       error
	completeErr    error
	retryErr       error
	renewErr       error
	renew          func(ctx context.Context, attempt int) error
	claimLimit     int
	completed      int
	retried        int
	dead           int
	renewed        int
	renewedSignal  chan struct{}
	retryAvailable time.Time
	retryError     string
}

func (s *workerStore) Claim(_ context.Context, _ string, limit int, now time.Time, leaseFor time.Duration) ([]Operation, error) {
	s.claimLimit = limit
	for index := range s.claimed {
		s.claimed[index].LeaseUntil = now.Add(leaseFor)
	}
	return s.claimed, s.claimErr
}

func (s *workerStore) Complete(context.Context, string, string, string, time.Time) (bool, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.completed++
	return true, s.completeErr
}

func (s *workerStore) Retry(_ context.Context, _, _, message string, available time.Time, dead bool) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.retried++
	s.retryAvailable = available
	s.retryError = message
	if dead {
		s.dead++
	}
	return s.retryErr
}

func (s *workerStore) RenewOperation(ctx context.Context, _, _ string, _ time.Time, _ time.Duration) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.renewed++
	if s.renewed == 1 && s.renewedSignal != nil {
		close(s.renewedSignal)
	}
	if s.renew != nil {
		return s.renew(ctx, s.renewed)
	}
	return s.renewErr
}

func workerOperation(id, kind string) Operation {
	return Operation{ID: id, Kind: kind, EffectKey: id, Status: OperationClaimed}
}

func TestWorkerBoundedConcurrentExecutionAndCompletion(t *testing.T) {
	store := &workerStore{claimed: []Operation{workerOperation("one", "run"), workerOperation("two", "run")}}
	barrier := make(chan struct{})
	started := make(chan struct{}, 2)
	worker := Worker{Store: store, Owner: "worker", MaxConcurrent: 2, OperationDeadline: time.Second, Executors: map[string]Executor{
		"run": ExecutorFunc(func(context.Context, Operation) error { started <- struct{}{}; <-barrier; return nil }),
	}}
	done := make(chan struct{})
	var completed int
	var err error
	go func() { completed, err = worker.RunOnce(context.Background()); close(done) }()
	<-started
	<-started
	close(barrier)
	<-done
	if err != nil || completed != 2 || store.completed != 2 || store.claimLimit != 2 {
		t.Fatalf("bounded worker: completed=%d store=%d limit=%d err=%v", completed, store.completed, store.claimLimit, err)
	}
}

func TestWorkerRetriesTimeoutPanicUnknownAndPersistenceFailure(t *testing.T) {
	now := time.Unix(700, 0).UTC()
	tests := []struct {
		name     string
		op       Operation
		executor Executor
		dead     int
	}{
		{"timeout", workerOperation("timeout", "run"), ExecutorFunc(func(ctx context.Context, _ Operation) error { <-ctx.Done(); return ctx.Err() }), 0},
		{"panic", workerOperation("panic", "run"), ExecutorFunc(func(context.Context, Operation) error { panic("boom") }), 0},
		{"unknown", workerOperation("unknown", "missing"), nil, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &workerStore{claimed: []Operation{test.op}}
			executors := map[string]Executor{}
			if test.executor != nil {
				executors["run"] = test.executor
			}
			worker := Worker{Store: store, Owner: "worker", OperationDeadline: time.Millisecond, Executors: executors, Now: func() time.Time { return now }, Retry: RetryPolicy{MaxAttempts: 2}}
			if completed, err := worker.RunOnce(context.Background()); err != nil || completed != 0 || store.retried != 1 || store.dead != test.dead {
				t.Fatalf("result completed=%d retry=%d dead=%d err=%v", completed, store.retried, store.dead, err)
			}
		})
	}
	store := &workerStore{claimed: []Operation{workerOperation("failure", "run")}, retryErr: errors.New("disk full")}
	worker := Worker{Store: store, Owner: "worker", Executors: map[string]Executor{"run": ExecutorFunc(func(context.Context, Operation) error { return errors.New("effect") })}}
	if _, err := worker.RunOnce(context.Background()); err == nil {
		t.Fatal("retry persistence failure ignored")
	}
}

func TestWorkerUsesDurableCleanupAndBoundedProvisionRetryPolicies(t *testing.T) {
	now := time.Unix(705, 0).UTC()
	failing := ExecutorFunc(func(context.Context, Operation) error { return errors.New("transient external cleanup") })

	drain := workerOperation("drain", "deregister")
	drain.Attempts = 100
	store := &workerStore{claimed: []Operation{drain}}
	worker := Worker{
		Store: store, Owner: "worker", Now: func() time.Time { return now },
		Executors: map[string]Executor{"deregister": failing},
		Retry:     RetryPolicy{Initial: time.Second, Maximum: 8 * time.Second, MaxAttempts: 5},
		RetryByKind: map[string]RetryPolicy{
			"deregister": DurableCleanupRetryPolicy(30 * time.Second),
		},
	}
	if completed, err := worker.RunOnce(context.Background()); err != nil || completed != 0 || store.retried != 1 || store.dead != 0 {
		t.Fatalf("drain retry result completed=%d retried=%d dead=%d err=%v", completed, store.retried, store.dead, err)
	}
	if want := now.Add(30 * time.Second); !store.retryAvailable.Equal(want) {
		t.Fatalf("drain retry at %v, want %v", store.retryAvailable, want)
	}

	provision := workerOperation("provision", "clone")
	provision.Attempts = 4
	store = &workerStore{claimed: []Operation{provision}}
	worker.Store = store
	worker.Executors = map[string]Executor{"clone": failing}
	if completed, err := worker.RunOnce(context.Background()); err != nil || completed != 0 || store.retried != 1 || store.dead != 1 {
		t.Fatalf("default retry result completed=%d retried=%d dead=%d err=%v", completed, store.retried, store.dead, err)
	}
}

func TestWorkerRenewsLeaseAndFencesLostLease(t *testing.T) {
	renewed := make(chan struct{})
	store := &workerStore{claimed: []Operation{workerOperation("renew", "run")}, renewedSignal: renewed}
	tick := func(time.Duration) <-chan time.Time {
		channel := make(chan time.Time, 1)
		channel <- time.Now()
		return channel
	}
	worker := Worker{Store: store, Owner: "worker", LeaseFor: time.Minute, RenewEvery: time.Second, After: tick, Executors: map[string]Executor{
		"run": ExecutorFunc(func(context.Context, Operation) error { <-renewed; return nil }),
	}}
	if completed, err := worker.RunOnce(context.Background()); err != nil || completed != 1 || store.renewed == 0 {
		t.Fatalf("lease not renewed: %d %d %v", completed, store.renewed, err)
	}
	store = &workerStore{claimed: []Operation{workerOperation("lost", "run")}, renewErr: ErrLeaseLost, renewedSignal: make(chan struct{})}
	worker.Store = store
	worker.Executors["run"] = ExecutorFunc(func(context.Context, Operation) error { <-store.renewedSignal; return nil })
	if completed, err := worker.RunOnce(context.Background()); completed != 0 || !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("lost lease not fenced: %d %v", completed, err)
	}
}

// renewalClock is the worker's time: every wait elapses at once and moves it.
type renewalClock struct {
	mutex sync.Mutex
	at    time.Time
	waits []time.Duration
}

func (c *renewalClock) now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.at
}

func (c *renewalClock) advance(elapsed time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.at = c.at.Add(elapsed)
}

func (c *renewalClock) after(delay time.Duration) <-chan time.Time {
	c.advance(delay)
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.waits = append(c.waits, delay)
	fired := make(chan time.Time, 1)
	fired <- c.at
	return fired
}

// runUntil executes one operation that ends when finish closes, or fails with
// its context, as a podman command does.
func runUntil(store *workerStore, clock *renewalClock, finish <-chan struct{}) (int, error) {
	store.claimed = []Operation{workerOperation("removal", "run")}
	worker := Worker{Store: store, Owner: "worker", OperationDeadline: -1, Now: clock.now, After: clock.after,
		Executors: map[string]Executor{"run": ExecutorFunc(func(ctx context.Context, _ Operation) error {
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})}}
	return worker.RunOnce(context.Background())
}

// Replays Omarchy, 2026-12-25 (issue #577): a container removal was killed long
// before its deadline because one lease renewal failed on a stalled disk.
func TestAFailedRenewalDoesNotEndAnOperationWhoseLeaseIsStillValid(t *testing.T) {
	renewed := make(chan struct{})
	store := &workerStore{}
	store.renew = func(_ context.Context, attempt int) error {
		if attempt < 3 {
			return errors.New("database is locked")
		}
		if attempt == 3 {
			close(renewed)
		}
		return nil
	}
	if completed, err := runUntil(store, &renewalClock{at: time.Unix(1000, 0)}, renewed); err != nil || completed != 1 {
		t.Fatalf("operation ended by a renewal that could be retried: completed=%d err=%v", completed, err)
	}
}

func TestAnOperationEndsBeforeALeaseItCannotRenewExpires(t *testing.T) {
	busy := errors.New("database is locked")
	start := time.Unix(1000, 0)
	clock := &renewalClock{at: start}
	completed, err := runUntil(&workerStore{renewErr: busy}, clock, nil)
	if completed != 0 || !errors.Is(err, busy) {
		t.Fatalf("unrenewable lease not fenced: completed=%d err=%v", completed, err)
	}
	if held := clock.now().Sub(start); held <= 40*time.Second || held >= time.Minute {
		t.Fatalf("operation ended after %v, want late in its one-minute lease but inside it", held)
	}
	var reason interface{ FailureReason() string }
	if !errors.As(err, &reason) || reason.FailureReason() != "operation_lease_renewal_failed" {
		t.Fatalf("renewal failure is not attributable: %v", err)
	}
}

// The store cannot return from a lock wait or a stalled fsync, so the operation
// must end with its lease even though the renewal has not answered, and a
// renewal that then succeeds is too late. The wall clock stands still here: a
// step back must not hide why the operation ended.
func TestAnOperationEndsWithItsLeaseWhileARenewalIsStuck(t *testing.T) {
	ended := make(chan struct{})
	store := &workerStore{claimed: []Operation{workerOperation("stuck", "run")}}
	store.renew = func(context.Context, int) error {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("operation outlived its lease")
		}
		return nil
	}
	start := time.Now()
	worker := Worker{Store: store, Owner: "worker", LeaseFor: renewRetry + 100*time.Millisecond, RenewEvery: time.Millisecond, OperationDeadline: -1,
		Now: func() time.Time { return start }, After: func(time.Duration) <-chan time.Time { return time.After(0) },
		Executors: map[string]Executor{"run": ExecutorFunc(func(ctx context.Context, _ Operation) error {
			select {
			case <-ctx.Done():
				close(ended)
			case <-time.After(6 * time.Second):
			}
			return ctx.Err()
		})}}
	if completed, err := worker.RunOnce(context.Background()); completed != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("completed=%d err=%v", completed, err)
	}
}

func TestALostLeaseIsNotRetried(t *testing.T) {
	store := &workerStore{renewErr: ErrLeaseLost}
	if completed, err := runUntil(store, &renewalClock{at: time.Unix(1000, 0)}, nil); completed != 0 || !errors.Is(err, ErrLeaseLost) || store.renewed != 1 {
		t.Fatalf("lost lease: completed=%d attempts=%d err=%v", completed, store.renewed, err)
	}
}

// The lease runs from when a renewal began, so a slow one brings the next closer.
func TestASlowRenewalBringsTheNextOneCloser(t *testing.T) {
	clock := &renewalClock{at: time.Unix(1000, 0)}
	finish := make(chan struct{})
	store := &workerStore{}
	store.renew = func(_ context.Context, attempt int) error {
		switch attempt {
		case 1:
			clock.advance(15 * time.Second)
		case 2:
			clock.advance(25 * time.Second)
		case 3:
			close(finish)
		}
		return nil
	}
	if completed, err := runUntil(store, clock, finish); err != nil || completed != 1 {
		t.Fatalf("completed=%d err=%v", completed, err)
	}
	want := []time.Duration{20 * time.Second, 5 * time.Second, renewRetry}
	if len(clock.waits) < len(want) || !slices.Equal(clock.waits[:len(want)], want) {
		t.Fatalf("renewals waited %v, want %v first", clock.waits, want)
	}
}

func TestWorkerValidationDefaultsAndHelpers(t *testing.T) {
	if _, err := (Worker{}).RunOnce(context.Background()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid worker: %v", err)
	}
	store := &workerStore{claimErr: errors.New("database down")}
	worker := Worker{Store: store, Owner: "worker"}
	if _, err := worker.RunOnce(context.Background()); err == nil {
		t.Fatal("claim error ignored")
	}
	if worker.concurrency() != 1 || worker.leaseFor() != time.Minute || worker.renewEvery() != 20*time.Second || worker.operationDeadline() != 30*time.Second || worker.now().Location() != time.UTC {
		t.Fatal("worker defaults mismatch")
	}
	worker.OperationDeadline = -1
	worker.RenewEvery = 2 * time.Minute
	if worker.operationDeadline() != 0 || worker.renewEvery() != 20*time.Second {
		t.Fatal("worker override validation mismatch")
	}
	if err := executeSafely(context.Background(), nil, Operation{}); err == nil {
		t.Fatal("nil executor panic escaped")
	}
	store = &workerStore{claimed: []Operation{workerOperation("no-deadline", "run")}}
	worker = Worker{Store: store, Owner: "worker", OperationDeadline: -1, Executors: map[string]Executor{"run": ExecutorFunc(func(context.Context, Operation) error { return nil })}}
	if completed, err := worker.RunOnce(context.Background()); err != nil || completed != 1 {
		t.Fatalf("deadline disabled: %d %v", completed, err)
	}
}
