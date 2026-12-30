package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/podman"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/cachegate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/credentials"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/discharge"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/membership"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scalesetaudit"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scheduler"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

type runtimeStore interface {
	runnerJobEvidence
	operations.Store
	app.EngineStore
	app.LiveInstanceStore
	lifecycle.StateStore
	lifecycle.HelpingGuestStore
	lifecycle.DemandReader
	DemandCursor(context.Context, int64) (int64, error)
	OperationCounts(context.Context) (int, int, error)
	OperationFailures(context.Context) ([]operations.OperationFailure, error)
	operations.DeadLetterStore
	operations.StalledOperationStore
	guestTrafficStore
	failedJobsStore
	Close() error
}

const canaryDemandLabel = "tart-fleet-canary"

type scaleSetSource interface {
	app.MessageSource
	lifecycle.ScaleSetControl
	GenerateJIT(context.Context, int64, string, string) (*githubscaleset.JITSecret, error)
	Close(context.Context) error
}

type scaleSetSourceFactory func(context.Context) (scaleSetSource, error)

type pollCapacitySource interface{ LastPollCapacity() int }

// recoveringScaleSetSource keeps the message-session and lifecycle-control
// views on one atomically replaceable official client. A failed long poll is a
// session failure, not a reason to reuse the same broken session forever.
type recoveringScaleSetSource struct {
	mu      sync.RWMutex
	source  scaleSetSource
	open    scaleSetSourceFactory
	limiter chan struct{}
	closed  bool
	// suspended is a session this node gave up on purpose, not one that broke.
	// A suspended source holds no session at all, which is what makes GitHub
	// stop binding new jobs to the scale set behind it (issue #297). It keeps
	// the client whose session it released: runner administration does not
	// ride on the session, and a yielded node must still be able to deregister
	// the runners it already owns (issue #432).
	suspended bool
	// released records that the broker no longer owns the current session, so a
	// later replacement must not try to delete it again. Without this, a
	// successful release followed by a failed open pins the binding to a session
	// whose second deletion can only fail.
	released bool
	policy   githubscaleset.SessionRecoveryPolicy
	failures githubscaleset.SessionFailureState
	// releaseRefusals counts the times GitHub refused to release the CURRENT
	// session. It lives beside failures rather than inside it because it keeps
	// its own clock: a healthy poll clears the consecutive-failure count, and a
	// session GitHub will not let go of stays exactly as dead across a healthy
	// poll as it was before one. Counting refusals only while polls also failed
	// is how the mini logged session_release_failed 20-35 times an hour for
	// days and never once recreated the session (issue #292).
	releaseRefusals int
	// abandoned is the permanent failure that ended a pending binding's attempts
	// to open its first session. The binding was deferred because the network
	// could not answer; once GitHub does answer and refuses -- a rejected key, a
	// deleted scale set -- retrying every poll cannot fix it, so every later poll
	// reports this failure without calling the broker again.
	abandoned error
	now       func() time.Time
}

type recoveringScaleSetConfig struct {
	source  scaleSetSource
	open    scaleSetSourceFactory
	limiter chan struct{}
	policy  githubscaleset.SessionRecoveryPolicy
	now     func() time.Time
	// pending starts the binding without a session because the first open hit a
	// transient network failure. The ingest loop opens it on a later poll.
	pending bool
	// suspended starts the binding withdrawn without ever opening a session
	// (issue #555). Only Resume opens the first session once the host recovers.
	suspended bool
}

func newRecoveringScaleSetSource(c recoveringScaleSetConfig) (*recoveringScaleSetSource, error) {
	withoutSession := c.pending || c.suspended
	if (c.pending && c.suspended) || (c.source == nil) != withoutSession || c.open == nil || c.limiter == nil {
		return nil, operations.ErrInvalid
	}
	if c.now == nil {
		c.now = time.Now
	}
	return &recoveringScaleSetSource{source: c.source, open: c.open, limiter: c.limiter,
		policy: c.policy, now: c.now, suspended: c.suspended, released: withoutSession}, nil
}

// transientStartupFailure reports whether a session that could not be opened at
// startup failed on the network rather than on anything the node got wrong.
//
// On 2026-10-13 the MacBook's controller exited 16 times in a row because one
// of its 24 bindings timed out reaching the broker while the home uplink was
// saturated, and launchd restarted it into the same timeout. A timeout, a
// refused or reset connection, or a failed DNS lookup is the network's state,
// not a reason to take the whole node out of the fleet; the binding starts
// pending and its ingest loop opens it once the network answers. Everything
// else -- a key GitHub rejects, a scale set that no longer exists, an invalid
// configuration -- stays fatal, because retrying cannot fix it.
func transientStartupFailure(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op)
}

// openPending opens the session a binding started without. It shares the
// recovery limiter so a node whose bindings all start pending cannot stampede
// the broker the moment the network returns.
func (s *recoveringScaleSetSource) openPending(ctx context.Context) error {
	select {
	case s.limiter <- struct{}{}:
		defer func() { <-s.limiter }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended || s.source != nil {
		return nil
	}
	opened, err := s.open(ctx)
	if err != nil {
		failure := &githubscaleset.SessionFailure{Reason: openFailureReason(err), Cause: err}
		if ctx.Err() == nil && !deferrableOpenFailure(err) {
			s.abandoned = failure
		}
		return failure
	}
	s.source = opened
	s.released = false
	s.failures = githubscaleset.SessionFailureState{}
	return nil
}

// deferrableOpenFailure is every reason a session could not be opened that a
// later attempt can cure without anyone changing anything: the network's state
// (transientStartupFailure), or a session another holder has not yet let go of
// (ADR 0063 d). Everything else is the node's own fault and stays fatal.
func deferrableOpenFailure(err error) bool {
	return transientStartupFailure(err) || githubscaleset.SessionHeld(err)
}

// openFailureReason names a failed open in the closed vocabulary. A held set is
// its own reason because its remedy is the opposite of a broken one: wait.
func openFailureReason(err error) string {
	if githubscaleset.SessionHeld(err) {
		return githubscaleset.ReasonSessionHeld
	}
	return githubscaleset.ReasonSessionCreateFailed
}

func (s *recoveringScaleSetSource) abandonment() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.abandoned
}

func (s *recoveringScaleSetSource) pendingOpen() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && !s.suspended && s.source == nil
}

// acquire lends the current client for work that needs a live message
// session: polling, acquiring a job, generating runner credentials. A
// suspended binding refuses all of it, because taking work is exactly what it
// withdrew from.
func (s *recoveringScaleSetSource) acquire() (scaleSetSource, func(), error) {
	s.mu.RLock()
	if s.closed || s.suspended || s.source == nil {
		s.mu.RUnlock()
		return nil, func() {}, operations.ErrInvalid
	}
	return s.source, s.mu.RUnlock, nil
}

// acquireAdmin lends the current client for runner administration, which
// GitHub serves without a message session and so survives a yield.
func (s *recoveringScaleSetSource) acquireAdmin() (scaleSetSource, func(), error) {
	s.mu.RLock()
	if s.closed || s.source == nil {
		s.mu.RUnlock()
		return nil, func() {}, githubscaleset.ErrRunnerAdminUnavailable
	}
	return s.source, s.mu.RUnlock, nil
}

func (s *recoveringScaleSetSource) Handle(ctx context.Context, commit func(context.Context, githubscaleset.Demand) error) error {
	if err := s.abandonment(); err != nil {
		return err
	}
	if s.pendingOpen() {
		if err := s.openPending(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
	source, release, err := s.acquire()
	if err != nil {
		return err
	}
	var commitErr error
	err = source.Handle(ctx, func(ctx context.Context, demand githubscaleset.Demand) error {
		commitErr = commit(ctx, demand)
		return commitErr
	})
	release()
	if err == nil {
		s.clearFailures()
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	// Count local refusals too: a committed inbox cursor can be ahead of the
	// session cursor. Bound retries so a poisoned projection cannot starve later
	// messages. Only callback provenance permits retaining the live session.
	decision := s.recordFailure(err)
	if errors.Is(commitErr, operations.ErrConflict) && errors.Is(err, operations.ErrConflict) && !decision.Discard {
		return &githubscaleset.SessionFailure{Reason: githubscaleset.ReasonDemandCommitConflict, Cause: err}
	}
	// Replacement outcomes remain closed-vocabulary; raw broker text is not logged.
	discard := decision.Discard || s.releaseRefusalsExceeded()
	replaceErr := s.replace(ctx, source, discard)
	if errors.Is(replaceErr, errScaleSetClose) {
		s.recordReleaseRefusal()
	}
	reason := replacementReason(replaceErr, decision.Reason)
	// The poll's own classification travels beside the replacement outcome. A
	// rate-limited poll whose session then fails to release and a dead session
	// whose release fails both reported session_release_failed and nothing else,
	// and they call for opposite operator responses (issue #292).
	return &githubscaleset.SessionFailure{Reason: reason, Poll: decision.Reason, Cause: err}
}

// replacementReason keeps the recovery outcome inside the closed vocabulary.
func replacementReason(err error, classified string) string {
	switch {
	case errors.Is(err, errScaleSetClose):
		return githubscaleset.ReasonSessionReleaseFailed
	case errors.Is(err, errScaleSetOpen):
		return githubscaleset.ReasonSessionCreateFailed
	default:
		return classified
	}
}

func (s *recoveringScaleSetSource) recordFailure(err error) githubscaleset.SessionRecoveryDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	decision := s.policy.OnFailure(s.failures, err, s.now())
	s.failures = decision.State
	return decision
}

// clearFailures is a healthy poll: the consecutive-failure clock resets, and
// deliberately nothing else does. A refused release is not undone by a poll
// that happened to succeed on the handle GitHub would not delete.
func (s *recoveringScaleSetSource) clearFailures() {
	s.mu.Lock()
	s.failures = githubscaleset.SessionFailureState{}
	s.mu.Unlock()
}

func (s *recoveringScaleSetSource) recordReleaseRefusal() {
	s.mu.Lock()
	s.releaseRefusals++
	s.mu.Unlock()
}

// releaseRefusalsExceeded reports that GitHub has refused to release this
// session as many times as the policy tolerates consecutive failures, so the
// next replacement proceeds without the release rather than asking again.
func (s *recoveringScaleSetSource) releaseRefusalsExceeded() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.releaseRefusals >= s.policy.ReleaseRefusalBound()
}

// replace discards the failed session and installs a replacement. discard means
// the failure is terminal or has exceeded its bounded escalation, so a broker
// that refuses to release the session must not keep the binding pinned to it.
func (s *recoveringScaleSetSource) replace(ctx context.Context, failed scaleSetSource, discard bool) error {
	select {
	case s.limiter <- struct{}{}:
		defer func() { <-s.limiter }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A poll that failed while the binding was being suspended must not reopen
	// the session the yield just released.
	if s.closed || s.suspended || s.source != failed {
		return nil
	}
	if !s.released {
		closeCtx, cancel := context.WithTimeout(ctx, scaleSetCloseTimeout)
		closeErr := failed.Close(closeCtx)
		cancel()
		if closeErr != nil && !discard {
			return errScaleSetClose
		}
		s.released = true
	}
	replacement, err := s.open(ctx)
	if err != nil {
		return errScaleSetOpen
	}
	s.source = replacement
	s.released = false
	s.failures = githubscaleset.SessionFailureState{}
	s.releaseRefusals = 0
	return nil
}

func (s *recoveringScaleSetSource) Registered(ctx context.Context, name string) (bool, error) {
	source, release, err := s.acquireAdmin()
	if err != nil {
		return false, err
	}
	defer release()
	return source.Registered(ctx, name)
}

func (s *recoveringScaleSetSource) AcquireAndGenerateJIT(ctx context.Context, requestID int64, name, workFolder string) (*githubscaleset.JITSecret, error) {
	source, release, err := s.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	return source.AcquireAndGenerateJIT(ctx, requestID, name, workFolder)
}

func (s *recoveringScaleSetSource) GenerateJIT(ctx context.Context, scaleSetID int64, name, workFolder string) (*githubscaleset.JITSecret, error) {
	source, release, err := s.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	return source.GenerateJIT(ctx, scaleSetID, name, workFolder)
}

func (s *recoveringScaleSetSource) Deregister(ctx context.Context, name string, runnerID int64) error {
	source, release, err := s.acquireAdmin()
	if err != nil {
		return err
	}
	defer release()
	return source.Deregister(ctx, name, runnerID)
}

// Suspend releases this binding's session without ending the source. It is the
// difference between a node that is idle and a node that has stopped competing
// for work it cannot run: the scale set survives, and GitHub binds its next job
// to a sibling advertising the same labels instead.
//
// A close GitHub refuses is reported rather than assumed: the caller retries,
// because a session this node believes it dropped while the broker still holds
// it is exactly the state that would strand the jobs this exists to free.
//
// The client stays: only its session is released, so the node can still
// deregister the runners it owns while it is out of the fleet (issue #432).
func (s *recoveringScaleSetSource) Suspend(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return nil
	}
	if s.source != nil && !s.released {
		closeCtx, cancel := context.WithTimeout(ctx, scaleSetCloseTimeout)
		err := s.source.Close(closeCtx)
		cancel()
		if err != nil {
			return err
		}
		s.released = true
	}
	s.suspended = true
	return nil
}

// Resume opens a fresh session through the same factory the failure path uses,
// so rejoining the fleet and recovering from a broken session are one mechanism
// with one set of conflict semantics.
func (s *recoveringScaleSetSource) Resume(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.suspended {
		return nil
	}
	replacement, err := s.open(ctx)
	if err != nil {
		return errScaleSetOpen
	}
	s.source = replacement
	s.released = false
	s.suspended = false
	s.abandoned = nil
	s.failures = githubscaleset.SessionFailureState{}
	return nil
}

// LastPollCapacity returns the evidence from the current broker session only.
// A binding that has no live session can offer no capacity (issue #520).
func (s *recoveringScaleSetSource) LastPollCapacity() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	source, ok := s.source.(pollCapacitySource)
	if !ok || s.closed || s.suspended || s.released {
		return 0
	}
	return source.LastPollCapacity()
}

// Connected reports that this binding has a live broker session.
func (s *recoveringScaleSetSource) Connected() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.source != nil && !s.closed && !s.suspended && !s.released
}

// connectedAmong tells of a binding whether its session is live.
func connectedAmong(sources map[membership.Key]yieldableSource) func(app.Binding) bool {
	return func(binding app.Binding) bool {
		source, ok := sources[membership.Key{Scope: binding.Scope, ID: int(binding.ScaleSetID)}].(interface{ Connected() bool })
		return ok && source.Connected()
	}
}

// Suspended reports whether this binding is currently withdrawn.
func (s *recoveringScaleSetSource) Suspended() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.suspended
}

func (s *recoveringScaleSetSource) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.source == nil || s.released {
		return nil
	}
	return s.source.Close(ctx)
}

type dependencies struct {
	// validateLocalHost checks local executable configuration in every mode,
	// before durable state or backend side effects.
	validateLocalHost func(config.Config) error

	// executes mirrors platform.executes: whether this node's backend can bring
	// an instance into existence at all. It is a question asked of the decoded
	// configuration, because on Linux the answer is a configured backend rather
	// than a kernel (ADR 0034, issue #139).
	executes func(config.Config) bool
	// preflight mirrors platform.preflight: the fail-closed check that a
	// configured execution technology is actually usable on this machine.
	preflight       func(context.Context, config.Config) error
	linuxImage      func(config.Config) string
	openConfig      func(string) (io.ReadCloser, error)
	openStore       func(context.Context, string) (runtimeStore, error)
	loadKey         func(context.Context, string, string, string) (*credentials.Secret, error)
	newScaleSet     func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error)
	newRESTObserver func(githubscaleset.ObserverConfig) (queueObserver, error)
	inventory       func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory
	listen          func(string, string) (net.Listener, error)
	adminListen     func(string) (net.Listener, error)
	cursor          func(context.Context, runtimeStore, int64) (int64, error)
	newVM           func(runtimeStore, config.Config, lifecycle.DrainControl) lifecycle.VMControl
	newReaper       func(runtimeStore, config.Config) discharge.VM
	readiness       func(config.Config) lifecycle.Readiness
	bootstrap       func(config.Config) lifecycle.Bootstrapper
	// gateFetch is how this node reaches its cache gate; nil is Go's own client.
	gateFetch cachegate.Fetch
	guestExec func(config.Config) executor.CommandRunner
	// hostTraffic is the Tart node's host-side counter reader (ADR 0080).
	hostTraffic func(config.Config) lifecycle.HostCounters
	now         func() time.Time
	after       func(time.Duration) <-chan time.Time
	leaseOwner  func(config.Config) string
}

var deps = defaultDependencies()

const (
	legacyScopeName    = "legacy"
	authorityLeaseName = "tart-runner-fleet-authority"
	// authorityLockSuffix names the kernel lock file beside the database. That
	// lock is what excludes a second controller; the row below only tells a
	// release from before ADR 0106, which cannot see the lock, to stay out.
	authorityLockSuffix = ".authority.lock"
	// authorityLeaseTTL has to outlast a storage stall, not detect a crash (the
	// kernel lock does that). Its only cost is a rollback straight after a hard
	// kill, where the older release waits for the row to expire.
	authorityLeaseTTL           = 5 * time.Minute
	authorityLeaseRenewInterval = 10 * time.Second
	// authorityLeaseAcquireWindow bounds how long a starting controller waits
	// for the lock or the row before giving up. It outlasts the thirty-second row
	// of a controller from before ADR 0106 that died without releasing it.
	authorityLeaseAcquireWindow = 45 * time.Second
	// authorityLeaseAcquireRetry paces reacquisition attempts inside the window.
	authorityLeaseAcquireRetry = 1 * time.Second
	// authorityLeaseRenewRetry paces grace retries after a renewal attempt that
	// failed fast and transiently (SQLite busy, an I/O error) while the lease is
	// still held. A slow attempt is not retried: it is given the lease's whole
	// remaining validity to finish (ADR 0075).
	authorityLeaseRenewRetry   = 2 * time.Second
	deletionConfirmationMaxAge = 30 * time.Second
	// containerStopGrace is how long podman lets a runner container's process
	// finish before it is killed. It is deliberately a constant rather than
	// Timeouts.Tart: the grace is spent *inside* the `podman stop` this adapter
	// runs under that timeout, so deriving one from the other would let a stop
	// that used its whole grace be cancelled at the exact moment it succeeded.
	containerStopGrace   = 10 * time.Second
	scaleSetCloseTimeout = 20 * time.Second
	// serviceStopTimeout is what work gets to obey a stop. After a lost authority
	// it covers the cleanup too: only the exit ends work that ignores it.
	serviceStopTimeout        = 5 * time.Second
	scaleSetCloseConcurrency  = 4
	lifecycleRetryMaxAttempts = 0
	provisionRetryMaximum     = 30 * time.Second
	drainRetryMaximum         = 30 * time.Second
)

