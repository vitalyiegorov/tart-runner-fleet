package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
)

// On 2026-10-13 the MacBook's controller exited sixteen times in a row because
// one of its bindings timed out opening a broker session while the home uplink
// was saturated, and launchd restarted it into the same timeout. These tests pin
// the distinction the fix rests on: the network's state defers one binding, and
// everything else still stops the node.

// brokerTimeout is the shape the official client returned that day: its own
// wrapping, around a *url.Error, around the HTTP client's deadline.
func brokerTimeout() error {
	return fmt.Errorf("create official message session: failed to send request: %w",
		&url.Error{Op: "Post", URL: "https://broker.actions.githubusercontent.com/sessions", Err: context.DeadlineExceeded})
}

// dialTimeout is a net.Error timeout that is not context.DeadlineExceeded, the
// shape a TCP dial that never completes returns.
type dialTimeout struct{}

func (dialTimeout) Error() string   { return "i/o timeout" }
func (dialTimeout) Timeout() bool   { return true }
func (dialTimeout) Temporary() bool { return true }

func TestTransientStartupFailureSeparatesTheNetworkFromTheNode(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "broker timeout", err: brokerTimeout(), want: true},
		{name: "dial timeout", err: fmt.Errorf("wrapped: %w", &url.Error{Op: "Post", URL: "https://api.github.com", Err: dialTimeout{}}), want: true},
		{name: "deadline", err: fmt.Errorf("wrapped: %w", context.DeadlineExceeded), want: true},
		{name: "dns", err: fmt.Errorf("wrapped: %w", &net.DNSError{Err: "no such host", Name: "api.github.com"}), want: true},
		{name: "refused", err: fmt.Errorf("wrapped: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), want: true},
		{name: "rejected key", err: errors.New("create official GitHub App client: invalid private key")},
		{name: "deleted scale set", err: errors.New(`request POST .../runnerscalesets/15/sessions failed(status="404 Not Found")`)},
		{name: "invalid", err: operations.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := transientStartupFailure(test.err); got != test.want {
				t.Fatalf("transientStartupFailure(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}

func TestAPendingBindingOpensItsSessionOnALaterPoll(t *testing.T) {
	var opens atomic.Int32
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) {
			if opens.Add(1) == 1 {
				return nil, brokerTimeout()
			}
			return &successfulSessionSource{}, nil
		}, limiter: make(chan struct{}, 1)})
	if err != nil {
		t.Fatal(err)
	}
	commit := func(context.Context, githubscaleset.Demand) error { return nil }
	if _, err := source.Registered(context.Background(), "trf-x"); !errors.Is(err, githubscaleset.ErrRunnerAdminUnavailable) {
		t.Fatalf("a binding with no session has no client to administer runners with, got %v", err)
	}
	err = source.Handle(context.Background(), commit)
	var failure *githubscaleset.SessionFailure
	if !errors.As(err, &failure) || failure.Reason != githubscaleset.ReasonSessionCreateFailed {
		t.Fatalf("first poll = %v, want a session_create_failed ingest failure", err)
	}
	if err := source.Handle(context.Background(), commit); err != nil {
		t.Fatalf("second poll = %v, want the session opened and polled", err)
	}
	if err := source.Handle(context.Background(), commit); err != nil || opens.Load() != 2 {
		t.Fatalf("a healthy session must not be reopened; err=%v opens=%d", err, opens.Load())
	}
}

// Offer proof belongs to the current session and is established only once that
// session starts polling (issue #520).
func TestLastPollCapacityRequiresTheCurrentLiveSession(t *testing.T) {
	var opens atomic.Int32
	failOpen := true
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) {
			opens.Add(1)
			if failOpen {
				return nil, brokerTimeout()
			}
			return &successfulSessionSource{}, nil
		}, limiter: make(chan struct{}, 1)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	commit := func(context.Context, githubscaleset.Demand) error { return nil }
	if capacity := source.LastPollCapacity(); capacity != 0 {
		t.Fatalf("pending binding reports capacity %d", capacity)
	}
	if err := source.Handle(ctx, commit); err == nil || source.LastPollCapacity() != 0 {
		t.Fatalf("a failed pending open holds no session: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	failOpen = false
	if err := source.Handle(ctx, commit); err != nil || source.LastPollCapacity() != 1 {
		t.Fatalf("an opened and polled session reports its capacity: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	failed := source.source
	failOpen = true
	if err := source.replace(ctx, failed, true); !errors.Is(err, errScaleSetOpen) || source.LastPollCapacity() != 0 {
		t.Fatalf("a released session loses its offer proof: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	failOpen = false
	if err := source.replace(ctx, failed, true); err != nil || source.LastPollCapacity() != 0 {
		t.Fatalf("a replacement session must first poll: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	if err := source.Handle(ctx, commit); err != nil || source.LastPollCapacity() != 1 {
		t.Fatalf("replacement session poll: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	if err := source.Suspend(ctx); err != nil || source.LastPollCapacity() != 0 {
		t.Fatalf("a suspended binding cannot offer: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	if err := source.Resume(ctx); err != nil || source.LastPollCapacity() != 0 {
		t.Fatalf("a resumed session must first poll: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	if err := source.Handle(ctx, commit); err != nil || source.LastPollCapacity() != 1 {
		t.Fatalf("resumed session poll: err=%v capacity=%d", err, source.LastPollCapacity())
	}
	if err := source.Close(ctx); err != nil || source.LastPollCapacity() != 0 {
		t.Fatalf("a closed binding cannot offer: err=%v capacity=%d", err, source.LastPollCapacity())
	}
}

// A binding deferred on a timeout can later reach GitHub and be refused. That
// refusal is permanent, so the binding stops opening sessions and every later
// poll reports the same failure instead of asking the broker again each tick.
func TestAPendingBindingStopsRetryingAPermanentRefusal(t *testing.T) {
	var opens atomic.Int32
	refused := errors.New(`request POST .../runnerscalesets/15/sessions failed(status="404 Not Found")`)
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) {
			if opens.Add(1) == 1 {
				return nil, brokerTimeout()
			}
			if opens.Load() == 2 {
				return nil, refused
			}
			return &successfulSessionSource{}, nil
		}, limiter: make(chan struct{}, 1)})
	if err != nil {
		t.Fatal(err)
	}
	commit := func(context.Context, githubscaleset.Demand) error { return nil }
	for poll := 1; poll <= 4; poll++ {
		err := source.Handle(context.Background(), commit)
		var failure *githubscaleset.SessionFailure
		if !errors.As(err, &failure) || failure.Reason != githubscaleset.ReasonSessionCreateFailed {
			t.Fatalf("poll %d = %v, want a session_create_failed ingest failure", poll, err)
		}
		if poll > 1 && !errors.Is(err, refused) {
			t.Fatalf("poll %d = %v, want the permanent refusal", poll, err)
		}
	}
	if opens.Load() != 2 {
		t.Fatalf("opens = %d, want no attempt after the permanent refusal", opens.Load())
	}
	// Yielding and resuming the binding is an explicit retry, and a successful
	// resume clears the refusal.
	if err := source.Suspend(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := source.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := source.Handle(context.Background(), commit); err != nil {
		t.Fatalf("poll after resume = %v", err)
	}
}

func TestAPendingBindingCanBeSuspendedAndClosedWithoutASession(t *testing.T) {
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) { return &successfulSessionSource{}, nil }, limiter: make(chan struct{}, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Suspend(context.Background()); err != nil || !source.Suspended() {
		t.Fatalf("suspend = %v suspended=%v", err, source.Suspended())
	}
	if source.pendingOpen() {
		t.Fatal("a suspended binding must not open a session behind the yield controller's back")
	}
	if err := source.Close(context.Background()); err != nil {
		t.Fatalf("close = %v", err)
	}
	if err := source.openPending(context.Background()); err != nil {
		t.Fatalf("open after close = %v", err)
	}
}

func TestAPendingBindingRequiresExactlyOneStartingShape(t *testing.T) {
	open := func(context.Context) (scaleSetSource, error) { return &successfulSessionSource{}, nil }
	limiter := make(chan struct{}, 1)
	if _, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{open: open, limiter: limiter}); !errors.Is(err, operations.ErrInvalid) {
		t.Fatalf("no session and not pending = %v", err)
	}
	if _, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{source: &successfulSessionSource{}, pending: true, open: open, limiter: limiter}); !errors.Is(err, operations.ErrInvalid) {
		t.Fatalf("a session and pending = %v", err)
	}
}

func TestAPendingOpenStopsWhenItsContextDoes(t *testing.T) {
	limiter := make(chan struct{}, 1)
	limiter <- struct{}{}
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) { return &successfulSessionSource{}, nil }, limiter: limiter})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := source.Handle(ctx, func(context.Context, githubscaleset.Demand) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("handle with a cancelled context = %v", err)
	}
}

// The node-level behaviour: a transient failure on one binding no longer ends
// the run, and a non-transient one still does (TestRunCleansPartialScaleSets...).
func TestRunDefersABindingTheNetworkCouldNotReach(t *testing.T) {
	d := testDependencies(t)
	ready := make(chan struct{})
	var readyOnce sync.Once
	d.inventory = func(_ runtimeStore, _ config.Config, _ app.RecoveryObserver, _ *updateDrainController, _ *domain.StallHold) app.Inventory {
		return notifyingInventory{ready: ready, once: &readyOnce}
	}
	var calls atomic.Int32
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		if calls.Add(1) == 2 {
			return nil, brokerTimeout()
		}
		return &fakeSource{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: filepath.Join(t.TempDir(), "fleet.db"), HealthAddress: "127.0.0.1:0"}, d)
	}()
	select {
	case <-ready:
		cancel()
		<-done
	case err := <-done:
		t.Fatalf("a transient session failure ended the run: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not start")
	}
	if calls.Load() < 2 {
		t.Fatalf("expected the failing binding to have been attempted; calls=%d", calls.Load())
	}
}

// heldSession is the shape the official client returns when GitHub refuses a
// session create because another session holds the set (sessionheld_test.go in
// the adapter pins it against the real client).
func heldSession() error {
	return fmt.Errorf("create official message session: %w", errors.New(
		`failed to create message session: failed to do the session request: request POST `+
			`https://broker.example/tenant/_apis/runtime/runnerscalesets/19/sessions?api-version=6.0-preview `+
			`failed(status="409 Conflict"): unexpected status code 409 Conflict`))
}

// ADR 0063 (d): a session another holder still has is a reason to wait, not to
// stop. The holder is this node's own previous process whose session has not
// expired yet, or a sibling that adopted the set while this node was away.
func TestAPendingBindingKeepsRetryingASessionHeldElsewhere(t *testing.T) {
	var opens atomic.Int32
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true,
		open: func(context.Context) (scaleSetSource, error) {
			if opens.Add(1) <= 2 {
				return nil, heldSession()
			}
			return &successfulSessionSource{}, nil
		}, limiter: make(chan struct{}, 1)})
	if err != nil {
		t.Fatal(err)
	}
	commit := func(context.Context, githubscaleset.Demand) error { return nil }
	for poll := 1; poll <= 2; poll++ {
		err := source.Handle(context.Background(), commit)
		var failure *githubscaleset.SessionFailure
		if !errors.As(err, &failure) || failure.Reason != githubscaleset.ReasonSessionHeld {
			t.Fatalf("poll %d = %v, want a session_held ingest failure", poll, err)
		}
	}
	if err := source.Handle(context.Background(), commit); err != nil || opens.Load() != 3 {
		t.Fatalf("a held session must be retried until it is released; err=%v opens=%d", err, opens.Load())
	}
}

func TestRunDefersABindingWhoseSessionIsHeld(t *testing.T) {
	d := testDependencies(t)
	ready := make(chan struct{})
	var readyOnce sync.Once
	d.inventory = func(_ runtimeStore, _ config.Config, _ app.RecoveryObserver, _ *updateDrainController, _ *domain.StallHold) app.Inventory {
		return notifyingInventory{ready: ready, once: &readyOnce}
	}
	var calls atomic.Int32
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		if calls.Add(1) == 1 {
			return nil, heldSession()
		}
		return &fakeSource{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: filepath.Join(t.TempDir(), "fleet.db"), HealthAddress: "127.0.0.1:0"}, d)
	}()
	select {
	case <-ready:
		cancel()
		<-done
	case err := <-done:
		t.Fatalf("a held session ended the run: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not start")
	}
}
