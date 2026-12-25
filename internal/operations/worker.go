package operations

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

func errorsJoin(executionErr, storeErr error) error {
	return errors.Join(fmt.Errorf("execution failed: %w", executionErr), fmt.Errorf("persist retry: %w", storeErr))
}

// renewRetry paces another attempt after a renewal that did not complete.
const renewRetry = 2 * time.Second

// renewalFailure is why an operation was ended without its own error. It gives
// that end a reason: without one it reached the log unattributed (issue #577).
type renewalFailure struct{ error }

func (e renewalFailure) Unwrap() error { return e.error }

func (renewalFailure) FailureReason() string { return "operation_lease_renewal_failed" }

// TransientRenewFailure separates "the renewal did not complete" from "the lease
// is no longer ours". Only the latter is durable evidence that it was lost; the
// former is an I/O outcome that the lease's remaining validity exists to absorb.
func TransientRenewFailure(err error) bool {
	return !errors.Is(err, ErrLeaseLost) && !errors.Is(err, ErrInvalid)
}

type Executor interface {
	Execute(context.Context, Operation) error
}

type ExecutorFunc func(context.Context, Operation) error

func (f ExecutorFunc) Execute(ctx context.Context, operation Operation) error {
	return f(ctx, operation)
}

// Worker claims a bounded batch and waits for every claimed operation to reach
// a durable terminal or retry state before returning.
type Worker struct {
	Store             Store
	Executors         map[string]Executor
	Owner             string
	MaxConcurrent     int
	LeaseFor          time.Duration
	RenewEvery        time.Duration
	OperationDeadline time.Duration
	Retry             RetryPolicy
	RetryByKind       map[string]RetryPolicy
	Now               func() time.Time
	After             func(time.Duration) <-chan time.Time
}

func (w Worker) RunOnce(ctx context.Context) (int, error) {
	if w.Store == nil || w.Owner == "" {
		return 0, ErrInvalid
	}
	claimed, err := w.Store.Claim(ctx, w.Owner, w.concurrency(), w.now(), w.leaseFor())
	if err != nil {
		return 0, err
	}
	var wg sync.WaitGroup
	var mutex sync.Mutex
	completed := 0
	var firstErr error
	for _, operation := range claimed {
		operation := operation
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, err := w.runOperation(ctx, operation)
			mutex.Lock()
			defer mutex.Unlock()
			if done {
				completed++
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}()
	}
	wg.Wait()
	return completed, firstErr
}

func (w Worker) runOperation(parent context.Context, operation Operation) (bool, error) {
	executor, ok := w.Executors[operation.Kind]
	if !ok {
		err := w.Store.Retry(context.WithoutCancel(parent), operation.ID, w.Owner, "unknown operation kind", w.now(), true)
		return false, err
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline := w.operationDeadline(); deadline > 0 {
		ctx, cancel = context.WithTimeout(parent, deadline)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	defer cancel()

	stopRenewal := make(chan struct{})
	renewalDone := make(chan error, 1)
	go w.renewLease(ctx, cancel, operation, stopRenewal, renewalDone)
	executionErr := executeSafely(ctx, executor, operation)
	close(stopRenewal)
	renewalErr := <-renewalDone
	if renewalErr != nil {
		return false, renewalErr
	}
	now := w.now()
	if executionErr != nil {
		next, retry := w.retryPolicy(operation.Kind).Next(operation.Attempts+1, now, operation.CreatedAt)
		if errors.Is(executionErr, ErrExhausted) {
			// The executor has proved this failure is permanent, which no ceiling
			// sized for a fault that might still resolve itself can discover in time.
			// Park it now so an operator can discharge it.
			next, retry = time.Time{}, false
		}
		if err := w.Store.Retry(context.WithoutCancel(parent), operation.ID, w.Owner, executionErr.Error(), next, !retry); err != nil {
			return false, errorsJoin(executionErr, err)
		}
		return false, nil
	}
	_, err := w.Store.Complete(context.WithoutCancel(parent), operation.ID, w.Owner, operation.EffectKey, now)
	return err == nil, err
}

func (w Worker) retryPolicy(kind string) RetryPolicy {
	if policy, ok := w.RetryByKind[kind]; ok {
		return policy
	}
	return w.Retry
}

func executeSafely(ctx context.Context, executor Executor, operation Operation) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("executor panic: %v", recovered)
		}
	}()
	return executor.Execute(ctx, operation)
}

// renewLease keeps the operation's lease until stop. A renewal that did not
// complete is tried again while the lease is valid, because cancelling kills the
// operation's running command; a lost lease, or one that no further attempt
// could still renew, ends the operation (ADR 0108).
func (w Worker) renewLease(ctx context.Context, cancel context.CancelFunc, operation Operation, stop <-chan struct{}, done chan<- error) {
	expires := operation.LeaseUntil
	delay := w.untilRenewal(expires)
	for {
		select {
		case <-stop:
			done <- nil
			return
		case <-ctx.Done():
			done <- nil
			return
		case <-w.after(delay):
		}
		began := w.now()
		attempt, stopAttempt := context.WithTimeout(context.WithoutCancel(ctx), expires.Sub(began))
		// The store cannot return from a lock wait or a stalled fsync, so the
		// deadline itself ends the operation.
		stopExpiry := context.AfterFunc(attempt, cancel)
		err := w.Store.RenewOperation(attempt, operation.ID, w.Owner, began, w.leaseFor())
		expired := !stopExpiry()
		if expired {
			err = errors.Join(err, attempt.Err())
		}
		stopAttempt()
		if err == nil {
			expires = began.Add(w.leaseFor())
			delay = w.untilRenewal(expires)
			continue
		}
		if expired || !TransientRenewFailure(err) || !w.now().Add(renewRetry).Before(expires) {
			cancel()
			done <- renewalFailure{err}
			return
		}
		delay = renewRetry
	}
}

// untilRenewal counts back from the expiry, so a slow commit brings the next
// renewal closer instead of eating its margin. The pause that remains lets an
// operation that finished meanwhile stop the renewals first.
func (w Worker) untilRenewal(expires time.Time) time.Duration {
	return max(renewRetry, expires.Add(w.renewEvery()-w.leaseFor()).Sub(w.now()))
}

func (w Worker) concurrency() int {
	if w.MaxConcurrent <= 0 {
		return 1
	}
	return w.MaxConcurrent
}

func (w Worker) leaseFor() time.Duration {
	if w.LeaseFor <= 0 {
		return time.Minute
	}
	return w.LeaseFor
}

func (w Worker) renewEvery() time.Duration {
	if w.RenewEvery <= 0 || w.RenewEvery >= w.leaseFor() {
		return w.leaseFor() / 3
	}
	return w.RenewEvery
}

func (w Worker) operationDeadline() time.Duration {
	if w.OperationDeadline < 0 {
		return 0
	}
	if w.OperationDeadline == 0 {
		return 30 * time.Second
	}
	return w.OperationDeadline
}

func (w Worker) now() time.Time {
	if w.Now == nil {
		return time.Now().UTC()
	}
	return w.Now().UTC()
}

func (w Worker) after(duration time.Duration) <-chan time.Time {
	if w.After == nil {
		return time.After(duration)
	}
	return w.After(duration)
}