var (
	errScaleSetClose = errors.New("scale-set session cleanup failed")
	errScaleSetOpen  = errors.New("recreate scale-set session failed")
)

func defaultDependencies() dependencies { return newDependencies(runtime.GOOS) }

// newDependencies is the production wiring for a node running goos. Everything
// a node's execution technology decides comes from platformFor; everything else
// is the same on every machine.
func newDependencies(goos string) dependencies {
	node := platformFor(goos)
	return dependencies{
		validateLocalHost: func(cfg config.Config) error {
			return app.ValidateLocalHost(cfg, goos, os.Stat, app.HostProductVersion)
		},
		executes:   node.executes,
		gateFetch:  gateFetchFor(goos),
		preflight:  node.preflight,
		linuxImage: node.linuxImage,
		// #nosec G304 -- the config path is an explicit operator-controlled CLI input.
		openConfig: func(path string) (io.ReadCloser, error) { return os.Open(path) },
		openStore:  func(ctx context.Context, path string) (runtimeStore, error) { return sqlite.Open(ctx, path) },
		loadKey: func(ctx context.Context, service, account, path string) (*credentials.Secret, error) {
			return (credentials.GitHubAppKey{}).Load(ctx, service, account, path)
		},
		newScaleSet: func(ctx context.Context, cfg githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
			return githubscaleset.NewGitHubAppScaleSet(ctx, cfg)
		},
		newRESTObserver: func(cfg githubscaleset.ObserverConfig) (queueObserver, error) {
			return githubscaleset.NewObserver(cfg)
		},
		inventory: func(store runtimeStore, cfg config.Config, recovery app.RecoveryObserver, drain *updateDrainController,
			hold *domain.StallHold,
		) app.Inventory {
			return app.ProductionInventory{Store: store, UpdateDrain: drain.Draining, StallHold: hold.Holding,
				Executor:                   node.executor(cfg),
				Host:                       node.host(cfg),
				Recovery:                   recovery,
				RecoveryConfirmationMaxAge: deletionConfirmationMaxAge,
				Capacity:                   domain.Resources{CPU: cfg.Linux.Capacity.CPU, MemoryMB: cfg.Linux.Capacity.MemoryMiB, Slots: cfg.Linux.MaxInstances},
				Guards: executor.Guardrails{MinFreeDiskGB: int64(cfg.Guards.MinFreeDiskGiB),
					MinFreeInodePercent:  cfg.Guards.MinFreeInodePercent,
					MinAvailableMemoryMB: int64(cfg.Guards.MinAvailableMemoryMiB), MaxSwapUsedMB: int64(cfg.Guards.MaxSwapUsedMiB),
					MinFreeSwapMB:             int64(cfg.Guards.MinFreeSwapMiB),
					SwapOutPagesPerSecond:     cfg.Guards.SwapOutPagesPerSecond,
					SwapOutHardPagesPerSecond: cfg.Guards.SwapOutHardPagesPerSecond,
					MemoryStallPercent:        cfg.Guards.MemoryStallPercent,
					MaxLoadAverage:            cfg.Guards.MaxLoadAverage, MinCPUidlePercent: cfg.Guards.MinCPUIdlePercent},
				ElasticHostEnvelope: cfg.Guards.ElasticHostEnvelope,
				HostBudget:          domain.Resources{CPU: cfg.HostBudget.CPU, MemoryMB: cfg.HostBudget.MemoryMiB},
				Guest:               guestLivenessTracker(node, cfg, time.Now),
				// Unconditional, unlike the guest tracker: the bound it enforces is not a
				// configured mechanism but the corroboration every other destructive premise
				// in this fleet already required, and this one did not (issue #246).
				// The clock is stated here for the same reason the guest tracker's is:
				// the accumulator judges its own instants, and a bound stamped on one
				// clock and judged against another silently never fires (issue #247).
				Power: &app.PowerCorroborator{Now: time.Now}}
		},
		listen:      net.Listen,
		adminListen: adminapi.Listen,
		cursor: func(ctx context.Context, store runtimeStore, id int64) (int64, error) {
			return store.DemandCursor(ctx, id)
		},
		newVM:       node.newVM,
		newReaper:   node.newReaper,
		readiness:   node.readiness,
		bootstrap:   node.bootstrap,
		guestExec:   node.guestExec,
		hostTraffic: node.hostTraffic,
		now:         time.Now,
		after:       time.After,
		leaseOwner: func(cfg config.Config) string {
			owner := cfg.GitHub.SessionOwner
			if owner == "" {
				owner = cfg.GitHub.Owner
			}
			return fmt.Sprintf("%s/%d", owner, os.Getpid())
		},
	}
}

// guestLivenessTracker builds this node's probe accumulator, or nil when either
// half of the mechanism is absent: a configuration that states no bound, or a
// backend with no guest to ask. Both are fail-open by construction — a nil
// tracker probes nothing, so no instance can ever be declared dead by a node
// that is not measuring.
func guestLivenessTracker(node platform, cfg config.Config, now func() time.Time) *app.GuestLivenessTracker {
	probe := guestProbe(node.guestExec, cfg)
	if !cfg.GuestLiveness.Enabled() || probe == nil {
		return nil
	}
	return &app.GuestLivenessTracker{Probe: probe, Now: now,
		Policy: domain.GuestLivenessPolicy{ConsecutiveRefusals: cfg.GuestLiveness.ConsecutiveRefusals,
			Window: cfg.GuestLiveness.Window}}
}

func runDaemon(ctx context.Context, opts options) error { return runWithDependencies(ctx, opts, deps) }

func runWithDependencies(ctx context.Context, opts options, d dependencies) (retErr error) {
	if !opts.Mode.Valid() {
		return errors.New("invalid controller mode")
	}
	if opts.Mode == reconcile.Canary && (strings.TrimSpace(opts.CanaryScope) == "" || strings.TrimSpace(opts.CanaryProfile) == "") {
		return errors.New("canary requires an exact scope and profile")
	}
	file, err := d.openConfig(opts.ConfigPath)
	if err != nil {
		return fmt.Errorf("open config: %w", err)
	}
	cfg, decodeErr := config.Decode(file)
	closeErr := file.Close()
	if decodeErr != nil {
		return decodeErr
	}
	if closeErr != nil {
		return fmt.Errorf("close config: %w", closeErr)
	}
	// Where the configuration was found is where this node keeps its state, and a
	// backend that must materialise a file needs somewhere it owns. Derived here
	// rather than decoded, because it is a fact about this process's invocation
	// and not about the document.
	cfg.StateDir = filepath.Dir(opts.ConfigPath)
	if err := d.validateLocalHost(cfg); err != nil {
		return fmt.Errorf("local host preflight: %w", err)
	}
	if opts.Mode != reconcile.Observe {
		// A node with no execution technology may observe and nothing else. Shadow,
		// canary and authority all exist to act on a machine this build cannot act
		// on, and every plan they produced would end in a refused Create. Refusing
		// here makes that a startup error an operator reads once, instead of a queue
		// of parked dead letters they read for an hour (ADR 0034, and Phase 1 Part A
		// of docs/MULTI_NODE_PLAN.md, which brings the node up in observe mode).
		//
		// The question is asked of the configuration rather than of the platform,
		// because on Linux the two stages of the bring-up differ only by an
		// `executor` block: issue #138's node has none and observes, and issue
		// #139's names podman and provisions.
		if !d.executes(cfg) {
			return fmt.Errorf("controller mode %s requires an execution backend, which this node has none configured for", opts.Mode)
		}
		if err := cfg.ValidateAuthority(); err != nil {
			return err
		}
		// The backend is configured; now prove it is there. An absent or root-ful
		// container runtime is a refusal to start, never a node that promises
		// GitHub a runner it cannot build.
		if d.preflight != nil {
			if err := d.preflight(ctx, cfg); err != nil {
				return fmt.Errorf("execution backend preflight: %w", err)
			}
		}
	}
	store, err := d.openStore(ctx, opts.DatabasePath)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	schedulerConfig := app.BuildSchedulerConfig(cfg)
	bindings, err := app.BuildBindings(cfg, schedulerConfig)
	if err != nil {
		return err
	}
	bindings, err = selectRuntimeBindings(bindings, opts)
	if err != nil {
		return err
	}
	var authority *authorityLease
	held := context.Background()
	// cleanup bounds everything that runs on the way out.
	cleanup, stopCleanup := context.WithCancel(context.Background())
	defer stopCleanup()
	controllerLeaseOwner := ""
	if opts.Mode == reconcile.Canary || opts.Mode == reconcile.Authority {
		controllerLeaseOwner = d.leaseOwner(cfg)
		authority, err = startAuthority(ctx, store, opts.DatabasePath, d.now, d.after)
		if err != nil {
			return fmt.Errorf("acquire controller authority: %w", err)
		}
		defer authority.Close()
		// Losing authority stops everything below, whether it is still starting,
		// running or draining, and is what the daemon then reports.
		held = authority.held
		var stopActing context.CancelFunc
		ctx, stopActing = context.WithCancel(ctx)
		defer stopActing()
		defer context.AfterFunc(held, func() {
			stopActing()
			time.AfterFunc(serviceStopTimeout, stopCleanup)
		})()
		defer func() {
			if held.Err() != nil {
				retErr = errors.Join(fmt.Errorf("controller authority lost: %w", context.Cause(held)), retErr)
			}
		}()
	}

	profiles := make([]string, 0, len(schedulerConfig.Profiles))
	for id := range schedulerConfig.Profiles {
		profiles = append(profiles, string(id))
	}
	officialScaleSetSessions := opts.Mode != reconcile.Observe
	canonicalRESTInventory := cfg.GitHub.CanonicalJobInventory
	criticalObservations := []string{"operations", "scheduler"}
	if officialScaleSetSessions {
		for _, binding := range bindings {
			criticalObservations = append(criticalObservations, fmt.Sprintf("github-%d", binding.StoreKey))
		}
	}
	if canonicalRESTInventory {
		for scope := range bindingsByScope(bindings) {
			criticalObservations = append(criticalObservations, telemetry.RESTInventoryObservationPrefix+scope)
		}
	}
	health, _ := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{Profiles: profiles,
		CriticalObservations: criticalObservations, CriticalObservationTTL: 2 * time.Minute,
		FailureComponents: failureComponents, AdmissionFloors: admissionFloors(cfg)})
	// What this node is CONFIGURED with is published before either server
	// accepts a request, so no status document is ever served without it: until
	// ADR 0053 the only way to read another node's load-bearing settings was to
	// open its file over SSH, and one node running for weeks without
	// `macosBurst.mixedPlatformAdmission` while its peer had it was invisible to
	// every check either node ran (issue #304).
	health.SetPolicy(nodePolicy(cfg))
	serverConfig := telemetry.ServerConfig{ControllerVersion: opts.Version, ControllerMode: string(opts.Mode)}
	healthServer, _ := telemetry.NewServer(health, serverConfig)
	listener, err := d.listen("tcp", opts.HealthAddress)
	if err != nil {
		return fmt.Errorf("listen health: %w", err)
	}
	defer func() { _ = listener.Close() }()
	// Only the private socket server carries the mutator, so the loopback health
	// listener has no mutating route at all. Authority gating is the daemon's, not
	// the CLI's: a direct socket caller must meet the same bar.
	adminConfig := serverConfig
	adminConfig.Mutator = heldMutator{held: held, Mutator: discharge.Service{Store: store, VM: d.newReaper(store, cfg),
		Authority: opts.Mode == reconcile.Authority, Now: d.now,
		Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))}}
	adminConfig.Traffic = guestTrafficReader{Store: store}
	adminConfig.FailedJobs = failedJobsReader{Store: store}
	adminServer, _ := telemetry.NewServer(health, adminConfig)
	adminListener, err := d.adminListen(opts.AdminSocket)
	if err != nil {
		return fmt.Errorf("listen admin: %w", err)
	}
	defer func() { _ = adminListener.Close() }()
	type serverResult struct {
		name string
		err  error
	}
	serverDone := make(chan serverResult, 2)
	go func() { serverDone <- serverResult{name: "health", err: healthServer.Serve(listener)} }()
	go func() { serverDone <- serverResult{name: "admin", err: adminServer.Serve(adminListener)} }()
	stopServers := sync.OnceFunc(func() {
		shutdown, cancel := context.WithTimeout(cleanup, 5*time.Second)
		defer cancel()
		// Of the two servers only admin can act, so it gets the whole budget.
		if err := adminServer.Shutdown(shutdown); err != nil {
			authority.keepUntilExit()
		}
		_ = healthServer.Shutdown(shutdown)
	})
	defer stopServers()

	reporter := newFailureReporter(os.Stderr, d.now)
	// Consulted by the scheduler's host observation on every tick: a node
	// draining toward its own update refuses admission while the instances it is
	// waiting on finish, which is how quiescence becomes reachable at all.
	updateDrain := newUpdateDrainController(updateDrainPolicy(cfg),
		installationRoot(opts.ExecutablePath, opts.ConfigPath), opts.Version, autoupdate.ReleaseDirNames, reporter)
	reporter.counter = health
	// What runner version each base image carries is a fact about the
	// configuration this process started with, and configuration does not change
	// without a restart, so it is published once rather than recomputed on every
	// tick. A refusal is said out loud: an unpublished set renders as "no image is
	// behind", which is precisely the silence issue #206 exists to remove.
	if err := health.SetRunnerImages(runnerImages(cfg)); err != nil {
		reporter.logger.Warn("runner image versions were refused, so this node cannot judge its own "+
			"brownout compliance", "error", err, "linuxBaseVm", cfg.Linux.BaseVM, "macosBaseVm", cfg.MacOS.BaseVM)
	}
	// Which pinned tool versions each base image lacks is the same kind of fact,
	// published once for the same reason (ADR 0079). A refusal leaves the check
	// unreported rather than passing.
	if err := health.SetImageTools(imageTools(cfg)); err != nil {
		reporter.logger.Warn("image tool declarations were refused, so this node cannot report tool drift",
			"error", err, "linuxBaseVm", cfg.Linux.BaseVM, "macosBaseVm", cfg.MacOS.BaseVM)
	}
	// Whether a Linux guest's kernel can leave evidence behind when it dies is
	// also a fact about the configuration this process started with. Three
	// incidents (#236, #258, #259) ended at *trigger unidentified* because the
	// serial sink was off on every node; publishing the posture once here is what
	// makes the lapse a doctor finding instead of an operator's memory.
	health.SetGuestConsole(guestConsole(runtime.GOOS, cfg))
	// Whether the host OOM killer ranks container guests below root-owned
	// processes is set by hand on each Linux host (ADR 0104), so it is a doctor
	// finding rather than an operator's memory too.
	health.SetOOMProtection(oomProtection(runtime.GOOS, cfg, string(opts.Mode), os.ReadFile))
	coordinator := app.DemandCoordinator{Store: store, Now: d.now, StatisticsMaxAge: 2 * time.Minute,
		StrictJobRouting: opts.Mode != reconcile.Canary, OnSequenceReset: reporter.reportSequenceReset,
		Priority: cfg.Priority.Policy()}
	// One state for the whole node: withdrawal is a property of the machine's
	// ability to admit, not of any single binding, and the ingesters must read
	// the same conclusion the controller acts on.
	yieldState := newSessionYieldState(sessionYieldPolicy{Enabled: cfg.SessionYield.Enabled,
		BlockedFor: cfg.SessionYield.BlockedFor, HealthyFor: cfg.SessionYield.HealthyFor})
	ingesters := make([]app.Ingester, 0, len(bindings))
	var recoveryAuditor *parkedScaleSetAuditor
	closers := make([]scaleSetSource, 0, len(bindings))
	// Only truthful capacity is lowered to the residual (issue #388). Without
	// canonical inventory the configured capacity is deliberately inflated for
	// queue lookahead (ADR 0009), and that mechanism needs it advertised as is.
	// A gate reopens for the advertisement after the same continuous admission
	// session yield rejoins after (issue #483), whether or not yield is enabled.
	var advertiser *app.ResidualAdvertisement
	if canonicalRESTInventory {
		advertiser = &app.ResidualAdvertisement{Reopen: cfg.SessionYield.HealthyFor}
	}
	// Only the authority starts guests, and only its audit lists the peers.
	var help *app.Helping
	// memberSources keys each binding's session by the scale set it polls, which
	// is the key the scale-set audit's verdict arrives under (ADR 0063).
	memberSources := make(map[membership.Key]yieldableSource, len(bindings))
	recoveryLimiter := make(chan struct{}, scaleSetCloseConcurrency)
	controls := make(map[lifecycle.SourceKey]lifecycle.SourceBinding)
	control := &lifecycle.ControlRouter{State: store, Demand: store, Sources: controls, Now: d.now}
	var recovery app.RecoveryObserver
	if opts.Mode != reconcile.Observe {
		recovery = control
	}
	// The engine folds each tick's plan into this hold and the inventory's host
	// gate reads it back on the next: a node whose guests have stopped starting
	// the jobs it takes refuses new work by name for a bounded time (ADR 0105).
	stallHold := &domain.StallHold{Policy: domain.StalledAssignmentHold}
	inventory := d.inventory(store, cfg, recovery, updateDrain, stallHold)
	var advertisedReady <-chan struct{}
	var releaseFirstPolls func()
	var startupWithdrawReason string
	if officialScaleSetSessions || canonicalRESTInventory {
		service, account, path := githubCredential(cfg)
		secret, err := d.loadKey(ctx, service, account, path)
		if err != nil {
			return err
		}
		privateKey := githubscaleset.NewPrivateKeySecret(secret.Reveal())
		secret.Destroy()
		defer privateKey.Destroy()
		if officialScaleSetSessions {
			if advertiser != nil {
				ready := make(chan struct{})
				advertisedReady = ready
				releaseFirstPolls = sync.OnceFunc(func() { close(ready) })
			}
			startupWithdrawReason = startupWithdrawalReason(ctx, cfg, inventory, store)
			if startupWithdrawReason != "" {
				yieldState.StartWithdrawn(d.now().UTC())
			}
			defer func() {
				// Closing takes long enough for an operator to start a discharge.
				stopServers()
				closeCtx, cancel := context.WithTimeout(cleanup, scaleSetCloseTimeout)
				defer cancel()
				if closeErr := closeScaleSetSources(closeCtx, closers); closeErr != nil {
					if retErr == nil {
						retErr = closeErr
					} else {
						retErr = errors.Join(retErr, closeErr)
					}
				}
			}()
			for _, binding := range bindings {
				settings, err := sourceSettingsFor(cfg, binding)
				if err != nil {
					return err
				}
				var capacity func() int
				if advertiser != nil {
					key, configured := binding.StoreKey, settings.scaleSet.MaxCapacity
					capacity = func() int { return advertiser.Capacity(key, configured) }
				}
				openSource := func(openCtx context.Context) (scaleSetSource, error) {
					cursor, cursorErr := d.cursor(openCtx, store, settings.cursorKey)
					if cursorErr != nil {
						return nil, cursorErr
					}
					return d.newScaleSet(openCtx, githubscaleset.GitHubAppScaleSetConfig{GitHubConfigURL: settings.configURL,
						ClientID: settings.clientID, InstallationID: settings.installationID, PrivateKey: privateKey,
						ScaleSetID: settings.scaleSet.ID, Owner: settings.owner, MaxCapacity: settings.scaleSet.MaxCapacity, Capacity: capacity, InitialCursor: int(cursor),
						RequestTimeout: cfg.Timeouts.GitHub,
						System:         "tart-runner-fleet", Version: opts.Version, Subsystem: "controller"})
				}
				var initial scaleSetSource
				deferred := false
				if startupWithdrawReason == "" {
					initial, err = openSource(ctx)
					if err != nil {
						if ctx.Err() != nil || !deferrableOpenFailure(err) {
							return err
						}
						reporter.logger.Warn("scale-set session deferred", "scope", binding.Scope,
							"profile", string(binding.Profile.ID), "scaleSet", settings.scaleSet.ID,
							"reason", openFailureReason(err))
						initial, deferred = nil, true
					}
				}
				source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{source: initial, pending: deferred,
					suspended: startupWithdrawReason != "",
					open:      openSource, limiter: recoveryLimiter, now: d.now,
					policy: githubscaleset.SessionRecoveryPolicy{
						MaxConsecutiveFailures: cfg.SessionRecovery.MaxConsecutiveFailures,
						FailureWindow:          cfg.SessionRecovery.FailureWindow}})
				if err != nil {
					if initial != nil {
						_ = initial.Close(ctx)
					}
					return err
				}
				closers = append(closers, source)
				memberSources[membership.Key{Scope: binding.Scope, ID: int(binding.ScaleSetID)}] = source
				ingesters = append(ingesters, boundIngester{coordinator: coordinator, binding: binding, source: source,
					health: health, observation: fmt.Sprintf("github-%d", binding.StoreKey), reporter: reporter,
					yield: yieldState, ready: advertisedReady})
				for _, target := range bindingTargets(binding, cfg.Targets) {
					key := lifecycle.SourceKey{Repo: target, Profile: binding.Profile.ID}
					if _, duplicate := controls[key]; duplicate {
						return fmt.Errorf("duplicate GitHub control binding for %s/%s", target, binding.Profile.ID)
					}
					controls[key] = lifecycle.SourceBinding{StoreKey: binding.StoreKey, Source: source}
				}
			}
			// Only the authority audits. A shadow or canary process holds no
			// mandate over the fleet's scale sets, and an observe node has no
			// GitHub App authority at all -- it would publish an audit it cannot
			// perform, which is worse than the silence it replaces.
			if auditInterval := cfg.GitHub.ParkedScaleSetAuditInterval(); opts.Mode == reconcile.Authority &&
				auditInterval > 0 && len(cfg.GitHub.Scopes) > 0 {
				recoveryAuditor = &parkedScaleSetAuditor{wake: make(chan struct{}, 1), config: cfg, key: privateKey,
					open: func(admin githubscaleset.GitHubAppAdminConfig) (scalesetaudit.Client, error) {
						return githubscaleset.NewAuditor(admin)
					},
					version: opts.Version, interval: auditInterval, health: health, now: d.now}
				ingesters = append(ingesters, recoveryAuditor)
				help = &app.Helping{Admitting: advertiser.Admitting, Connected: connectedAmong(memberSources)}
			}
		}
		if canonicalRESTInventory {
			for scope, scopeBindings := range bindingsByScope(bindings) {
				settings, err := sourceSettingsFor(cfg, scopeBindings[0])
				if err != nil {
					return err
				}
				apiBase, err := githubscaleset.APIBaseURL(settings.configURL)
				if err != nil {
					return err
				}
				tokens, err := githubscaleset.NewInstallationTokenSource(githubscaleset.InstallationTokenConfig{
					APIBaseURL: apiBase, ClientID: settings.clientID, InstallationID: settings.installationID,
					PrivateKey: privateKey, Timeout: cfg.Timeouts.GitHub,
				})
				if err != nil {
					return err
				}
				observer, err := d.newRESTObserver(githubscaleset.ObserverConfig{BaseURL: apiBase,
					Repositories: repositoriesForBindings(scopeBindings, cfg.Targets), HTTP: githubscaleset.HTTPClient,
					Tokens: tokens, Timeout: cfg.Timeouts.GitHub})
				if err != nil {
					return err
				}
				var recovery *app.OrphanRecovery
				if opts.Mode == reconcile.Authority && cfg.GitHub.OrphanRequeue.Mode != "" && cfg.GitHub.OrphanRequeue.Mode != "off" {
					ledger, ledgerOK := store.(app.OrphanRequeueStore)
					api, apiOK := observer.(app.OrphanRequeueAPI)
					if !ledgerOK || !apiOK {
						return errors.New("orphan recovery requires durable store and REST action adapter")
					}
					recovery = &app.OrphanRecovery{Config: cfg.GitHub.OrphanRequeue, Store: ledger, API: api,
						CanOffer: func(binding app.Binding) bool {
							return bindingCanOffer(yieldState, memberSources, advertiser, binding)
						}}
					if recoveryAuditor != nil {
						recovery.RequestAudit = recoveryAuditor.RequestFresh
					}
				}
				orphanMode := cfg.GitHub.OrphanRequeue.Mode
				if orphanMode == "" {
					orphanMode = "off"
				}
				rest := &restQueueIngester{orphanMode: orphanMode, recovery: recovery, coordinator: coordinator, bindings: scopeBindings,
					observer: observer, interval: max(30*time.Second, cfg.PollInterval), health: health,
					auditInterval: cfg.GitHub.ParkedScaleSetAuditInterval(),
					observation:   telemetry.RESTInventoryObservationPrefix + scope, now: d.now, reporter: reporter}
				if help != nil {
					peers, err := githubscaleset.NewAuditor(githubscaleset.GitHubAppAdminConfig{GitHubConfigURL: settings.configURL,
						ClientID: settings.clientID, InstallationID: settings.installationID, PrivateKey: privateKey,
						System: "tart-runner-fleet", Version: opts.Version, Subsystem: "helper"})
					if err != nil {
						return err
					}
					rest.help, rest.peerSet = help, peers.ScaleSet
				}
				ingesters = append(ingesters, rest)
			}
		}
	}
	refusals := &app.RunnerRefusals{Now: d.now}
	releases := &runnerReleases{}
	if opts.Mode == reconcile.Authority {
		ingesters = append(ingesters, &runnerReleaseObserver{releases: releases, fetch: fetchRunnerReleases,
			now: d.now, warn: reporter.logger.Warn})
	}
	engine := app.Engine{StallHold: stallHold, Refusals: refusals, Images: d.imageGenerations(cfg), Store: store, Demand: coordinator, Inventory: inventory, Config: schedulerConfig,
		Bindings: bindings, ControllerID: "tart-runner-fleet", Mode: opts.Mode, Now: d.now, Help: help,
		EndHelpers: lifecycle.HelpingGuests{Store: store, Control: control, Report: reporter.report}.End,
		BindingWithdrawn: func(binding app.Binding) bool {
			source := memberSources[membership.Key{Scope: binding.Scope, ID: int(binding.ScaleSetID)}]
			return source != nil && source.Suspended()
		}}
	yield := newSessionYieldController(yieldState, closers, reporter)
	if startupWithdrawReason != "" && yield != nil {
		reporter.reportSessionYield(sessionYieldWithdraw.String(), startupWithdrawReason, 0)
		total, withdrawn := yield.Bindings()
		health.SetSessionYield(telemetry.SessionYieldMetric{Yielded: true, Reason: startupWithdrawReason,
			Since: yield.Since(), Bindings: total, Withdrawn: withdrawn})
	}
	member := newMembershipController(membershipMode(opts.Mode, cfg), cfg.GitHub.ParkedScaleSetAuditInterval(),
		memberSources, reporter)
	if yield != nil && member != nil {
		yield.excluded = member.excludes
	}
	ticker := engineTicker{engine: engine, health: health, profiles: profiles, operationCounts: store.OperationCounts,
		operationFailures: store.OperationFailures, deadLetters: store.DeadLetters,
		stalledOperations: store.StalledOperations, now: d.now, reporter: reporter, yield: yield, drain: updateDrain,
		membership: member, advertiser: advertiser, gate: &admissionGate{}, runnerImages: cfg, releases: releases,
		releaseFirstPolls: releaseFirstPolls}
	if opts.Mode == reconcile.Authority {
		cleanup := discharge.Service{Store: store, VM: d.newReaper(store, cfg), Authority: true, Now: d.now,
			Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))}
		ticker.recoverCleanup = func(ctx context.Context, letter operations.DeadLetter, instance domain.Instance, hostHealthy bool) error {
			return cleanup.RecoverCleanup(ctx, letter, instance, hostHealthy, control)
		}
	}
	var worker app.WorkRunner
	traffic, hostTraffic := d.guestTraffic(store, health, cfg, reporter.logger.Warn)
	if opts.Mode == reconcile.Canary || opts.Mode == reconcile.Authority {
		vm := d.newVM(store, cfg, control)
		diskGiB := profileDiskFloors(cfg)
		worker = operationRunner{worker: operations.Worker{
			Store: store, Owner: controllerLeaseOwner, MaxConcurrent: workerConcurrency(opts.Mode, cfg),
			Executors: map[string]operations.Executor{
				lifecycle.OperationProvision: lifecycle.ProvisionExecutor{State: store, VM: vm, Ready: d.readiness(cfg),
					Registration: control, Bootstrap: withCacheGate(d.bootstrap(cfg),
						newCacheGate(ctx, cfg, health, d.now, d.gateFetch, d.after, reporter.logger.Warn), newNPMRoute(ctx, cfg, health, d.now, d.gateFetch), cfg.CacheGate), Bases: map[domain.Platform]string{
						domain.PlatformLinux: d.linuxImage(cfg), domain.PlatformMacOS: cfg.MacOS.BaseVM}, DiskGiB: diskGiB,
					Capabilities: profileCapabilities(cfg), ContainerGuest: runsContainers(cfg), OnReplace: reporter.reportReplacement},
				lifecycle.OperationDrain: lifecycle.DrainExecutor{State: store, VM: vm, Control: control,
					ConfirmationMaxAge: deletionConfirmationMaxAge, Guest: guestProbe(d.guestExec, cfg), Now: d.now,
					OnAbort: reporter.reportDrainAbort, OnStop: reporter.reportGuestStop, Traffic: traffic, Refusal: d.runnerRefusalReader(cfg, store, refusals)},
			},
			Retry: operations.RetryPolicy{Maximum: provisionRetryMaximum, MaxAttempts: lifecycleRetryMaxAttempts},
			RetryByKind: map[string]operations.RetryPolicy{
				lifecycle.OperationDrain: operations.DurableCleanupRetryPolicy(drainRetryMaximum),
			},
			OperationDeadline: lifecycleOperationDeadline(cfg),
		}}
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	serviceDone := make(chan error, 1)
	go func() {
		if worker != nil && hostTraffic != nil {
			// Reading the host's counters is best-effort and independent of the
			// drain (ADR 0080). It never touches a guest.
			sweepCtx, stopSweep := context.WithCancel(runCtx)
			sweepDone := make(chan struct{})
			ticks := time.NewTicker(lifecycle.HostTrafficInterval)
			go func() {
				defer close(sweepDone)
				lifecycle.HostTrafficSweeper{Source: store, Recorder: hostTraffic, Tick: ticks.C}.Run(sweepCtx)
			}()
			defer func() { stopSweep(); ticks.Stop(); <-sweepDone }()
		}
		if releaseFirstPolls != nil {
			timeout := time.AfterFunc(cfg.PollInterval, releaseFirstPolls)
			defer timeout.Stop()
		}
		serviceDone <- (app.Service{Ticker: ticker, Ingesters: ingesters, Worker: worker,
			TickInterval: cfg.PollInterval, WorkInterval: 250 * time.Millisecond,
			OnFailure: reporter.report}).Run(runCtx)
	}()
	var failure error
	select {
	case err := <-serviceDone:
		return err
	case <-held.Done():
	case result := <-serverDone:
		failure = fmt.Errorf("%s %w", result.name, serverFailure(result.err))
	}
	cancelRun()
	select {
	case <-serviceDone:
	case <-time.After(serviceStopTimeout):
		authority.keepUntilExit()
		failure = errors.Join(failure, errors.New("service shutdown timed out"))
	}
	return failure
}

func profileDiskFloors(cfg config.Config) map[domain.ProfileID]int {
	floors := make(map[domain.ProfileID]int, len(cfg.Linux.Profiles)+2)
	for _, profile := range cfg.Linux.Profiles {
		floors[domain.ProfileID(profile.ID)] = profile.DiskGiB
	}
	if cfg.MacOS.Enabled {
		floors[domain.ProfileID(cfg.MacOS.Builder.ID)] = cfg.MacOS.Builder.DiskGiB
		floors[domain.ProfileID(cfg.MacOS.Compact.ID)] = cfg.MacOS.Compact.DiskGiB
	}
	return floors
}

// profileCapabilities is what each profile's guest image must provide, keyed the
// way an instance records itself. A durable instance carries its profile and not
// the scale set it was spawned for, and a profile may be exposed by more than
// one scope, so the union across every scale set routed to it is both the
// conservative answer and the only one derivable at this point.
// runnerImages projects each base image this node boots into the telemetry DTO,
// carrying the verdict internal/config computed rather than a second opinion.
// The floor rule is stated once, as config.RunnerImage.Reason, so the metric,
// the `fleet doctor` finding and the configuration file cannot disagree about
// which image GitHub is about to stop accepting registrations from.
func runnerImages(cfg config.Config) []telemetry.RunnerImageMetric {
	declared := cfg.RunnerImages()
	images := make([]telemetry.RunnerImageMetric, 0, len(declared))
	for _, image := range declared {
		images = append(images, telemetry.RunnerImageMetric{Platform: image.Platform, VM: image.VM,
			Version: image.Version, Floor: image.Floor, BelowFloor: image.BelowFloor(), Reason: image.Reason()})
	}
	return images
}

// imageTools projects each base image's tool coverage into the telemetry DTO,
// carrying the verdict config.ImageTools.Reason computed (ADR 0079).
func imageTools(cfg config.Config) []telemetry.ImageToolsMetric {
	declared := cfg.ImageTools()
	images := make([]telemetry.ImageToolsMetric, 0, len(declared))
	for _, image := range declared {
		missing := make([]string, 0, len(image.Missing))
		for _, gap := range image.Missing {
			missing = append(missing, gap.Tool)
		}
		images = append(images, telemetry.ImageToolsMetric{Platform: image.Platform, VM: image.VM,
			Declared: image.Declared, Missing: missing, Reason: image.Reason()})
	}
	return images
}

// guestConsole is the node's answer to the doctor check's one question: does
// this machine boot Linux guests through Tart, and are their consoles captured?
//
// BootsLinuxGuests asks about the OPERATING SYSTEM as well as the execution
// this node declares, and neither half is incidental. Only a Mac boots a Tart
// guest whose kernel can die with a console nobody kept — an observe-only Linux
// node and a podman container node have no such guest — and only a node that
// declares Linux profiles can route work to one at all.
//
// It asks `Config.ExecutesLinux` rather than reading `linux.baseVm` because the
// field cannot answer either question. The schema keeps a base VM name in every
// node's file, including nodes that will never clone it (ADR 0034), and after
// ADR 0055's retirement a Mac may still carry the name of an image no profile
// routes to. An image nothing can be booted from loses no console.
func guestConsole(goos string, cfg config.Config) telemetry.GuestConsoleMetric {
	return telemetry.GuestConsoleMetric{BootsLinuxGuests: goos == "darwin" && cfg.ExecutesLinux(),
		SerialLogConfigured: cfg.Linux.SerialLogDirectory != ""}
}

// oomProtection reads the oom_score_adj a Linux container node's guests
// inherit: the daemon's own, which conmon, every container and (through
// PIPELINE_JOB_OOMSCOREADJ) every job step take (ADR 0103). It sizes the
// target from the largest Linux profile and the host's RAM plus swap, read
// again whenever status is published, never from the free envelope, which
// shrinks as the node fills (ADR 0104). Only
// such a node applies; a Mac's Tart guests are not processes its OOM killer
// can pick one by one, and a Linux node with no backend runs no guests.
func oomProtection(goos string, cfg config.Config, mode string, read func(string) ([]byte, error)) telemetry.OOMProtectionMetric {
	metric := telemetry.OOMProtectionMetric{RunsContainerGuests: goos == "linux" && cfg.Executor.Backend == config.ExecutorPodman}
	if !metric.RunsContainerGuests {
		return metric
	}
	limit := cfg.LargestLinuxProfileMiB()
	metric.Command = fmt.Sprintf("sudo deploy/oom-protection/oom-protection.sh --unit %s %d %d",
		autoupdate.SystemdUnitName(mode), os.Getuid(), limit)
	if raw, err := read(podman.SelfOOMScoreAdjPath); err == nil {
		metric.GuestOOMScoreAdj, metric.Measured = podman.ParseOOMScoreAdj(raw)
	}
	metric.Target = func() (int, bool) {
		if cfg.Executor.YieldMemory {
			return 1000, true // the most the kernel gives a process, so every value will do
		}
		meminfo, err := read("/proc/meminfo")
		if err != nil {
			return 0, false
		}
		return podman.RequiredGuestOOMScoreAdj(limit, meminfo, os.Getpagesize())
	}
	return metric
}

// nodePolicy is this node's declaration of the load-bearing configuration it
// runs with. The projection — what is load-bearing, and what is a credential or
// a per-host path that must never appear — is the configuration package's
// judgement; the daemon only carries it and its digest to telemetry.
func nodePolicy(cfg config.Config) telemetry.PolicyMetric {
	policy := config.ProjectPolicy(cfg)
	return telemetry.PolicyMetric{Digest: policy.Digest(), Fields: policy.Fields()}
}

func profileCapabilities(cfg config.Config) map[domain.ProfileID][]string {
	required := cfg.ProfileRequiredCapabilities()
	capabilities := make(map[domain.ProfileID][]string, len(required))
	for profile, names := range required {
		capabilities[domain.ProfileID(profile)] = names
	}
	return capabilities
}

func closeScaleSetSources(ctx context.Context, sources []scaleSetSource) error {
	active := make([]scaleSetSource, 0, len(sources))
	for _, source := range sources {
		if source != nil {
			active = append(active, source)
		}
	}
	if len(active) == 0 {
		return nil
	}

	jobs := make(chan scaleSetSource)
	failures := make(chan struct{}, len(active))
	workers := min(scaleSetCloseConcurrency, len(active))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for source := range jobs {
				if err := source.Close(ctx); err != nil {
					failures <- struct{}{}
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, source := range active {
			select {
			case jobs <- source:
			case <-ctx.Done():
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		if failed := len(failures); failed > 0 {
			return fmt.Errorf("%w: %d source(s)", errScaleSetClose, failed)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: deadline exceeded", errScaleSetClose)
	}
}

func selectRuntimeBindings(bindings []app.Binding, opts options) ([]app.Binding, error) {
	if opts.Mode != reconcile.Canary {
		return append([]app.Binding(nil), bindings...), nil
	}
	scope := strings.TrimSpace(opts.CanaryScope)
	profile := domain.ProfileID(strings.TrimSpace(opts.CanaryProfile))
	if scope == "" || profile == "" {
		return nil, errors.New("canary requires an exact scope and profile")
	}
	selected := make([]app.Binding, 0, 1)
	for _, binding := range bindings {
		bindingScope := binding.Scope
		if bindingScope == "" {
			bindingScope = legacyScopeName
		}
		if bindingScope == scope && binding.Profile.ID == profile {
			binding.Targets = append([]string(nil), binding.Targets...)
			binding.ScaleSetLabels = append([]string(nil), binding.ScaleSetLabels...)
			binding.RequiredLabels = append([]string(nil), binding.RequiredLabels...)
			if !containsString(binding.RequiredLabels, canaryDemandLabel) {
				binding.RequiredLabels = append(binding.RequiredLabels, canaryDemandLabel)
			}
			selected = append(selected, binding)
		}
	}
	if len(selected) != 1 {
		return nil, fmt.Errorf("canary selector %s/%s resolved %d bindings", scope, profile, len(selected))
	}
	return selected, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type sourceSettings struct {
	configURL      string
	clientID       string
	installationID int64
	owner          string
	scaleSet       config.ScaleSet
	cursorKey      int64
}

func sourceSettingsFor(cfg config.Config, binding app.Binding) (sourceSettings, error) {
	if binding.StoreKey <= 0 || binding.ScaleSetID <= 0 || binding.Profile.ID == "" {
		return sourceSettings{}, errors.New("invalid runtime binding")
	}
	if len(cfg.GitHub.Scopes) == 0 {
		for _, scaleSet := range cfg.GitHub.ScaleSets {
			if int64(scaleSet.ID) == binding.ScaleSetID && scaleSet.Profile == string(binding.Profile.ID) {
				return sourceSettings{configURL: cfg.GitHub.ConfigURL, clientID: cfg.GitHub.ClientID,
					installationID: cfg.GitHub.InstallationID, owner: cfg.GitHub.Owner, scaleSet: scaleSet, cursorKey: binding.StoreKey}, nil
			}
		}
		return sourceSettings{}, fmt.Errorf("legacy scale set %d/%s is not configured", binding.ScaleSetID, binding.Profile.ID)
	}
	for _, scope := range cfg.GitHub.Scopes {
		if scope.Name != binding.Scope {
			continue
		}
		installationID := int64(0)
		for _, installation := range cfg.GitHub.Installations {
			if strings.EqualFold(installation.Name, scope.Installation) {
				installationID = installation.InstallationID
				break
			}
		}
		if installationID <= 0 {
			return sourceSettings{}, fmt.Errorf("scope %q installation is unavailable", scope.Name)
		}
		for _, scaleSet := range scope.ScaleSets {
			if int64(scaleSet.ID) == binding.ScaleSetID && scaleSet.Profile == string(binding.Profile.ID) {
				return sourceSettings{configURL: scope.ConfigURL, clientID: cfg.GitHub.App.ClientID,
					installationID: installationID, owner: cfg.GitHub.SessionOwner, scaleSet: scaleSet, cursorKey: binding.StoreKey}, nil
			}
		}
		return sourceSettings{}, fmt.Errorf("scope %q scale set %d/%s is not configured", scope.Name, binding.ScaleSetID, binding.Profile.ID)
	}
	return sourceSettings{}, fmt.Errorf("GitHub scope %q is not configured", binding.Scope)
}

func githubCredential(cfg config.Config) (string, string, string) {
	if len(cfg.GitHub.Scopes) > 0 {
		return cfg.GitHub.App.KeychainService, cfg.GitHub.App.KeychainAccount, cfg.GitHub.App.PrivateKeyFile
	}
	return cfg.GitHub.KeychainService, cfg.GitHub.KeychainAccount, ""
}

func bindingTargets(binding app.Binding, configured []config.Target) []string {
	if len(binding.Targets) > 0 {
		return append([]string(nil), binding.Targets...)
	}
	targets := make([]string, 0, len(configured))
	for _, target := range configured {
		targets = append(targets, target.Slug)
	}
	return targets
}

func lifecycleOperationDeadline(cfg config.Config) time.Duration {
	return cfg.Timeouts.Boot + 4*cfg.Timeouts.Tart + 3*cfg.Timeouts.GitHub
}

func workerConcurrency(mode reconcile.Mode, cfg config.Config) int {
	if mode == reconcile.Canary {
		return 1
	}
	return cfg.Linux.MaxInstances
}

// execReadiness waits for a guest to answer, by asking the node's backend to
// execute a trivial command inside it. The verb is `exec <instance> true` on
// both supported backends, so the probe is typed on the neutral command runner
// and a second backend changes the wiring, not this code.
type execReadiness struct {
	Runner         executor.CommandRunner
	Timeout        time.Duration
	AttemptTimeout time.Duration
	RetryInterval  time.Duration
	After          func(time.Duration) <-chan time.Time
}

func (p execReadiness) Wait(ctx context.Context, instance operations.Instance) error {
	if p.Runner == nil || domain.ValidateInstanceName(instance.ID) != nil || p.Timeout <= 0 || p.AttemptTimeout < 0 || p.RetryInterval < 0 {
		return operations.ErrInvalid
	}
	probeCtx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	attemptTimeout := p.AttemptTimeout
	if attemptTimeout <= 0 || attemptTimeout > p.Timeout {
		attemptTimeout = p.Timeout
	}
	retryInterval := p.RetryInterval
	if retryInterval <= 0 {
		retryInterval = 250 * time.Millisecond
	}
	after := p.After
	if after == nil {
		after = time.After
	}
	for {
		attemptCtx, attemptCancel := context.WithTimeout(probeCtx, attemptTimeout)
		_, err := p.Runner.Run(attemptCtx, "exec", instance.ID, "true")
		attemptCancel()
		if err == nil {
			return nil
		}
		select {
		case <-probeCtx.Done():
			return probeCtx.Err()
		case <-after(retryInterval):
		}
	}
}

// guestProbe is the probe of a node that may run commands in its guests, and nil
// on any other: a node without an execution technology, and a Tart node, where a
// few hundred such commands crash the guest (ADR 0111, issue #478). The inventory
// asks on every tick, and a guest-liveness drain asks once more before it acts.
func guestProbe(guestExec func(config.Config) executor.CommandRunner, cfg config.Config) app.GuestProbe {
	if guestExec == nil {
		return nil
	}
	runner := guestExec(cfg)
	if runner == nil {
		return nil
	}
	return execGuestProbe{Runner: runner, Timeout: cfg.GuestLiveness.ProbeTimeout}
}

// execGuestProbe asks a running guest to execute a trivial command, and
// classifies the three outcomes that matter. It is the same `exec <instance>
// true` verb `execReadiness` polls at boot, on the same neutral command runner.
// Only container nodes wire it: on Tart the verb itself kills the guest (ADR
// 0111).
//
// The classification is the whole safety argument of ADR 0040, and it is
// deliberately made from the probe's OWN deadline rather than from anything the
// backend said. A command that returned before the deadline and failed could not
// reach the guest. A command that ran out of the deadline established nothing: a
// guest running a monorepo build at full tilt is slow, and slow is not dead.
// Reading a backend's error text to tell those apart would put a backend's string
// in a layer that must not know which machine it is on.
type execGuestProbe struct {
	Runner  executor.CommandRunner
	Timeout time.Duration
}

func (p execGuestProbe) Probe(ctx context.Context, instanceID string) domain.GuestLiveness {
	if p.Runner == nil || p.Timeout <= 0 || domain.ValidateInstanceName(instanceID) != nil {
		return domain.GuestLivenessUnknown
	}
	attempt, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	_, err := p.Runner.Run(attempt, "exec", instanceID, "true")
	switch {
	case err == nil:
		return domain.GuestLivenessAlive
	case attempt.Err() != nil:
		// The probe ran out of its own deadline, or the tick was cancelled under
		// it. Either way nothing was established, and an unknown observation never
		// accumulates toward a verdict.
		return domain.GuestLivenessUnknown
	default:
		return domain.GuestLivenessRefused
	}
}

type authorityLease struct {
	store  operations.Store
	lease  operations.Lease
	lock   *filelock.Lock
	now    func() time.Time
	cancel context.CancelFunc
	done   chan struct{}
	// held ends, with the loss as its cause, once this process may no longer act.
	held context.Context
	lose context.CancelCauseFunc
	mu   sync.Mutex
	once sync.Once
}

// authorityLockOwner is the row owner of whoever holds this lock file. Every
// holder of one file shares it on purpose: holding the lock proves the previous
// holder is gone, so its row is taken over at once. A replaced lock file proves
// nothing about the holder of the old one, so it makes another owner. An older
// release's owner ends in "/<pid>"; this one ends in a word, so they never match.
func authorityLockOwner(lock *filelock.Lock) string {
	return fmt.Sprintf("authority-lock/%d/flock", lock.Inode())
}

// startAuthority makes this process the host's only controller (ADR 0106): the
// kernel lock first, which excludes every controller that knows of it, then the
// durable row, which excludes the releases that do not.
func startAuthority(ctx context.Context, store operations.Store, databasePath string,
	now func() time.Time, after func(time.Duration) <-chan time.Time,
) (*authorityLease, error) {
	// The lock file is named after the database, so one database needs one name.
	if strings.HasPrefix(databasePath, ":") || strings.HasPrefix(databasePath, "file:") {
		return nil, fmt.Errorf("authority needs a plain database path, not a SQLite URI: %w", operations.ErrInvalid)
	}
	now, after = clockDefaults(now, after)
	var lock *filelock.Lock
	if err := awaitAuthority(ctx, now, after, func() (err error) {
		lock, err = filelock.TryAcquire(databasePath + authorityLockSuffix)
		if errors.Is(err, filelock.ErrHeld) {
			return operations.ErrLeaseHeld
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("authority lock: %w", err)
	}
	guard, err := startAuthorityLease(ctx, store, authorityLockOwner(lock), now, after)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	guard.lock = lock
	return guard, nil
}

func clockDefaults(now func() time.Time, after func(time.Duration) <-chan time.Time) (func() time.Time, func(time.Duration) <-chan time.Time) {
	if now == nil {
		now = time.Now
	}
	if after == nil {
		after = time.After
	}
	return now, after
}

// awaitAuthority repeats attempt while it reports a live or not yet expired
// holder, until the acquisition window closes. It is patience, never takeover:
// the last "held" is returned unchanged, and any other outcome ends the wait.
func awaitAuthority(ctx context.Context, now func() time.Time, after func(time.Duration) <-chan time.Time, attempt func() error) error {
	deadline := now().Add(authorityLeaseAcquireWindow)
	for {
		err := attempt()
		if !errors.Is(err, operations.ErrLeaseHeld) || !now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-after(authorityLeaseAcquireRetry):
		}
	}
}

// acquireAuthorityLease takes the durable authority row, waiting out one left
// behind by a release from before ADR 0106 that died without releasing it.
//
// It never steals a row from a live older controller: AcquireLease succeeds only
// on an absent row, an expired one, or one written under this same owner, which
// for authorityLockOwner means a predecessor the kernel lock proves gone.
func acquireAuthorityLease(ctx context.Context, store operations.Store, owner string, now func() time.Time, after func(time.Duration) <-chan time.Time) (operations.Lease, error) {
	var lease operations.Lease
	err := awaitAuthority(ctx, now, after, func() (err error) {
		lease, err = store.AcquireLease(ctx, authorityLeaseName, owner, now().UTC(), authorityLeaseTTL)
		return err
	})
	return lease, err
}

func startAuthorityLease(ctx context.Context, store operations.Store, owner string, now func() time.Time, after func(time.Duration) <-chan time.Time) (*authorityLease, error) {
	if store == nil || strings.TrimSpace(owner) == "" {
		return nil, operations.ErrInvalid
	}
	now, after = clockDefaults(now, after)
	acquired, err := acquireAuthorityLease(ctx, store, owner, now, after)
	if err != nil {
		return nil, err
	}
	// Recovery is an act of authority, and either step can outlast the lease.
	if began := now(); began.Before(acquired.ExpiresAt) {
		recovery, cancel := context.WithTimeout(ctx, acquired.ExpiresAt.Sub(began))
		_, err = store.RecoverExpired(recovery, began.UTC())
		cancel()
	}
	if err == nil && !now().Before(acquired.ExpiresAt) {
		err = fmt.Errorf("start outlasted the lease: %w", operations.ErrLeaseLost)
	}
	if err != nil {
		releaseAuthorityRow(store, acquired)
		return nil, err
	}
	// A stop signal cancels ctx while work still drains, so only Close ends renewal.
	leaseCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	guard := &authorityLease{store: store, lease: acquired, now: now, cancel: cancel, done: make(chan struct{})}
	guard.held, guard.lose = context.WithCancelCause(context.WithoutCancel(ctx))
	go guard.renew(leaseCtx, after)
	return guard, nil
}

// renew keeps the durable authority lease alive.
//
// A renewal that merely fails to COMPLETE is not evidence that authority moved.
// The durable row still names this owner until ExpiresAt, and the store is
// reached over one serialized SQLite connection shared with the scheduler's plan
// commit and the operations worker, so a saturated host turns a five-second
// attempt into a timeout while the lease still holds twenty seconds of validity.
// Incident 2026-08-01: three daemon exits inside seventy minutes, each
// "controller authority lost: renew lease: context deadline exceeded", each
// costing a launchd restart plus a successor's wait for the abandoned lease to
// drain — scheduling gaps measured in minutes, caused by a transient I/O blip.
//
// So a transient failure is retried INSIDE the lease's own validity, and the
// guard surrenders the moment it can no longer prove it holds the lease. A fencing
// loss (ErrLeaseLost — another owner or a deleted row) or a malformed request
// (ErrInvalid) is reported immediately and unchanged: those are proof, not a blip.
//
// One attempt's deadline is the lease's own ExpiresAt, not a short fixed budget.
// Incident 2026-10-22 (issue #295, reopened): on a host at load 135–384 the
// daemon still exited with "renew lease: context deadline exceeded". A renewal
// that needs longer than a five-second budget to commit is cut off, each retry
// restarts the same work and is cut off again, and the guard surrenders while its
// row still holds validity — then crash-loops on the same starved host. Cutting a
// slow attempt off early can only discard progress: the lease connection is
// dedicated, so a retry waits behind nothing the abandoned attempt did not.
//
// The invariant, precisely: every renewal attempt is cancelled no later than the
// ExpiresAt of the last lease this guard durably holds, and a failure that leaves
// no time for another attempt is reported as lost at once, so the daemon stops
// acting at that expiry (plus only the latency of cancelling its work — the same
// bound as before this change). A renewal is stamped from the instant the attempt
// began, so its committed expiry is never later than began+TTL, however long the
// commit took. The row alone does not exclude a controller that shares this
// owner; the kernel lock, always taken first, does (ADR 0106).
func (g *authorityLease) renew(ctx context.Context, after func(time.Duration) <-chan time.Time) {
	defer close(g.done)
	delay := nextRenewal(g.now().UTC(), g.lease.ExpiresAt)
	for {
		select {
		case <-ctx.Done():
			return
		case <-after(delay):
		}
		g.mu.Lock()
		lease := g.lease
		g.mu.Unlock()
		began := g.now().UTC()
		budget := lease.ExpiresAt.Sub(began)
		if budget <= 0 {
			g.lose(fmt.Errorf("renew lease: %w", operations.ErrLeaseLost))
			return
		}
		renewCtx, cancel := context.WithTimeout(ctx, budget)
		// The store cannot return from inside a stalled fsync, so the deadline
		// itself ends authority.
		context.AfterFunc(renewCtx, func() {
			if err := renewCtx.Err(); errors.Is(err, context.DeadlineExceeded) {
				g.lose(fmt.Errorf("renew lease: %w", err))
			}
		})
		renewed, err := g.store.RenewLease(renewCtx, lease, began, authorityLeaseTTL)
		cancel()
		if err == nil {
			g.mu.Lock()
			g.lease = renewed
			g.mu.Unlock()
			delay = nextRenewal(g.now().UTC(), renewed.ExpiresAt)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if !operations.TransientRenewFailure(err) || !renewRetryFits(g.now().UTC(), lease.ExpiresAt) {
			g.lose(err)
			return
		}
		delay = authorityLeaseRenewRetry
	}
}

// nextRenewal schedules the next renewal for when the lease's remaining validity
// falls to the ordinary margin (TTL minus the renewal interval). After a prompt
// renewal that is one interval away; after a slow one it is correspondingly
// sooner, so a late success does not leave the next attempt with only seconds of
// validity to work in.
func nextRenewal(now, expiresAt time.Time) time.Duration {
	return max(0, expiresAt.Add(authorityLeaseRenewInterval-authorityLeaseTTL).Sub(now))
}

// renewRetryFits reports whether another grace retry can still complete while
// this lease is provably held. When it cannot, the guard fails closed instead of
// scheduling an attempt that would land after expiry.
func renewRetryFits(now, expiresAt time.Time) bool {
	return now.Add(authorityLeaseRenewRetry).Before(expiresAt)
}

func (g *authorityLease) Close() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		g.cancel()
		<-g.done
		g.mu.Lock()
		lease := g.lease
		g.mu.Unlock()
		releaseAuthorityRow(g.store, lease)
		if g.lock != nil {
			_ = g.lock.Close()
		}
	})
}

// releaseAuthorityRow removes the row, or says that it stayed. A row that is
// already gone, or another controller's, is not one this process left behind.
func releaseAuthorityRow(store operations.Store, lease operations.Lease) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.ReleaseLease(ctx, lease); err != nil && !errors.Is(err, operations.ErrLeaseLost) {
		slog.Warn("authority lease row not released; an older release waits for it to expire",
			"expiresAt", lease.ExpiresAt, "error", err)
	}
}

// keepUntilExit makes Close do nothing. Work that outlived its shutdown may still
// act, so the authority for it ends only when the process does.
func (g *authorityLease) keepUntilExit() {
	if g != nil {
		g.once.Do(func() {
			slog.Warn("authority lease row not released: work outlived the shutdown; an older release waits for it to expire")
		})
	}
}

// heldMutator serves an operator's mutation only while authority is held. The
// admin socket outlives a loss by as long as the sessions take to close.
type heldMutator struct {
	telemetry.Mutator
	held context.Context
}

func (m heldMutator) DischargeDeadLetter(ctx context.Context, request adminapi.DischargeRequest) (adminapi.DischargeResult, error) {
	if m.held.Err() != nil {
		return adminapi.DischargeResult{}, adminapi.Refusal{Code: adminapi.RefusalNotAuthority}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.held, cancel)()
	return m.Mutator.DischargeDeadLetter(ctx, request)
}

type operationRunner struct{ worker operations.Worker }

func (r operationRunner) Work(ctx context.Context) error {
	_, err := r.worker.RunOnce(ctx)
	return err
}

func serverFailure(err error) error {
	if err == nil {
		return errors.New("health server stopped unexpectedly")
	}
	return fmt.Errorf("health server stopped: %w", err)
}

type hostObserver interface {
	ObserveHost(context.Context) domain.Observation[domain.Host]
}

// startupWithdrawalReason reports whether this node is already idle and refused
// by its own host guardrails before any scale-set session is opened (issue
// #555). Returning a non-empty reason starts every binding suspended instead of
// reopening sessions only to attract jobs the node cannot run and withdraw ten
// minutes later. Any unreadable observation fails open (returns "") so a node
// with live work never skips opening the sessions its runners report through.
func startupWithdrawalReason(ctx context.Context, cfg config.Config, inventory app.Inventory, store runtimeStore) string {
	if !cfg.SessionYield.Enabled {
		return ""
	}
	observer, ok := inventory.(hostObserver)
	if !ok {
		return ""
	}
	host := observer.ObserveHost(ctx)
	if !host.Usable() || host.Value.Pressure.AdmissionAllowed || host.Value.Pressure.AdmissionReason == "" {
		return ""
	}
	live, err := store.LiveInstances(ctx)
	if err != nil || len(live) > 0 {
		return ""
	}
	retrying, _, err := store.OperationCounts(ctx)
	if err != nil || retrying > 0 {
		return ""
	}
	return host.Value.Pressure.AdmissionReason
}

type boundIngester struct {
	coordinator app.DemandCoordinator
	binding     app.Binding
	source      app.MessageSource
	health      *telemetry.Health
	observation string
	reporter    *failureReporter
	// yield is the node's own withdrawal. A suspended binding has no session to
	// poll, and polling it anyway would report a session failure this node
	// caused on purpose — which is how a deliberate withdrawal would come to
	// look like the broker outage it is not.
	yield *sessionYieldState
	// ready closes when tick 1 returns or after one scheduler interval, whichever
	// comes first (issue #555). If the tick measured no headroom, poll 1 uses
	// configured capacity. Nil polls immediately.
	ready <-chan struct{}
}

// parkedScaleSetAuditor asks GitHub, on a slow cadence, which scale sets exist
// for this node's scopes and publishes the ones this node does not serve.
//
// It is an ingester because that is the loop shape the daemon already has for a
// paced remote read, and it paces itself for the same reason the REST queue
// ingester does. The cadence is minutes: the condition is a set holding assigned
// jobs with nothing polling it, which lasted 4.5 hours in issue #164 and six
// hours on the studio's withdrawn `linux-1x2` set on 2026-09-13. It costs one
// admin-API listing per scope plus one read per parked set, so a fast cadence
// would spend the rate limit the sessions need and buy nothing (ADR 0054).
//
// It never wakes the scheduler: nothing it learns is this node's demand. A
// parked set is by construction a set this node does not serve.
type parkedScaleSetAuditor struct {
	wake          chan struct{}
	nextRequested time.Time
	config        config.Config
	key           *githubscaleset.PrivateKeySecret
	open          func(githubscaleset.GitHubAppAdminConfig) (scalesetaudit.Client, error)
	version       string
	interval      time.Duration
	health        *telemetry.Health
	now           func() time.Time
	next          time.Time
	// holding is how long each bound set has read "GitHub holds work, no runner
	// registered, no instance here". A reading shorter than the node's boot
	// timeout is an ordinary boot; one longer than it is issue #336.
	holding map[scalesetaudit.Key]time.Time
	// unassigned is each set's unbroken run of readings with no assigned job.
	unassigned map[scalesetaudit.Key][]scalesetaudit.Span
}

func (a *parkedScaleSetAuditor) Ingest(ctx context.Context) error {
	if a == nil || a.open == nil || a.now == nil || a.health == nil || a.interval <= 0 {
		return operations.ErrInvalid
	}
	now := a.now().UTC()
	for now.Before(a.next) {
		timer := time.NewTimer(a.next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-a.wake:
			timer.Stop()
			now = a.now().UTC()
			if now.Before(a.nextRequested) {
				continue
			}
			a.nextRequested = now.Add(max(time.Minute, a.interval/3))
			return a.audit(ctx, now)
		case <-timer.C:
			now = a.now().UTC()
		}
	}
	// Periodic cadence is measured between attempt starts, including failures.
	a.next = now.Add(a.interval)
	return a.audit(ctx, now)
}

// RequestFresh coalesces recovery requests; only Ingest performs network I/O.
func (a *parkedScaleSetAuditor) RequestFresh(context.Context) error {
	select {
	case a.wake <- struct{}{}:
	default:
	}
	return nil
}

func (a *parkedScaleSetAuditor) audit(ctx context.Context, now time.Time) error {
	result, err := scalesetaudit.Run(ctx, scalesetaudit.Request{Config: a.config, Key: a.key, Open: a.open,
		Version: a.version, Now: func() time.Time { return now }, Local: a.local})
	if err != nil {
		// An audit that failed publishes nothing. The last completed audit keeps
		// standing, and a node that has never completed one keeps reading "not
		// audited": inventing an empty parked set here would report "no set is
		// parked" on the evidence of a failed request. Nobody saw what the sets
		// held meanwhile, so no zero has stood through it.
		a.unassigned = nil
		return err
	}
	// The PUBLISHED timestamp is when the audit completed, which is what the
	// status document's `parkedScaleSetsAuditedAt` promises. Publishing the start
	// instant instead would understate the age of a reading by however long
	// GitHub took to produce it -- the one direction that matters, because this
	// field is read to decide whether the audit is current.
	// The clock each bound reading persists against is folded AFTER the audit, so
	// this run is judged against what the previous one saw and a first sighting
	// can never be a finding.
	a.holding = scalesetaudit.Track(a.holding, result, now)
	a.unassigned = scalesetaudit.TrackUnassigned(a.unassigned, result, scalesetaudit.Span{Started: now, Ended: a.now().UTC()})
	// Both halves of one audit are published together, and neither failure hides
	// the other: a node that could publish its parked rows and not its findings
	// would read healthier than it is.
	return errors.Join(a.health.SetStrandedScaleSets(strandedScaleSetMetrics(result)),
		a.health.SetScaleSetAudit(scaleSetMetrics(result, a.unassigned, false), scaleSetMetrics(result, a.unassigned, true), a.now().UTC()))
}

// local is how the audit sees the node it runs on: the instances this node
// holds for the set, how deep its own queue for the set is, and since when the
// current reading has stood. Both counts come from the same tick, which is why
// they are read from one snapshot.
//
// A set the node has published no instance row OR no queue row for is reported
// as UNOBSERVED rather than as zero (contributor rule 4) -- a daemon that has
// not completed a tick knows neither about itself, and reading that silence as
// "no instance, no queued work" would invent the finding.
func (a *parkedScaleSetAuditor) local(scope string, id int) (scalesetaudit.Observation, bool) {
	snapshot := a.health.Snapshot()
	instances, counted := 0, false
	for _, row := range snapshot.ScaleSetInstances {
		if row.Scope == scope && row.ScaleSetID == id {
			instances, counted = row.Count, true
			break
		}
	}
	if !counted {
		// No row for this set means the node did not observe it -- it has not
		// completed a tick, or its inventory was unavailable. That is an absence,
		// not an absent instance, and it makes no finding.
		return scalesetaudit.Observation{}, false
	}
	for _, row := range snapshot.ScopeQueues {
		if row.Scope != scope || int(row.ScaleSetID) != id {
			continue
		}
		// The scope-queue row is per SET for the same reason the instance row is:
		// one profile is bound to several sets on every production node. Count is
		// the depth the node schedules against, so a set with work here is waiting
		// on capacity and can never be a stranding (#336 follow-up, ADR 0056).
		return scalesetaudit.Observation{Instances: instances, Queued: row.Count,
			HoldingSince: a.holding[scalesetaudit.Key{Scope: scope, ID: id}]}, true
	}
	return scalesetaudit.Observation{}, false
}

// scaleSetInstanceMetrics projects the tick's per-set counts, keeping nil as
// nil: the difference between "observed, none" and "not observed" is the whole
// of contributor rule 4 on this path.
func scaleSetInstanceMetrics(rows []app.ScopeInstance) []telemetry.ScaleSetInstanceMetric {
	if len(rows) == 0 {
		return nil
	}
	metrics := make([]telemetry.ScaleSetInstanceMetric, 0, len(rows))
	for _, row := range rows {
		metrics = append(metrics, telemetry.ScaleSetInstanceMetric{Scope: row.Scope,
			ScaleSetID: int(row.ScaleSetID), Profile: string(row.Profile), Count: row.Count})
	}
	return metrics
}

// strandedScaleSetMetrics keeps the bound sets GitHub has stopped delivering
// for. Each row is a verdict and fails the node's ingest-delivery check, so the
// detector's own sentence travels with it rather than being rebuilt downstream.
func strandedScaleSetMetrics(result scalesetaudit.Result) []telemetry.StrandedScaleSetMetric {
	findings := result.Wedged()
	rows := make([]telemetry.StrandedScaleSetMetric, 0, len(findings))
	for _, set := range findings {
		row := telemetry.StrandedScaleSetMetric{Scope: set.Scope, ScaleSetID: set.ID, Name: set.Name,
			Profile: set.Profile, Assigned: set.Assigned, Busy: set.Busy, ObservedAt: set.ObservedAt,
			Reason: set.WedgedReason()}
		if set.HoldingSince != nil {
			row.HoldingSince = *set.HoldingSince
		}
		rows = append(rows, row)
	}
	return rows
}

// scaleSetMetrics retains either the full audit or its parked subset.
func scaleSetMetrics(result scalesetaudit.Result, unassigned map[scalesetaudit.Key][]scalesetaudit.Span, parkedOnly bool) []telemetry.ParkedScaleSetMetric {
	rows := make([]telemetry.ParkedScaleSetMetric, 0, len(result.ScaleSets))
	for _, set := range result.ScaleSets {
		if parkedOnly && set.State != scalesetaudit.Parked {
			continue
		}
		rows = append(rows, telemetry.ParkedScaleSetMetric{Scope: set.Scope, ScaleSetID: set.ID, Name: set.Name, Labels: append([]string(nil), set.Labels...), Assigned: set.Assigned, Busy: set.Busy, Registered: set.Registered, ObservedAt: set.ObservedAt,
			UnassignedSince: scalesetaudit.StoodSince(unassigned[scalesetaudit.Key{Scope: set.Scope, ID: set.ID}])})
	}
	return rows
}

type restQueueIngester struct {
	orphanMode    string
	recovery      *app.OrphanRecovery
	auditInterval time.Duration
	coordinator   app.DemandCoordinator
	bindings      []app.Binding
	observer      queueObserver
	interval      time.Duration
	health        *telemetry.Health
	observation   string
	now           func() time.Time
	previous      *githubscaleset.Snapshot
	next          time.Time
	reporter      *failureReporter
	// help is told which jobs wait at equal sets of other nodes (ADR 0115). Nil in
	// every mode but authority.
	help    *app.Helping
	peerSet func(context.Context, int) (githubscaleset.ScaleSetSummary, error)
}

type queueObserver interface {
	Refresh(context.Context, *githubscaleset.Snapshot) githubscaleset.Observation
}

// runnerLister is the observer's on-demand repository runner listing. An
// observer without one leaves a job only a standalone runner serves uncertain,
// exactly as before issue #498.
type runnerLister interface {
	Runners(context.Context, githubscaleset.Repository) ([]githubscaleset.Runner, error)
}

func (r *restQueueIngester) Ingest(ctx context.Context) error {
	_, err := r.IngestChanged(ctx)
	return err
}

func (r *restQueueIngester) IngestChanged(ctx context.Context) (bool, error) {
	if r == nil || r.observer == nil || r.now == nil || r.interval <= 0 {
		return false, operations.ErrInvalid
	}
	now := r.now().UTC()
	if wait := r.next.Sub(now); wait > 0 {
		// A budget deferral can outlast the observation TTL. It wakes at the
		// ordinary pace and re-records the inventory as stale on the rate limit,
		// so health reads a loop that chose to wait, not one that stopped
		// (issue #449, ADR 0088).
		deferred := wait > r.interval
		timer := time.NewTimer(min(wait, r.interval))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
		}
		if deferred {
			r.record(r.previous != nil, githubscaleset.ReasonRateLimited)
			return false, nil
		}
		now = r.now().UTC()
	}
	observation := r.observer.Refresh(ctx, r.previous)
	r.next = now.Add(r.pace(now, observation))
	if observation.Err != nil {
		reason := restObservationReason(observation)
		r.record(observation.Freshness == githubscaleset.Stale, reason)
		return false, &githubscaleset.SessionFailure{Reason: reason, Cause: observation.Err}
	}
	r.previous = observation.Snapshot
	coordinator := r.coordinator
	coordinator.ForeignSelectors = r.foreignSelectors(now)
	coordinator.AuditedAssignments = r.auditedAssignments(now)
	if lister, ok := r.observer.(runnerLister); ok {
		coordinator.Runners = lister.Runners
	}
	changed, err := coordinator.ReconcileQueuedJobs(ctx, r.bindings, observation.Snapshot)
	if err == nil {
		if observer, ok := r.observer.(interface {
			CompletedRuns(context.Context, []githubscaleset.WorkflowRun) ([]githubscaleset.WorkflowRun, error)
		}); ok {
			retired, completionErr := coordinator.RetireCompletedRuns(ctx, r.bindings, observation.Snapshot, observer.CompletedRuns)
			changed = changed || retired > 0
			// Only lookups that asked for more than the interval re-pace, from
			// when they finished and on the budget they left, never earlier than
			// the refresh already asked for: a slow batch must not eat into a
			// Retry-After, and lookups that pushed the budget into its reserve
			// must defer the next poll. A healthy batch keeps the refresh's own
			// pacing, so a slow poll does not stretch the polling period.
			budget := observation.Budget
			if b, ok := r.observer.(interface{ Budget() githubscaleset.Budget }); ok && b.Budget().Observed {
				budget = b.Budget()
			}
			if completionErr != nil || budget.Scarce() {
				after := r.now().UTC()
				if next := after.Add(r.pace(after, githubscaleset.Observation{Err: completionErr, Budget: budget})); next.After(r.next) {
					r.next = next
				}
			}
			if completionErr != nil {
				if r.reporter != nil {
					r.reporter.reportReconcile(r.observation, app.FailureReasonOf(classifyReconcileFailure(completionErr)), app.ReconcileStageExpiry)
				}
			}
		}
	}
	if err == nil && r.help != nil {
		r.survey(ctx, observation.Snapshot)
	}
	// Diagnose from the complete REST view, before own-share attribution can
	// hide work GitHub assigned nowhere. This adds only local reads.
	if err == nil && r.health != nil && r.observation != "" {
		findings, diagnosisErr := coordinator.UndeliveredJobs(ctx, r.bindings, observation.Snapshot, r.health.Snapshot().QueueSLO)
		if diagnosisErr != nil {
			findings = nil
			if r.reporter != nil && r.reporter.admit("undelivered-diagnosis\x00"+r.observation) {
				r.reporter.logger.Warn("unassigned job diagnosis unavailable", "observation", r.observation)
			}
		}
		if r.recovery == nil && (r.orphanMode == "observe" || r.orphanMode == "act") {
			findings = append(findings, "orphan requeue mode="+r.orphanMode+" (inactive in this daemon)")
		}
		if diagnosisErr == nil && r.recovery != nil {
			coordinator.AuditedAssignments = r.auditedAssignments(r.now())
			r.recovery.AuditMaxAge = 2 * r.interval
			recoveryFindings, recoveryErr := r.recovery.Reconcile(ctx, coordinator, r.bindings, observation.Snapshot, r.health.Snapshot().QueueSLO)
			findings = append(findings, recoveryFindings...)
			if r.reporter != nil && len(recoveryFindings) > 0 && r.reporter.admit("orphan-requeue\x00"+r.observation) {
				for _, finding := range recoveryFindings {
					r.reporter.logger.Info("orphan recovery", "finding", finding)
				}
			}
			if recoveryErr != nil {
				if next := r.now().Add(r.pace(r.now(), githubscaleset.Observation{Err: recoveryErr})); next.After(r.next) {
					r.next = next
				}
				findings = append(findings, "orphan requeue unavailable; inspect recovery history before retrying")
			}
		}
		r.health.SetUndeliveredJobs(r.observation, findings)
	}
	// Classified before recording, so the observation detail and the loop
	// failure reason are always the same closed reason (issue #458).
	err = classifyReconcileFailure(err)
	if r.health != nil && r.observation != "" {
		freshness, detail := telemetry.ObservationFresh, ""
		if err != nil {
			freshness, detail = telemetry.ObservationUnavailable, app.FailureReasonOf(err)
		}
		_ = r.health.RecordObservationDetail(r.observation, freshness, detail)
	}
	if err != nil && r.reporter != nil {
		r.reporter.reportReconcile(r.observation, app.FailureReasonOf(err), app.ReconcileStage(err))
	}
	return changed, err
}

// survey looks for jobs of this scope that wait at other nodes. It reads the whole
// snapshot, before own-share attribution hides them. A failure costs only the help.
func (r *restQueueIngester) survey(ctx context.Context, jobs *githubscaleset.Snapshot) {
	now := r.now().UTC()
	scope := r.bindings[0].Scope
	sets := slices.DeleteFunc(r.auditedAssignments(now), func(set app.ScaleSetAssignment) bool { return set.Scope != scope })
	err := r.help.Survey(ctx, r.coordinator, scope, app.HelpInput{Bindings: r.bindings, Sets: sets, Jobs: jobs,
		Until: now.Add(2 * r.interval), ScaleSet: r.peerSet})
	if err != nil && ctx.Err() == nil && r.reporter != nil {
		r.reporter.report("helping-guest", reasonPeerSurveyFailed)
	}
}

// reasonPeerSurveyFailed says that this node could not find out where jobs wait, or
// could not read some set of another node, and did not help there.
const reasonPeerSurveyFailed = "peer_survey_failed"

// classifyReconcileFailure gives an unclassified reconcile error the same
// closed reason its observation records, so the loop failure line and counter
// name it instead of logging a reasonless failure (issue #458). An error that
// already carries a valid reason, such as a demand commit conflict, keeps it.
func classifyReconcileFailure(err error) error {
	if err == nil {
		return nil
	}
	if app.FailureReasonOf(err) != "" {
		return err
	}
	return &githubscaleset.SessionFailure{Reason: githubscaleset.ReasonQueueReconcileFailed, Cause: err}
}

// record marks the inventory not refreshed: stale over a prior snapshot, or
// unavailable when this process has never taken one.
func (r *restQueueIngester) record(stale bool, reason string) {
	if r.health == nil || r.observation == "" {
		return
	}
	freshness := telemetry.ObservationUnavailable
	if stale {
		freshness = telemetry.ObservationStale
	}
	_ = r.health.RecordObservationDetail(r.observation, freshness, reason)
}

// foreignSelectors reuses the completed audit's scope-qualified names. Neither
// stale metadata nor a failed REST observation is permission to ignore a job.
func (r *restQueueIngester) foreignSelectors(now time.Time) []app.ForeignScaleSetSelector {
	if r.health == nil {
		return nil
	}
	snapshot := r.health.Snapshot()
	fresh := r.auditFreshness(now)
	if !fresh(snapshot.ParkedScaleSetsAuditedAt) {
		return nil
	}
	var selectors []app.ForeignScaleSetSelector
	for _, row := range snapshot.ParkedScaleSets {
		if fresh(row.ObservedAt) {
			selectors = append(selectors, app.ForeignScaleSetSelector{Scope: row.Scope, ID: int64(row.ScaleSetID), Name: row.Name,
				Labels: append([]string(nil), row.Labels...)})
		}
	}
	return selectors
}

func (r *restQueueIngester) auditFreshness(now time.Time) func(time.Time) bool {
	maxAge := 2 * max(r.auditInterval, r.interval)
	return func(at time.Time) bool { return !at.IsZero() && !at.After(now) && now.Sub(at) <= maxAge }
}

func (r *restQueueIngester) auditedAssignments(now time.Time) []app.ScaleSetAssignment {
	if r.health == nil {
		return nil
	}
	snapshot := r.health.Snapshot()
	fresh := r.auditFreshness(now)
	if !fresh(snapshot.ParkedScaleSetsAuditedAt) {
		return nil
	}
	var rows []app.ScaleSetAssignment
	for _, row := range snapshot.AuditedScaleSets {
		rows = append(rows, app.ScaleSetAssignment{Scope: row.Scope, ID: int64(row.ScaleSetID), Name: row.Name, Labels: row.Labels, Assigned: row.Assigned, UnassignedSince: row.UnassignedSince, ObservedAt: row.ObservedAt, Fresh: fresh(row.ObservedAt)})
	}
	return rows
}

// restBudgetDeferralMax bounds how long one refresh may wait for a rate window
// to reset. GitHub's window is an hour, so a longer horizon is a clock defect,
// not a budget.
const restBudgetDeferralMax = time.Hour

// pace returns the delay before the next refresh. The ordinary interval holds
// unless the installation budget is scarce or GitHub has already refused: then
// the refresh waits for the window reset, so the two Mac nodes sharing one
// installation stop spending it by ~:45 of every hour and losing the inventory
// for the rest (issue #377). An elapsed reset, or a limit with no horizon,
// defers nothing: the next poll is the only way to learn the new window.
func (r *restQueueIngester) pace(now time.Time, observation githubscaleset.Observation) time.Duration {
	deferral := time.Duration(0)
	if observation.Budget.Scarce() {
		deferral = observation.Budget.Reset.Sub(now)
	}
	var api *githubscaleset.APIError
	if errors.As(observation.Err, &api) && (api.Kind == githubscaleset.RateLimited || (api.Kind == githubscaleset.Authorization && api.RetryAfter > 0)) {
		deferral = max(deferral, api.RetryAfter)
	}
	return max(r.interval, min(deferral, restBudgetDeferralMax))
}

// restObservationReason reduces a failed REST refresh to the bounded vocabulary.
// A rate limit and a server error already have names the session path uses;
// anything else is the observation failing or ageing out, as before.
func restObservationReason(observation githubscaleset.Observation) string {
	var api *githubscaleset.APIError
	if errors.As(observation.Err, &api) {
		switch api.Kind {
		case githubscaleset.RateLimited:
			return githubscaleset.ReasonRateLimited
		case githubscaleset.Server:
			return githubscaleset.ReasonServerError
		}
	}
	if observation.Freshness == githubscaleset.Stale {
		return githubscaleset.ReasonQueueObservationStale
	}
	return githubscaleset.ReasonQueueObservationFailed
}

func bindingsByScope(bindings []app.Binding) map[string][]app.Binding {
	grouped := make(map[string][]app.Binding)
	for _, binding := range bindings {
		scope := binding.Scope
		if scope == "" {
			scope = legacyScopeName
		}
		grouped[scope] = append(grouped[scope], binding)
	}
	return grouped
}

func repositoriesForBindings(bindings []app.Binding, targets []config.Target) []githubscaleset.Repository {
	seen := map[string]struct{}{}
	var repositories []githubscaleset.Repository
	add := func(slug string) {
		parts := strings.Split(slug, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return
		}
		if _, exists := seen[slug]; exists {
			return
		}
		seen[slug] = struct{}{}
		repositories = append(repositories, githubscaleset.Repository{Owner: parts[0], Name: parts[1]})
	}
	for _, binding := range bindings {
		for _, target := range binding.Targets {
			add(target)
		}
	}
	if len(repositories) == 0 {
		for _, target := range targets {
			add(target.Slug)
		}
	}
	return repositories
}

func (b boundIngester) Ingest(ctx context.Context) error {
	_, err := b.IngestChanged(ctx)
	return err
}

func (b boundIngester) yielded() bool {
	if !b.yield.Yielded() && !sourceSuspended(b.source) {
		return false
	}
	// Stale, not fresh: this node observed nothing. Stale, not unavailable:
	// nothing failed. The detail names the cause so the freshness column is
	// never the only thing an operator has to interpret.
	if b.health != nil && b.observation != "" {
		_ = b.health.RecordObservationDetail(b.observation, telemetry.ObservationStale, telemetry.SessionYieldedObservation)
	}
	return true
}

func (b boundIngester) IngestChanged(ctx context.Context) (bool, error) {
	if b.yielded() {
		return false, nil
	}
	if b.ready != nil {
		select {
		case <-b.ready:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		if b.yielded() {
			return false, nil
		}
	}
	changed, err := b.coordinator.IngestOnceResult(ctx, b.binding, b.source)
	// The detail is closed vocabulary. It explains why one binding's ingestion
	// failed without exposing a token, a JIT configuration, or an upstream
	// response body.
	failure := githubscaleset.DescribeIngestFailure(err)
	detail := failure.Reason
	if githubscaleset.ValidPollCause(failure.Cause) {
		detail += " cause=" + failure.Cause
	}
	if b.health != nil && b.observation != "" {
		freshness := telemetry.ObservationFresh
		if err != nil {
			freshness = telemetry.ObservationUnavailable
		}
		_ = b.health.RecordObservationDetail(b.observation, freshness, detail)
	}
	// The aggregate loop failure names the component and nothing else, so for
	// three days `component=ingest reason=message_poll_failed` was the whole
	// signal that one named scale set had stopped hearing GitHub (issue #165).
	// A binding failure now says which binding.
	if err != nil && ctx.Err() == nil && b.reporter != nil {
		b.reporter.reportBinding(b.binding, failure)
	}
	return changed, err
}

// membershipMode is the mode the membership ladder runs in on this process.
// Only the authority audits, and the audit's verdict is the ladder's only
// evidence, so every other mode runs none -- a watchdog that can never be
// handed evidence is a green no-op, not a safety net.
func membershipMode(mode reconcile.Mode, cfg config.Config) membership.Mode {
	if mode != reconcile.Authority {
		return membership.Off
	}
	return cfg.Membership
}

// bindingCanOffer reports whether a live broker session advertised a free slot
// and the latest scheduler tick still permits the binding to receive work.
func bindingCanOffer(yieldState *sessionYieldState, memberSources map[membership.Key]yieldableSource,
	advertiser *app.ResidualAdvertisement, binding app.Binding) bool {
	if yieldState.Yielded() {
		return false
	}
	source, ok := memberSources[membership.Key{Scope: binding.Scope, ID: int(binding.ScaleSetID)}].(pollCapacitySource)
	if !ok {
		return false
	}
	return advertiser.Offering(binding.StoreKey, source.LastPollCapacity())
}

// sourceSuspended reports a binding whose session was released on purpose --
// by ADR 0063's membership ladder, or in the instant between ADR 0047's
// decision and its publication -- so it is reported as yielded rather than
// polled into a failure this node caused itself.
func sourceSuspended(source app.MessageSource) bool {
	suspendable, ok := source.(interface{ Suspended() bool })
	return ok && suspendable.Suspended()
}

// failureReporter turns app.Service's secret-safe failure callback into a
// rate-limited log line. The callback receives only a static component name by
// design, so nothing an upstream error carries can reach the log. Emitting at
// most one line per component per window keeps a hot failure loop from
// drowning the daemon's stderr while still breaking the historical silence
// that once hid an 18h scheduler outage.
// failureComponents is the closed inventory of what reports failures: the
// control-plane loops app.Service starts, the end of helping guests in the
// scheduler's tick, and the search for jobs to help with in the REST loop. It lives beside their wiring so the metric's label space
// cannot drift from them.
var failureComponents = []string{"helping-guest", "ingest", "operations", "scheduler"}

// failureCounter is the metric half of a reported failure. It is separated from
// the logger because the two have opposite duties: the log is rate limited so a
// hot loop cannot drown stderr, and the counter must not be, or it reproduces
// the undercount that made the 2026-08-02 wedge look like eight incidents
// instead of one continuous one.
type failureCounter interface {
	RecordComponentFailure(component, reason string)
}

type failureReporter struct {
	mu   sync.Mutex
	last map[string]time.Time
	// refusals and emptyExits date what was last said about a hold that outlasts
	// admit's window (ADR 0094).
	refusals   map[string]time.Time
	emptyExits map[string]time.Time
	now        func() time.Time
	window     time.Duration
	logger     *slog.Logger
	counter    failureCounter
}

func newFailureReporter(w io.Writer, now func() time.Time) *failureReporter {
	if now == nil {
		now = time.Now
	}
	return &failureReporter{last: make(map[string]time.Time), now: now, window: time.Minute,
		logger: slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))}
}

func (r *failureReporter) report(component, reason string) {
	// Counted before the rate limit, and outside it: every occurrence is a data
	// point even when only the first of the minute is logged.
	if r.counter != nil {
		r.counter.RecordComponentFailure(component, reason)
	}
	// Rate limiting keys on component and reason together. The reason vocabulary
	// is closed, so cardinality stays bounded while a changed reason — the
	// signal an operator needs — is never suppressed by an older one.
	if !r.admit(component + "\x00" + reason) {
		return
	}
	if reason == "" {
		r.logger.Warn("component loop failure", "component", component)
		return
	}
	r.logger.Warn("component loop failure", "component", component, "reason", reason)
}

// reportBlockedPlan logs a tick that ended without an error and without a plan.
// The loop reports only errors, so this state left a node not ready with nothing
// in its log (issue #160). The reason is the planner's own bounded text.
func (r *failureReporter) reportBlockedPlan(plan scheduler.Plan) {
	if r == nil || !r.admit("plan\x00"+string(plan.Status)+"\x00"+plan.Reason) {
		return
	}
	r.logger.Warn("scheduler plan blocked", "status", plan.Status, "reason", plan.Reason)
}

// reportReconcile names the REST observation and the closed stage behind one
// queue reconcile failure (issue #458). The loop failure line carries only the
// reason, which every reconcile failure shares; the stage is what tells a store
// commit fault from a routing or share-bound fault. Rate limiting keys on the
// observation and stage, both bounded, and the concrete cause is never logged.
func (r *failureReporter) reportReconcile(observation, reason, stage string) {
	if !githubscaleset.ValidFailureReason(reason) {
		return
	}
	if !app.ValidReconcileStage(stage) {
		stage = ""
	}
	if !r.admit("reconcile\x00" + observation + "\x00" + reason + "\x00" + stage) {
		return
	}
	attributes := []any{"observation", observation, "reason", reason}
	if stage != "" {
		attributes = append(attributes, "stage", stage)
	}
	r.logger.Warn("rest queue reconcile failure", attributes...)
}

// reportBinding names the scope, profile, and scale set behind one ingest
// failure. It is rate limited per binding and reason, so a hot loop cannot drown
// stderr while a CHANGED reason on any binding is always emitted, and it does
// not count: the aggregate component counter already counts the same failure,
// and counting it twice would make one incident read as two.
func (r *failureReporter) reportBinding(binding app.Binding, failure githubscaleset.IngestFailure) {
	if !githubscaleset.ValidFailureReason(failure.Reason) {
		return
	}
	// The rate-limit key stays (binding, reason) rather than growing the new
	// fields. A hot loop that alternates status codes must not talk its way past
	// the window that exists to keep it from drowning stderr.
	if !r.admit("binding\x00" + strconv.FormatInt(binding.StoreKey, 10) + "\x00" + failure.Reason) {
		return
	}
	attributes := []any{"scope", binding.Scope, "profile", string(binding.Profile.ID),
		"scaleSet", binding.ScaleSetID, "observation", fmt.Sprintf("github-%d", binding.StoreKey),
		"reason", failure.Reason, "phase", failure.Phase}
	// Absent facts are omitted rather than logged as zeroes. `status=0` reads as
	// a status GitHub sent, and the whole complaint behind issue #292 is a line
	// that looks like information and is not.
	if failure.Status != 0 {
		attributes = append(attributes, "status", failure.Status)
	}
	if failure.RequestID != "" {
		attributes = append(attributes, "requestId", failure.RequestID)
	}
	if failure.RetryAfter > 0 {
		attributes = append(attributes, "retryAfter", failure.RetryAfter.String())
	}
	if failure.Poll != "" {
		attributes = append(attributes, "pollReason", failure.Poll)
	}
	// The transport cause of a failure GitHub never answered (issue #468). It is
	// closed vocabulary; anything else is withheld rather than rendered.
	if githubscaleset.ValidPollCause(failure.Cause) {
		attributes = append(attributes, "cause", failure.Cause)
	}
	for _, conflict := range failure.Conflicts {
		attributes = append(attributes, slog.Any("conflict", conflict))
	}
	r.logger.Warn("binding ingest failure", attributes...)
}

// reportUpdateDrain records that this node started or stopped refusing admission
// to reach the quiescence a pending generation needs. It is deliberately not
// rate-limited: a drain is rare, deliberate, and the only explanation for a node
// that is healthy, idle, and admitting nothing.
func (r *failureReporter) reportUpdateDrain(action, version string, instances int) {
	if r == nil || r.logger == nil {
		return
	}
	if version == "" {
		version = "unknown"
	}
	r.logger.Warn("update drain "+action, "candidate", version, "instances", instances)
}

// reportSessionYield records that this node stopped, or resumed, competing for
// the jobs GitHub binds to its scale sets. It is not a failure and it is not
// rate-limited away: a withdrawal is rare, deliberate, and the single fact that
// explains an otherwise healthy node with an empty queue (#292, #297).
func (r *failureReporter) reportSessionYield(action, reason string, failures int) {
	if r == nil || r.logger == nil {
		return
	}
	if reason == "" {
		reason = "admission refused"
	}
	r.logger.Warn("scale-set sessions "+action, "reason", reason, "unreleased", failures)
}

// reportAdmissionGate records one edge of this node's admission gate (issue
// #436). It is not rate limited: the gate tracker already emits only edges, and
// dropping one would leave a closure without its opening. The reason comes from
// the guardrails' closed vocabulary, never from free text.
//
// A closure also carries the memory the live guests hold beside the host's own
// figures, so a refusal can be read against overcommit (knee-doctor#1352), and
// the memory stall that corroborated it, so a swap refusal shows whether any
// task was waiting on memory (issue #480).
func (r *failureReporter) reportAdmissionGate(edge admissionTransition, result app.TickResult) {
	if r == nil || r.logger == nil {
		return
	}
	held := "openFor"
	if !edge.PreviousAllowed {
		held = "closedFor"
	}
	var attributes []any
	if !edge.Allowed {
		guests, guestMemory := 0, 0
		for _, instance := range result.Instances {
			if instance.ConsumesHostResources() {
				guests++
				guestMemory += instance.Resources.MemoryMB
			}
		}
		pressure := result.Host.Pressure
		attributes = append(attributes, "reason", edge.Reason, "guests", guests, "guestMemoryMiB", guestMemory,
			"hostMemoryMiB", pressure.PhysicalMemoryMB, "availableMemoryMiB", pressure.AvailableMemoryMB,
			"swapUsedMiB", pressure.SwapUsedMB, "memoryStall", memoryStallState(pressure))
	}
	if edge.Previous != "" {
		if !edge.PreviousAllowed {
			attributes = append(attributes, "after", edge.Previous)
		}
		attributes = append(attributes, held, edge.Held.Round(time.Second).String())
	}
	if edge.Allowed {
		r.logger.Warn("admission gate opened", attributes...)
		return
	}
	r.logger.Warn("admission gate closed", attributes...)
}

// memoryStallState renders the stall for a log line: a percentage, or
// "unobserved" on a host that does not report one, never a quiet 0.
func memoryStallState(pressure domain.HostPressure) string {
	if !pressure.MemoryStallObserved {
		return "unobserved"
	}
	return strconv.FormatFloat(pressure.MemoryStallPercent, 'f', -1, 64) + "%"
}

// reportSequenceReset records that a broker restarted its message-id sequence
// and the fleet adopted a new inbox generation. It is not a failure -- the fleet
// recovered by itself, which is the whole point of the contract -- but it is
// durable, rare, and the exact event that once needed three days and hand-written
// SQL, so it is never silent. It is not rate limited: a reset per delivery would
// mean the detection is oscillating, and an operator must see that.
func (r *failureReporter) reportSequenceReset(binding app.Binding, reset operations.DemandSequenceReset) {
	if !reset.Detected {
		return
	}
	r.logger.Warn("broker message sequence restarted", "scope", binding.Scope, "profile", string(binding.Profile.ID),
		"scaleSet", binding.ScaleSetID, "observation", fmt.Sprintf("github-%d", binding.StoreKey),
		"generation", reset.Generation, "retiredMessageId", reset.RetiredMessageID,
		"adoptedMessageId", reset.AdoptedMessageID)
}

// reportOccupancy says out loud that an instance is approaching or has passed
// the ceiling on how long it may hold its vector. It exists because the
// 2026-08-09 leak was found by an owner asking why a release was slow, three
// quarters of an hour after the fleet could first have said so (ADR 0036).
//
// It is rate limited per instance and per state, so a hold that crosses the
// warning fraction and later the budget produces two lines rather than one per
// tick for an hour, while a genuine escalation is never suppressed by the
// warning that preceded it. The lines carry the vector, the duration, the
// ceiling and the job — everything needed to tell a reaped job apart from a
// flake without opening the daemon log a second time.
func (r *failureReporter) reportOccupancy(occupancy []scheduler.Occupancy) {
	for _, hold := range occupancy {
		if !hold.Warned {
			continue
		}
		state := "approaching"
		if hold.OverBudget {
			state = "exceeded"
		}
		if !r.admit("occupancy\x00" + hold.Instance + "\x00" + state) {
			continue
		}
		r.logger.Warn("instance occupancy budget "+state, "instance", hold.Instance,
			"profile", string(hold.Profile), "repo", hold.Repo, "cpu", hold.Resources.CPU,
			"memoryMb", hold.Resources.MemoryMB, "held", hold.Age.Round(time.Second).String(),
			"budget", hold.Budget.Round(time.Second).String(),
			"runId", hold.Demand.RunID, "jobId", hold.Demand.JobID,
			"queuedDemandFits", hold.StarvesQueuedDemand)
	}
}

// reportOccupancyReclaim names a job the fleet is about to end. A reaped job
// fails on GitHub with a lost-communication error, which is indistinguishable
// from a flake unless something says which job was cut and how long it had held
// the host. It is never rate limited: each reclaim is a distinct destructive
// decision, and suppressing the second would hide it.
func (r *failureReporter) reportOccupancyReclaim(operation scheduler.Operation, occupancy []scheduler.Occupancy) {
	if !operation.OccupancyExceeded {
		return
	}
	held, budget := time.Duration(0), time.Duration(0)
	for _, hold := range occupancy {
		if hold.Instance == operation.Instance {
			held, budget = hold.Age, hold.Budget
		}
	}
	r.logger.Warn("instance reclaimed for exceeding its occupancy budget", "instance", operation.Instance,
		"profile", string(operation.Profile), "repo", operation.Demand.Repo,
		"runId", operation.Demand.RunID, "jobId", operation.Demand.JobID, "attempt", operation.Demand.Attempt,
		"held", held.Round(time.Second).String(), "budget", budget.Round(time.Second).String(),
		"outcome", "the job ends as a lost-communication failure on GitHub")
}

// reportGuestSilence says out loud that an instance's guest has stopped
// answering, while it is happening.
//
// It exists because issue #236 produced NO daemon log line at all, eight times.
// The whole class was self-concealing: nothing in the guest could report its own
// kernel panic, nothing in the workflow could run after it, and nothing on the
// host was asking. The line below is the first artifact this fleet has ever
// produced for that condition.
//
// It is rate limited per instance and per state, so a guest that goes quiet and
// is then declared dead produces two lines rather than one per tick, while the
// escalation to a verdict is never suppressed by the warning that preceded it.
func (r *failureReporter) reportGuestSilence(silences []scheduler.GuestSilence) {
	for _, silence := range silences {
		state := "silent"
		if silence.Unresponsive {
			state = "unresponsive"
		}
		if !r.admit("guest\x00" + silence.Instance + "\x00" + state) {
			continue
		}
		r.logger.Warn("instance guest "+state, "instance", silence.Instance,
			"profile", string(silence.Profile), "repo", silence.Repo,
			"cpu", silence.Resources.CPU, "memoryMb", silence.Resources.MemoryMB,
			"refusals", silence.Refusals, "requiredRefusals", silence.RequiredRefusals,
			"silent", silence.Silence.Round(time.Second).String(),
			"window", silence.Window.Round(time.Second).String(),
			"lastAlive", livenessInstant(silence.LastAlive),
			"runId", silence.Demand.RunID, "jobId", silence.Demand.JobID)
	}
}

// reportGuestReclaim names a job the fleet is about to end because the machine
// running it stopped executing. It is never rate limited: each reclaim is a
// distinct destructive decision, and the whole point of this record is that the
// eight it is modelled on produced none.
func (r *failureReporter) reportGuestReclaim(operation scheduler.Operation, silences []scheduler.GuestSilence) {
	if !operation.GuestUnresponsive {
		return
	}
	refusals, silent, lastAlive := 0, time.Duration(0), time.Time{}
	for _, silence := range silences {
		if silence.Instance == operation.Instance {
			refusals, silent, lastAlive = silence.Refusals, silence.Silence, silence.LastAlive
		}
	}
	r.logger.Warn("instance reclaimed because its guest stopped answering", "instance", operation.Instance,
		"profile", string(operation.Profile), "repo", operation.Demand.Repo,
		"runId", operation.Demand.RunID, "jobId", operation.Demand.JobID, "attempt", operation.Demand.Attempt,
		"refusals", refusals, "silent", silent.Round(time.Second).String(),
		"lastAlive", livenessInstant(lastAlive),
		"outcome", "the job ends as a lost-communication failure on GitHub")
}

// reportRecovery names every destructive recovery drain the fleet has just
// planned, and the cause it rests on.
//
// It exists because until issue #246 only two of the six recovery causes said
// anything at all: the occupancy budget and the guest-liveness verdict. A stopped
// recovery, an inactive recovery, a stalled assignment and a lingering runner
// have each been able to destroy a runner in silence since they were written, and
// on 2026-08-17 and 2026-08-18 a stopped recovery was planned two hundred and one
// times across two nights without producing a single line. The whole incident had
// to be reconstructed by re-deriving content-addressed operation identities out of
// the durable ledger, because nothing else recorded which cause had fired.
//
// It is NEVER rate limited. Each of these is a distinct decision to destroy a
// live instance, and a storm of them is precisely the artifact an operator needs
// to see — a suppressed eighty-sixth line is the one that would have named the
// problem.
func (r *failureReporter) reportRecovery(operation scheduler.Operation) {
	if !operation.Recovery {
		return
	}
	cause := "vm powered off"
	switch {
	case operation.ConfirmedInactive:
		cause = "runner confirmed inactive"
	case operation.StalledAssignment:
		cause = "assignment never started"
	case operation.LingeringRunner:
		cause = "runner idle past its deadline"
	case operation.GuestUnresponsive:
		cause = "guest stopped answering"
	case operation.OccupancyExceeded:
		cause = "occupancy budget exceeded"
	case operation.ProvisionStalled:
		cause = "provisioning stalled"
	}
	r.logger.Warn("instance recovery drain planned", "instance", operation.Instance,
		"profile", string(operation.Profile), "cause", cause,
		"repo", operation.Demand.Repo, "runId", operation.Demand.RunID, "jobId", operation.Demand.JobID)
}

// reportDrainAbort names a drain the executor withdrew because fresh evidence at
// the moment of acting disproved the premise it was planned on: the instance,
// the phase that planned it, and the closed-vocabulary evidence that stopped it.
//
// It exists for issue #398. An idle duplicate's stalled-assignment drain aborted
// on its sibling's job and the instance held 4 CPU / 7 GiB for two hours with
// nothing after the plan line to say why. reportRetractedPremise covers only the
// stopped recovery, from the durable trace it leaves on the row; every other
// abort left no trace at all.
//
// It is never rate limited, for reportRecovery's reason: each line is one
// destructive decision withdrawn, and a plan/abort pair that repeats is exactly
// the pattern an operator needs to see. The instance row carries no secret; only
// identity, profile, repository and demand key are written.
func (r *failureReporter) reportDrainAbort(abort lifecycle.DrainAbort) {
	r.logger.Warn("instance drain aborted by fresh evidence", "instance", abort.Instance.ID,
		"profile", string(abort.Instance.Profile), "repo", abort.Instance.Repo,
		"phase", abort.Phase, "evidence", string(abort.Evidence),
		"runId", abort.Instance.Demand.RunID, "jobId", abort.Instance.Demand.JobID,
		"outcome", "the instance returned to running; nothing was deregistered")
}

// reportGuestStop names every guest the fleet powered off: the instance, the
// drain phase that decided it, the stop rung, the memory it held, and the job it
// was spawned for (knee-doctor#1352). A runner that received a shutdown signal
// with no such line was stopped by something other than this fleet.
//
// The job id is the spawning demand's. GitHub may have brokered a different job
// to the runner (ADR 0074), so it identifies the binding, not necessarily the
// job that was interrupted. It is never rate limited: each line is one stop the
// drain issued. The occupancy-budget and guest-unresponsive phases repeat it on
// every deregistration retry, so the first line for an instance is the stop.
// The instance row carries no secret.
func (r *failureReporter) reportGuestStop(stop lifecycle.GuestStop) {
	r.logger.Warn("instance guest stopped", "instance", stop.Instance.ID,
		"profile", string(stop.Instance.Profile), "repo", stop.Instance.Repo,
		"cause", stop.Phase, "rung", stop.Rung, "state", string(stop.Instance.State),
		"memoryMiB", stop.Instance.Resources.MemoryMB,
		"runId", stop.Instance.Demand.RunID, "jobId", stop.Instance.Demand.JobID)
}

// reportReplacement names every container that a retry of its provision replaced, and
// the last failure recorded before that. An empty one means that none was: the controller
// stopped before an attempt ended. It is never rate limited, for reportGuestStop's reason.
func (r *failureReporter) reportReplacement(instance operations.Instance, failure string) {
	cause := "unfinished"
	if failure != "" {
		cause = lifecycle.FailureCode(failure)
	}
	r.logger.Warn("instance container replaced", "instance", instance.ID, "profile", string(instance.Profile),
		"repo", instance.Repo, "cause", cause, "runId", instance.Demand.RunID, "jobId", instance.Demand.JobID)
}

// reportRetractedPremise says out loud that the fleet has contradicted itself
// about an instance: it planned a stopped recovery, and the drain's own re-read
// of the power at the moment of acting sent the instance back to Running.
//
// An abort is the most interesting event in the whole recovery ladder — it is the
// fleet catching itself about to destroy a live runner — and nothing has ever
// recorded one. Two hundred and one of them happened over two nights in silence
// (issue #246). The durable phase left behind on a Running row is that abort, and
// it is what raises the bound the premise must meet before it may act again.
//
// Rate limited per instance, because the condition persists on the row for the
// rest of the instance's life and one line per tick would bury it.
func (r *failureReporter) reportRetractedPremise(instances []domain.Instance) {
	for _, instance := range instances {
		if !instance.PowerRetracted || !instance.Live() {
			continue
		}
		if !r.admit("retracted\x00" + instance.ID) {
			continue
		}
		r.logger.Warn("instance power premise retracted by its own drain", "instance", instance.ID,
			"profile", string(instance.Profile), "repo", instance.Repo,
			"power", string(instance.Power), "stoppedReadings", instance.PowerRun.Refusals,
			"requiredWindow", (domain.PowerCorroboration.Window * domain.PowerRetractedFactor).String(),
			"runId", instance.Demand.RunID, "jobId", instance.Demand.JobID,
			"outcome", "this instance is not reclaimed for a power reading again until it holds for the longer window")
	}
}

// reportUnreadablePower names every live instance whose power the backend could
// not read this tick, and WHICH failure it was.
//
// It exists because the trigger behind two lost nightlies has never been
// identified. Issue #246 tried five reproductions and failed; ADR 0042 could only
// demonstrate the mechanism (`chmod 000` a `config.json`) and had to record the
// cause as unknown. The reason is that `tart`'s `running()` swallows the error
// and answers "not running", so the fleet was never told there had been an error
// at all — the one artifact that would answer the question was discarded at the
// bottom of the stack, every time, for nine minutes a night.
//
// The error class and the latency are both here because the two live hypotheses
// have different shapes: a refused open fails immediately, a starved one takes as
// long as the host is busy. One occurrence with both numbers distinguishes them.
//
// Rate limited per instance and per reason, so a condition that persists for
// minutes produces one line, and a reason that CHANGES — which would itself be
// the finding — produces another.
func (r *failureReporter) reportUnreadablePower(instances []domain.Instance) {
	for _, instance := range instances {
		if !instance.PowerUnreadable.Unreadable() || !instance.Live() {
			continue
		}
		if !r.admit("unreadable\x00" + instance.ID + "\x00" + string(instance.PowerUnreadable.Reason)) {
			continue
		}
		r.logger.Warn("instance power state unreadable", "instance", instance.ID,
			"profile", string(instance.Profile), "repo", instance.Repo, "state", string(instance.State),
			"reason", string(instance.PowerUnreadable.Reason),
			"readLatency", instance.PowerUnreadable.Latency.Round(time.Millisecond).String(),
			"runId", instance.Demand.RunID, "jobId", instance.Demand.JobID,
			"outcome", "nothing is planned on this reading; the instance goes on charging the host")
	}
}

// recordRecoveries says out loud what the fleet has decided to destroy and what
// it has already been wrong about. Both readings come from the tick the plan was
// made on, so the log and the decision can never disagree.
func (e engineTicker) recordRecoveries(result app.TickResult) {
	if e.reporter == nil {
		return
	}
	for _, operation := range result.Plan.Operations {
		e.reporter.reportRecovery(operation)
	}
	e.reporter.reportRetractedPremise(result.Instances)
	e.reporter.reportUnreadablePower(result.Instances)
}

// livenessInstant renders a probe instant, or names its absence. A guest this
// daemon has never seen answer is a different fact from one that answered a
// minute ago, and a zero time rendered as a date is the kind of artifact that
// sends an operator looking at 0001-01-01.
func livenessInstant(at time.Time) string {
	if at.IsZero() {
		return "never observed"
	}
	return at.UTC().Format(time.RFC3339)
}

// admit is the shared rate-limit gate: one line per key per window.
func (r *failureReporter) admit(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if last, ok := r.last[key]; ok && now.Sub(last) < r.window {
		return false
	}
	r.last[key] = now
	return true
}

type engineTicker struct {
	// runnerImages and releases are what recordRunnerImages judges each tick.
	runnerImages      config.Config
	releases          *runnerReleases
	engine            app.Engine
	health            *telemetry.Health
	profiles          []string
	operationCounts   func(context.Context) (int, int, error)
	operationFailures func(context.Context) ([]operations.OperationFailure, error)
	deadLetters       func(context.Context) ([]operations.DeadLetter, error)
	recoverCleanup    func(context.Context, operations.DeadLetter, domain.Instance, bool) error
	// stalledOperations names what is not finishing: the operations still
	// retrying and the instances still held in a cleanup state (ADR 0039).
	stalledOperations func(context.Context, time.Time) ([]operations.StalledOperation, error)
	now               func() time.Time
	// reporter carries the occupancy warning. A nil reporter publishes the metric
	// and says nothing, which is what an observe-mode harness wants.
	reporter *failureReporter
	// membership is ADR 0063's ladder, nil on a node that declared none.
	membership *membershipController
	// yield decides whether this node keeps competing for the jobs GitHub binds
	// to its scale sets. A nil controller never withdraws, which is every mode
	// that owns no sessions.
	yield *sessionYieldController
	// drain decides whether this node refuses admission to reach the quiescence
	// its own pending update needs (ADR 0011 amendment, issue #230).
	drain *updateDrainController
	// advertiser hands each tick's residual envelope to the scale-set sessions
	// (issues #388 and #397). Nil when capacity is not truthful, which advertises
	// the configured value unchanged.
	advertiser *app.ResidualAdvertisement
	// gate dates and logs each admission-gate edge (issue #436). Nil logs
	// nothing and publishes no start time.
	gate *admissionGate
	// releaseFirstPolls is shared with the startup timeout so the first tick
	// releases polling as soon as it returns, including on failure.
	releaseFirstPolls func()
}

// schedulerFailureDetail extracts the bounded reason a classified tick error
// carries. An unclassified error yields no detail rather than free-form text, so
// no store message, token, or JIT payload can reach the API through this path.
func schedulerFailureDetail(err error) string {
	var reason app.FailureReason
	if errors.As(err, &reason) {
		return reason.FailureReason()
	}
	return ""
}

func (e engineTicker) Tick(ctx context.Context) error {
	if e.releaseFirstPolls != nil {
		defer e.releaseFirstPolls()
	}
	result, err := e.engine.Tick(ctx)
	success := err == nil && result.Plan.Status == "ready"
	e.health.RecordTick(success)
	e.advertiser.Observe(result, err)
	freshness := telemetry.ObservationFresh
	// A blocked plan explains itself through the plan reason. An error has no
	// plan at all -- every failing return yields a zero TickResult -- so the
	// detail comes from the error's bounded classification instead, which is what
	// makes the admin API name the same cause the stderr warning does.
	detail := result.Plan.Reason
	if err != nil {
		freshness = telemetry.ObservationUnavailable
		// The planner's own reason is more specific than the failure token, and on
		// the commit path the tick returns a populated result, so it may already be
		// set. Prefer it and fall back to the classification when the planner said
		// nothing -- every early error return yields a zero TickResult.
		if detail == "" {
			detail = schedulerFailureDetail(err)
		}
	} else if !success {
		freshness = telemetry.ObservationStale
	}
	_ = e.health.RecordObservationDetail("scheduler", freshness, detail)
	if err == nil && !success {
		e.reporter.reportBlockedPlan(result.Plan)
	}
	if err == nil {
		e.recordMetrics(result)
		busy, counted := 0, false
		if e.operationCounts != nil {
			retrying, dead, countErr := e.operationCounts(ctx)
			failures, failureErr := e.operationFailureMetrics(ctx)
			letters, durable, letterErr := e.deadLetterMetrics(ctx, result.Instances)
			stalled, stalledErr := e.stalledMetrics(ctx)
			if countErr == nil && failureErr == nil && letterErr == nil && stalledErr == nil {
				letterErr = e.recoverDeadCleanup(ctx, durable, result.Instances, result.HostHealthy)
			}
			if countErr != nil || failureErr != nil || letterErr != nil || stalledErr != nil {
				// Rule 4: an unreadable aggregate degrades the observation. It never
				// publishes an empty failure set, which would read as a healed fleet, and
				// never an empty dead-letter set, which would read as "nothing is parked"
				// and wrongly release the update quiescence gate.
				_ = e.health.RecordObservation("operations", telemetry.ObservationUnavailable)
			} else {
				_ = e.health.SetOperations(retrying, dead)
				_ = e.health.SetOperationFailures(failures)
				_ = e.health.SetDeadLetters(letters)
				_ = e.health.SetStalled(stalled)
				_ = e.health.RecordObservation("operations", telemetry.ObservationFresh)
				busy = retrying
				counted = true
			}
		}
		// Withdrawal is decided on the same tick's facts the scheduler admitted
		// on, and only when the operation aggregate was readable: an unknown
		// number of retrying operations is not proof of an idle node, and Rule 4
		// forbids treating an unreadable count as zero.
		if counted {
			e.applySessionYield(ctx, result, busy)
		}
		e.applyUpdateDrain(result)
	}
	return err
}

// applyUpdateDrain folds this tick into the update-drain policy and publishes
// the result every tick, so a node that has been draining for an hour still says
// so rather than only having said it once.
func (e engineTicker) applyUpdateDrain(result app.TickResult) {
	if e.drain == nil {
		return
	}
	live := 0
	for _, instance := range result.Instances {
		if instance.Live() {
			live++
		}
	}
	e.drain.Observe(result.At, live)
	e.health.SetUpdateDrain(e.drain.Metric())
}

// applySessionYield folds this tick into the yield policy and publishes the
// result. The metric is published every tick, not only on a transition, so a
// node that withdrew an hour ago still says so.
func (e engineTicker) applySessionYield(ctx context.Context, result app.TickResult, busy int) {
	if e.yield == nil {
		return
	}
	live := 0
	for _, instance := range result.Instances {
		if instance.Live() {
			live++
		}
	}
	pressure := result.Host.Pressure
	facts := sessionYieldFacts{At: result.At, AdmissionAllowed: pressure.AdmissionAllowed,
		LiveInstances: live, BusyOperations: busy}
	// The ladder decides before the yield controller reconciles, so an exclusion
	// and the release it asks for land in the same tick.
	if e.membership != nil {
		summary := e.membership.Apply(ctx, e.health.Snapshot(), result.At, e.yield.state.Yielded())
		e.health.SetMembership(e.membership.metric(summary))
	}
	yielded := e.yield.Apply(ctx, facts, pressure.AdmissionReason)
	bindings, withdrawn := e.yield.Bindings()
	e.health.SetSessionYield(telemetry.SessionYieldMetric{Yielded: yielded, Reason: pressure.AdmissionReason,
		Since: e.yield.Since(), Bindings: bindings, Withdrawn: withdrawn})
}

// operationFailureMetrics converts the durable failure aggregate into telemetry
// values. A daemon without the aggregate port simply publishes none.
func (e engineTicker) operationFailureMetrics(ctx context.Context) ([]telemetry.OperationFailure, error) {
	if e.operationFailures == nil {
		return nil, nil
	}
	durable, err := e.operationFailures(ctx)
	if err != nil {
		return nil, err
	}
	failures := make([]telemetry.OperationFailure, 0, len(durable))
	for _, failure := range durable {
		failures = append(failures, telemetry.OperationFailure{Kind: failure.Kind, Code: failure.Code,
			Count: failure.Count, Attempts: failure.Attempts})
	}
	return failures, nil
}

// deadLetterMetrics identifies the parked operations from this tick's own
// inventory. Parked means two things at once, and only this seam can see both:
// the durable side proves no operation for the resource is pending or claimed,
// and the inventory side proves the owning VM is PROVEN IDLE — enumerated by a
// successful Tart read as powered off, or not enumerated at all.
//
// Proof is required rather than merely "not running". An unknown power state is
// never treated as parked, so an instance the fleet cannot see clearly keeps
// deferring release updates, and a resource with no live instance row at all is
// not parked either — there is nothing left for an operator to reclaim, and
// counting it would let the quiescence gate discount capacity that is still real.
// An absent VM is admitted for the same reason a stopped one is, and it is the
// stronger evidence of the two: a generation swap cannot interrupt a guest that
// does not exist. Withholding it would let the wedge ADR 0021 removed return in a
// new shape — a dead letter whose VM is already gone disabling updates forever.
func (e engineTicker) deadLetterMetrics(ctx context.Context, instances []domain.Instance) ([]telemetry.DeadLetter, []operations.DeadLetter, error) {
	if e.deadLetters == nil {
		return nil, nil, nil
	}
	durable, err := e.deadLetters(ctx)
	if err != nil {
		return nil, nil, err
	}
	provenIdle := make(map[string]struct{}, len(instances))
	for _, instance := range instances {
		if instance.Live() && instance.Power.ProvenIdle() {
			provenIdle[instance.ID] = struct{}{}
		}
	}
	letters := make([]telemetry.DeadLetter, 0, len(durable))
	for _, letter := range durable {
		_, idle := provenIdle[letter.ResourceID]
		letters = append(letters, telemetry.DeadLetter{OperationID: letter.OperationID, Kind: letter.Kind,
			Code: letter.Code, ResourceID: letter.ResourceID, Attempts: letter.Attempts,
			Parked: idle && !letter.ResourceProgressing})
	}
	return letters, durable, nil
}

// stalledMetrics converts the durable stall projection into telemetry values. A
// daemon without the port simply publishes none, and an unreadable read degrades
// the operations observation rather than publishing "everything is progressing".
func (e engineTicker) stalledMetrics(ctx context.Context) ([]telemetry.Stalled, error) {
	if e.stalledOperations == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	if e.now != nil {
		now = e.now().UTC()
	}
	durable, err := e.stalledOperations(ctx, now)
	if err != nil {
		return nil, err
	}
	stalled := make([]telemetry.Stalled, 0, len(durable))
	for _, row := range durable {
		stalled = append(stalled, telemetry.Stalled{Operation: row.OperationID, Kind: row.Kind, Code: row.Code,
			Instance: row.Instance, Attempts: row.Attempts, Retrying: row.Retrying,
			DrainState: row.DrainState, Held: row.Held})
	}
	return stalled, nil
}

// queueTierMetrics carries the per-tier breakdown to telemetry. An empty
// breakdown is a fleet that declares no priority tier, and it publishes nothing.
func queueTierMetrics(tiers []app.QueueTier) []telemetry.QueueTierMetrics {
	if len(tiers) == 0 {
		return nil
	}
	rows := make([]telemetry.QueueTierMetrics, 0, len(tiers))
	for _, tier := range tiers {
		rows = append(rows, telemetry.QueueTierMetrics{Tier: tier.Tier, Rank: tier.Rank,
			Count: tier.Count, OldestEnqueuedAt: tier.Oldest})
	}
	return rows
}

func (e engineTicker) recordMetrics(result app.TickResult) {
	queues := make(map[string]struct {
		count  int
		oldest time.Time
	}, len(e.profiles))
	instances := make(map[string]struct{ count, cpu, memory int }, len(e.profiles))
	for _, profile := range e.profiles {
		queues[profile] = struct {
			count  int
			oldest time.Time
		}{}
		instances[profile] = struct{ count, cpu, memory int }{}
	}
	for _, demand := range result.Demands {
		metric := queues[string(demand.Profile)]
		metric.count++
		if metric.oldest.IsZero() || demand.CreatedAt.Before(metric.oldest) {
			metric.oldest = demand.CreatedAt
		}
		queues[string(demand.Profile)] = metric
	}
	for profile, summary := range result.Queues {
		queues[string(profile)] = struct {
			count  int
			oldest time.Time
		}{count: summary.Count, oldest: summary.Oldest}
	}
	// The per-scope breakdown is published as a whole set: a binding removed from
	// configuration must stop being reported, which a partial update cannot say.
	scopeRows := make([]telemetry.ScopeQueueMetrics, 0, len(result.ScopeQueues))
	for _, row := range result.ScopeQueues {
		scopeRows = append(scopeRows, telemetry.ScopeQueueMetrics{Scope: row.Scope,
			Profile: string(row.Profile), ScaleSetID: row.ScaleSetID, Count: row.Count,
			OldestEnqueuedAt: row.Oldest, Tiers: queueTierMetrics(row.Tiers),
			Delivered: row.Delivered, Observed: row.Observed, SharedLabels: row.SharedLabels})
	}
	_ = e.health.SetScopeQueues(scopeRows)
	// The per-set instance count is published the same way and for the same
	// reason: it is the only observation a per-set judgement may use (ADR 0056),
	// and nil says the inventory was not observed rather than that every set is
	// empty.
	_ = e.health.SetScaleSetInstances(scaleSetInstanceMetrics(result.ScopeInstances))
	for _, instance := range result.Instances {
		if !instance.Live() {
			continue
		}
		metric := instances[string(instance.Profile)]
		metric.count++
		metric.cpu += instance.Resources.CPU
		metric.memory += instance.Resources.MemoryMB
		instances[string(instance.Profile)] = metric
	}
	for _, profile := range e.profiles {
		queue := queues[profile]
		_ = e.health.SetQueue(profile, queue.count, queue.oldest)
		instance := instances[profile]
		_ = e.health.SetInstances(profile, instance.count, instance.cpu, instance.memory)
	}
	mode := telemetry.ModeIdle
	switch result.HostMode {
	case domain.HostLinux:
		mode = telemetry.ModeLinux
	case domain.HostMacOS:
		mode = telemetry.ModeMacOS
	case domain.HostMixed:
		mode = telemetry.ModeMixed
	}
	_ = e.health.SetMode(mode)
	e.recordOccupancy(result)
	e.recordGuestLiveness(result)
	e.recordRecoveries(result)
	e.recordReservation(result)
	e.recordEnvelope(result)
	e.recordOverdueExpiry(result)
	e.recordRunnerImages(result)
	e.recordImageSignals(result)
	e.recordEmptyExitBackoffs(result)
	e.recordCompletedDrains(result)
	e.recordHelped(result)
	pressure := result.Host.Pressure
	if edge, changed := e.gate.Observe(result.At, pressure.AdmissionAllowed, pressure.AdmissionReason); changed {
		e.reporter.reportAdmissionGate(edge, result)
	}
	if pressure.AdmissionReason != "" {
		_ = e.health.SetHostPressure(telemetry.HostPressureMetric{AvailableMemoryMiB: pressure.AvailableMemoryMB,
			FreeDiskGiB: pressure.FreeDiskGB, SwapUsedMiB: pressure.SwapUsedMB, SwapTotalMiB: pressure.SwapTotalMB,
			SwapOuts:   pressure.SwapOuts,
			FreeInodes: pressure.FreeInodes, TotalInodes: pressure.TotalInodes,
			DiskMount: pressure.DiskMount, InodeMount: pressure.InodeMount,
			SwapOutRatePerSecond: pressure.SwapOutRatePerSecond, SwapOutRateObserved: pressure.SwapOutRateObserved,
			MemoryStallPercent: pressure.MemoryStallPercent, MemoryStallObserved: pressure.MemoryStallObserved,
			CPUIdlePercent: pressure.CPUIdlePercent, LoadAverage: pressure.LoadAverage,
			AdmissionAllowed: pressure.AdmissionAllowed, AdmissionReason: pressure.AdmissionReason,
			AdmissionSince: e.gate.Since()})
	}
}

// recordOccupancy publishes how long each instance has held its vector and says
// out loud when one is approaching or past its ceiling. Both readings come from
// scheduler.Occupancies — the same pure projection the reap itself is planned
// from — so the metric, the warning, the doctor finding and the drain can never
// disagree about a hold.
func (e engineTicker) recordOccupancy(result app.TickResult) {
	occupancy := scheduler.Occupancies(result.At, e.engine.Config, result.Instances, result.Demands)
	metrics := make([]telemetry.OccupancyMetric, 0, len(occupancy))
	for _, hold := range occupancy {
		metrics = append(metrics, telemetry.OccupancyMetric{Instance: hold.Instance, Profile: string(hold.Profile),
			Repo: hold.Repo, CPU: hold.Resources.CPU, MemoryMiB: hold.Resources.MemoryMB, Age: hold.Age,
			Budget: hold.Budget, Warned: hold.Warned, OverBudget: hold.OverBudget,
			StarvesQueuedDemand: hold.StarvesQueuedDemand, HelpsSet: hold.HelpsSet})
	}
	_ = e.health.SetOccupancy(metrics)
	if e.reporter == nil {
		return
	}
	e.reporter.reportOccupancy(occupancy)
	for _, operation := range result.Plan.Operations {
		e.reporter.reportOccupancyReclaim(operation, occupancy)
	}
}

// recordGuestLiveness publishes every guest that has stopped answering and says
// out loud when one is declared dead. Both readings come from
// scheduler.GuestSilences — the same pure projection the reclaim itself is
// planned from — so the metric, the warning, the doctor finding and the drain
// can never disagree about a silence.
func (e engineTicker) recordGuestLiveness(result app.TickResult) {
	silences := scheduler.GuestSilences(result.At, e.engine.Config, result.Instances)
	metrics := make([]telemetry.GuestSilenceMetric, 0, len(silences))
	for _, silence := range silences {
		metrics = append(metrics, telemetry.GuestSilenceMetric{Instance: silence.Instance,
			Profile: string(silence.Profile), Repo: silence.Repo, CPU: silence.Resources.CPU,
			MemoryMB: silence.Resources.MemoryMB, Refusals: silence.Refusals, Silence: silence.Silence,
			RequiredRefusals: silence.RequiredRefusals, Window: silence.Window,
			Unresponsive: silence.Unresponsive, RunID: silence.Demand.RunID, JobID: silence.Demand.JobID})
	}
	_ = e.health.SetGuestSilences(metrics)
	if e.reporter == nil {
		return
	}
	e.reporter.reportGuestSilence(silences)
	for _, operation := range result.Plan.Operations {
		e.reporter.reportGuestReclaim(operation, silences)
	}
}

// recordReservation publishes the vector the scheduler is holding for its aged
// global-FIFO head, and WHICH of the two axes is holding that head out.
//
// Nothing published this before, and that is why issue #226 ran in production
// unobserved: a reserved head its own repository cap held sterilized the
// residual for the whole runtime of the blocking job, and no artifact named the
// reservation, its repository, or the axis. `grep reservation` over the
// authority log returned nothing, because there was nothing to find. A
// deterministic simulator caught it; the fleet itself could not have.
//
// The axis comes from the plan that decided it rather than being recomputed
// here, so the diagnosis an operator reads is the one the scheduler acted on.
// recordEnvelope publishes the admission capacity the tick computed, alongside
// the reservation row and for the other half of the same question: the axis says
// why a head was refused, and this says what it was refused against (issue #263).
//
// It is taken from the plan rather than recomputed here, exactly as the axis is,
// so the numbers an operator reads are the numbers the scheduler decided on.
func (e engineTicker) recordEnvelope(result app.TickResult) {
	envelope := result.Plan.Envelope
	_ = e.health.SetEnvelope(telemetry.EnvelopeMetric{
		CPU: envelope.Free.CPU, MemoryMiB: envelope.Free.MemoryMB, Slots: envelope.Free.Slots,
		AgedCPU: envelope.AgedFree.CPU, AgedMemoryMiB: envelope.AgedFree.MemoryMB,
		AgedSlots: envelope.AgedFree.Slots,
	})
}

// recordOverdueExpiry says out loud that dead rows were retired. The rows leave
// the queue silently otherwise, and a queue that shrinks without a visible
// cause is its own small mystery -- issue #315 asked for "a named reason and a
// doctor line, not silence", and the named reason is this line plus the row's
// own expired_at. It is not rate-limited: the event fires once per outage
// recovery, not per tick.
func (e engineTicker) recordOverdueExpiry(result app.TickResult) {
	if result.ExpiredOverdue <= 0 || e.reporter == nil || e.reporter.logger == nil {
		return
	}
	e.reporter.logger.Warn("overdue demand expired",
		"count", result.ExpiredOverdue, "reason", "job_start_bound_passed")
}

// recordCompletedDrains names every runner the tick drained from a durable
// JobCompleted the message path never projected (issue #442). Each one is a
// projection the message path lost, so it is said once per runner and never
// rate limited.
func (e engineTicker) recordCompletedDrains(result app.TickResult) {
	if e.reporter == nil || e.reporter.logger == nil {
		return
	}
	for _, instance := range result.CompletedDrains {
		e.reporter.logger.Warn("completed job drain re-derived", "instance", instance,
			"reason", "completion_projection_lost")
	}
}

// recordHelped names the job of another node that the tick started a guest for. No
// queue of this node shows it (ADR 0115).
func (e engineTicker) recordHelped(result app.TickResult) {
	if e.reporter == nil || e.reporter.logger == nil {
		return
	}
	for _, job := range result.Helped {
		e.reporter.logger.Warn("helping another node", "repo", job.Key.Repo, "run", job.Key.RunID,
			"job", job.Key.JobID, "profile", string(job.Profile), "scaleSet", job.HelpsSet)
	}
}

func (e engineTicker) recordReservation(result app.TickResult) {
	reservation := result.Plan.Next.Reservation
	if reservation == nil {
		_ = e.health.SetReservation(nil)
		return
	}
	held := time.Duration(0)
	if !reservation.Since.IsZero() && result.At.After(reservation.Since) {
		held = result.At.Sub(reservation.Since)
	}
	axis := result.Plan.ReservationAxis
	_ = e.health.SetReservation(&telemetry.ReservationMetric{
		Demand: reservation.Demand.String(), Repo: reservation.Demand.Repo,
		Profile: string(reservation.Profile), CPU: reservation.Resources.CPU,
		MemoryMiB: reservation.Resources.MemoryMB, Slots: reservation.Resources.Slots,
		Held: held, Axis: string(axis),
	})
}

// admissionFloors carries the configured host guardrails to telemetry, so the
// admission check can say "58 GiB free, floor 60" rather than "disk reserve".
// The difference is a finding an operator can act on versus a category (#286).
func admissionFloors(cfg config.Config) telemetry.AdmissionFloors {
	return telemetry.AdmissionFloors{
		MinFreeDiskGiB:        cfg.Guards.MinFreeDiskGiB,
		MinFreeInodePercent:   cfg.Guards.MinFreeInodePercent,
		MinAvailableMemoryMiB: cfg.Guards.MinAvailableMemoryMiB,
		MaxSwapUsedMiB:        cfg.Guards.MaxSwapUsedMiB,
		MinFreeSwapMiB:        cfg.Guards.MinFreeSwapMiB,
		MaxLoadAverage:        cfg.Guards.MaxLoadAverage,
		MinCPUIdlePercent:     cfg.Guards.MinCPUIdlePercent,
	}
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now().UTC() }

var _ operations.Store = (*sqlite.Store)(nil)

// Recovery runs on the existing tick, after all observations are coherent.
// Metric readers remain read-only; only the authority wires this callback. Every
// durable dead letter is offered, parked or not: a drain that died at stop with
// its VM still running is not parked, and is exactly what ADR 0081 resumes.
func (e engineTicker) recoverDeadCleanup(ctx context.Context, letters []operations.DeadLetter, instances []domain.Instance, hostHealthy bool) error {
	if e.recoverCleanup == nil {
		return nil
	}
	for _, letter := range letters {
		for _, instance := range instances {
			if instance.ID != letter.ResourceID {
				continue
			}
			if err := e.recoverCleanup(ctx, letter, instance, hostHealthy); err != nil {
				return err
			}
		}
	}
	return nil
}
