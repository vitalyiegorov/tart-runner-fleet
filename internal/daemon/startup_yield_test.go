package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

type staticHostProbe struct {
	mu       sync.Mutex
	snapshot executor.HostSnapshot
	onCall   func(call int)
	calls    int
}

func (p *staticHostProbe) Snapshot(context.Context) executor.HostSnapshot {
	p.mu.Lock()
	p.calls++
	call := p.calls
	fn := p.onCall
	p.mu.Unlock()
	if fn != nil {
		fn(call)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshot
}

func (p *staticHostProbe) set(snapshot executor.HostSnapshot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshot = snapshot
}

type staticExecutorInventory struct {
	instances []executor.Instance
	onList    func(call int)
	mu        sync.Mutex
	calls     int
}

func (e *staticExecutorInventory) List(context.Context) ([]executor.Instance, error) {
	e.mu.Lock()
	e.calls++
	call := e.calls
	fn := e.onList
	e.mu.Unlock()
	if fn != nil {
		fn(call)
	}
	return append([]executor.Instance(nil), e.instances...), nil
}

type capacityRecordingSource struct {
	fakeSource
	capacity func() int
	polled   chan int
	once     sync.Once
}

func (s *capacityRecordingSource) Handle(ctx context.Context, _ func(context.Context, githubscaleset.Demand) error) error {
	if s.capacity != nil {
		s.once.Do(func() { s.polled <- s.capacity() })
	}
	<-ctx.Done()
	return ctx.Err()
}

func productionInventoryFactory(execInv app.ExecutorInventory, probe executor.HostProbe) func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory {
	return func(store runtimeStore, cfg config.Config, recovery app.RecoveryObserver, drain *updateDrainController, _ *domain.StallHold) app.Inventory {
		return app.ProductionInventory{
			Store:       store,
			Executor:    execInv,
			Host:        probe,
			Recovery:    recovery,
			Capacity:    domain.Resources{CPU: cfg.Linux.Capacity.CPU, MemoryMB: cfg.Linux.Capacity.MemoryMiB, Slots: cfg.Linux.MaxInstances},
			Guards:      executor.Guardrails{MinFreeDiskGB: int64(cfg.Guards.MinFreeDiskGiB), MinAvailableMemoryMB: int64(cfg.Guards.MinAvailableMemoryMiB)},
			UpdateDrain: drain.Draining,
		}
	}
}

func offlineRESTObserver(cfg githubscaleset.ObserverConfig) (queueObserver, error) {
	return githubscaleset.NewObserver(githubscaleset.ObserverConfig{
		BaseURL:      "https://api.test",
		Repositories: cfg.Repositories,
		Tokens:       githubscaleset.TokenSourceFunc(func(context.Context) (string, error) { return "test", nil }),
		HTTP:         runtimeDoerFunc(func(*http.Request) (*http.Response, error) { return runtimeResponse(`{"workflow_runs":[]}`), nil }),
	})
}

func writeYieldConfig(t *testing.T, minFreeDiskGiB int, healthyFor, pollInterval time.Duration) string {
	t.Helper()
	cfg := config.Default()
	cfg.PollInterval = pollInterval
	cfg.Guards.MinFreeDiskGiB = minFreeDiskGiB
	cfg.SessionYield = config.SessionYield{
		Enabled:    true,
		BlockedFor: 10 * time.Minute,
		HealthyFor: healthyFor,
	}
	cfg.GitHub = config.GitHub{
		ConfigURL:             "https://github.com/owner",
		Owner:                 "owner",
		ClientID:              "client",
		InstallationID:        1,
		KeychainService:       "fleet",
		KeychainAccount:       "app",
		CanonicalJobInventory: true,
		ScaleSets: []config.ScaleSet{
			{Profile: "small", ID: 1, MaxCapacity: 4},
			{Profile: "medium", ID: 2, MaxCapacity: 4},
			{Profile: "large", ID: 3, MaxCapacity: 2},
			{Profile: "builder", ID: 4, MaxCapacity: 1},
			{Profile: "maestro", ID: 5, MaxCapacity: 2},
		},
	}
	cfg.Targets = []config.Target{{Type: "repo", Slug: "owner/repo", MaxActive: 4}}
	var buf bytes.Buffer
	if err := config.Encode(&buf, cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Issue #555: a withdrawn idle node whose lease-loss restart runs while disk is
// still below the floor reopened every scale-set session and held them for a
// fresh 10-minute BlockedFor window. Starting withdrawn when already idle and
// refused opens zero sessions until the host recovers for HealthyFor.
func TestRunStartsWithdrawnWhenIdleAndRefusingAdmission(t *testing.T) {
	d := testDependencies(t)
	now := time.Date(2026, 12, 1, 6, 53, 0, 0, time.UTC)
	var mu sync.Mutex
	d.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	diskRefused := executor.HostSnapshot{
		Freshness: executor.Fresh, ObservedAt: now,
		AvailableMemoryMB: 16384, FreeDiskGB: 14, CPUidlePercent: 80, LoadAverage: 1,
		PhysicalCPU: 10, PhysicalMemoryMB: 24576,
	}
	diskHealthy := diskRefused
	diskHealthy.FreeDiskGB = 60

	tickObserved := make(chan struct{})
	var tickOnce sync.Once
	healthyTicks := make(chan struct{}, 16)
	var hostRecovered atomic.Bool
	probe := &staticHostProbe{snapshot: diskRefused}
	execInv := &staticExecutorInventory{
		onList: func(int) {
			tickOnce.Do(func() { close(tickObserved) })
			if hostRecovered.Load() {
				select {
				case healthyTicks <- struct{}{}:
				default:
				}
			}
		},
	}
	d.inventory = productionInventoryFactory(execInv, probe)
	d.newRESTObserver = offlineRESTObserver
	var opens atomic.Int32
	rejoined := make(chan struct{})
	var rejoinOnce sync.Once
	d.newScaleSet = func(_ context.Context, _ githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		if opens.Add(1) == 5 {
			rejoinOnce.Do(func() { close(rejoined) })
		}
		return &fakeSource{}, nil
	}

	configPath := writeYieldConfig(t, 25, 2*time.Minute, time.Second)
	dbPath := filepath.Join(t.TempDir(), "fleet.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{
			Mode:          reconcile.Authority,
			ConfigPath:    configPath,
			DatabasePath:  dbPath,
			HealthAddress: "127.0.0.1:0",
		}, d)
	}()

	select {
	case <-tickObserved:
	case err := <-done:
		t.Fatalf("daemon stopped early: %v", err)
	case <-time.After(hangLimit):
		t.Fatal("timed out waiting for first tick")
	}

	if got := opens.Load(); got != 0 {
		cancel()
		<-done
		t.Fatalf("idle disk-refused node opened %d scale-set sessions on restart, want 0 (issue #555)", got)
	}

	// Recover the host and advance the clock to 1 minute (below HealthyFor=2m):
	// the node must stay withdrawn until the full HealthyFor streak elapses.
	probe.set(diskHealthy)
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	hostRecovered.Store(true)
	for range 2 {
		select {
		case <-healthyTicks:
		case <-time.After(hangLimit):
			cancel()
			<-done
			t.Fatal("timed out waiting for healthy tick")
		}
	}
	if got := opens.Load(); got != 0 {
		cancel()
		<-done
		t.Fatalf("rejoined before HealthyFor elapsed: opened %d sessions", got)
	}

	// Advance past HealthyFor: all 5 sessions must open.
	mu.Lock()
	now = now.Add(3 * time.Minute)
	mu.Unlock()
	select {
	case <-rejoined:
	case err := <-done:
		t.Fatalf("daemon stopped before rejoining: %v", err)
	case <-time.After(hangLimit):
		cancel()
		<-done
		t.Fatalf("recovered node never rejoined after HealthyFor: opened=%d", opens.Load())
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Issue #555 (busy refusing node): a node with live runners must keep its
// sessions open for completion and deregistration (#432), but its first broker
// poll must not race ahead of tick 1 and advertise full MaxCapacity while host
// guardrails refuse admission.
func TestRunHoldsFirstPollUntilTickObservesHostPressure(t *testing.T) {
	d := testDependencies(t)
	now := time.Date(2026, 12, 1, 6, 53, 0, 0, time.UTC)
	d.now = func() time.Time { return now }

	baseOpen := d.openStore
	d.openStore = func(ctx context.Context, path string) (runtimeStore, error) {
		store, err := baseOpen(ctx, path)
		if err != nil {
			return nil, err
		}
		ownership := operations.Ownership{ControllerID: "controller", ResourceID: "demand", OperationID: "op-1"}
		instance := operations.Instance{
			ID: "trf-small-live", Repo: "owner/repo", Platform: domain.PlatformLinux, Profile: "small", Route: "linux-small",
			Resources: domain.Resources{CPU: 1, MemoryMB: 2048, Slots: 1},
			Demand:    domain.DemandKey{Repo: "owner/repo", RunID: 1, JobID: 2, Attempt: 1},
			State:     operations.StateRunning, Ownership: ownership, CreatedAt: now, UpdatedAt: now,
		}
		if _, err := store.ApplyPlan(ctx, operations.Plan{
			ID: "seed-live", ExpectedSchedulerVersion: 0, CreatedAt: now,
			Scheduler: operations.SchedulerState{Version: 1},
			Instances: []operations.InstanceIntent{{ExpectedVersion: -1, Instance: instance}},
		}); err != nil {
			_ = store.Close()
			return nil, err
		}
		return store, nil
	}

	// Hold tick 1's Executor.List (which runs only inside tick 1, never in a
	// startup host pre-check) so any ungated boundIngester deterministically
	// polls before tick 1 populates ResidualAdvertisement.
	allowTick := make(chan struct{})
	tickEntered := make(chan struct{})
	var tickOnce sync.Once
	probe := &staticHostProbe{
		snapshot: executor.HostSnapshot{
			Freshness: executor.Fresh, ObservedAt: now,
			AvailableMemoryMB: 16384, FreeDiskGB: 14, CPUidlePercent: 80, LoadAverage: 1,
			PhysicalCPU: 10, PhysicalMemoryMB: 24576,
		},
	}
	execInv := &staticExecutorInventory{
		instances: []executor.Instance{{Name: "trf-small-live", Power: domain.InstancePowerRunning}},
		onList: func(call int) {
			if call == 1 {
				tickOnce.Do(func() { close(tickEntered) })
				<-allowTick
			}
		},
	}
	d.inventory = productionInventoryFactory(execInv, probe)

	d.newRESTObserver = offlineRESTObserver
	firstPolls := make(chan int, 10)
	d.newScaleSet = func(_ context.Context, cfg githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return &capacityRecordingSource{capacity: cfg.Capacity, polled: firstPolls}, nil
	}

	// The poll interval also releases the first polls when tick 1 hangs. It must
	// not end while this test holds tick 1.
	configPath := writeYieldConfig(t, 25, 2*time.Minute, 2*hangLimit)
	dbPath := filepath.Join(t.TempDir(), "fleet.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{
			Mode:          reconcile.Authority,
			ConfigPath:    configPath,
			DatabasePath:  dbPath,
			HealthAddress: "127.0.0.1:0",
		}, d)
	}()

	select {
	case <-tickEntered:
	case err := <-done:
		t.Fatalf("daemon stopped early: %v", err)
	case <-time.After(hangLimit):
		t.Fatal("timed out waiting for tick 1")
	}

	// While tick 1 is blocked, NO binding may poll and advertise unknown capacity.
	select {
	case advertised := <-firstPolls:
		close(allowTick)
		cancel()
		<-done
		t.Fatalf("first poll raced ahead of tick 1 and advertised capacity %d on a disk-refused busy node (issue #555)", advertised)
	default:
	}

	// Wait briefly only to let any unblocked goroutine run before releasing tick 1;
	// release tick 1 and verify every poll sees the gated headroom.
	close(allowTick)

	for i := range 5 {
		select {
		case advertised := <-firstPolls:
			if advertised > 1 {
				cancel()
				<-done
				t.Fatalf("poll %d advertised capacity %d on a disk-refused busy node (want <= 1, issue #555)", i+1, advertised)
			}
		case err := <-done:
			t.Fatalf("daemon stopped early: %v", err)
		case <-time.After(hangLimit):
			cancel()
			<-done
			t.Fatalf("timed out waiting for poll %d", i+1)
		}
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type firstTickStore struct {
	runtimeStore
	started chan struct{}
	hang    bool
	once    sync.Once
}

func (s *firstTickStore) SchedulerState(ctx context.Context) (operations.SchedulerState, error) {
	fail := false
	s.once.Do(func() { fail = !s.hang; close(s.started) })
	if fail {
		return operations.SchedulerState{}, errors.New("scheduler state unreadable")
	}
	<-ctx.Done() // a later tick must not release the polls for the first one
	return operations.SchedulerState{}, ctx.Err()
}

func TestFirstPollFallsBackWhenFirstTickFailsOrHangs(t *testing.T) {
	for _, mode := range []string{"failed tick", "hung tick"} {
		t.Run(mode, func(t *testing.T) {
			d := testDependencies(t)
			started := make(chan struct{})
			baseOpen := d.openStore
			d.openStore = func(ctx context.Context, path string) (runtimeStore, error) {
				store, err := baseOpen(ctx, path)
				if err != nil {
					return nil, err
				}
				return &firstTickStore{runtimeStore: store, started: started, hang: mode == "hung tick"}, nil
			}
			d.newRESTObserver = offlineRESTObserver
			firstPolls := make(chan int, 5)
			d.newScaleSet = func(_ context.Context, cfg githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
				return &capacityRecordingSource{capacity: func() int { return cfg.Capacity() - cfg.MaxCapacity }, polled: firstPolls}, nil
			}

			pollInterval := 2 * hangLimit // only the failed tick itself can release polls in time
			if mode == "hung tick" {
				pollInterval = time.Second
			}
			configPath := writeYieldConfig(t, 25, 2*time.Minute, pollInterval)
			dbPath := filepath.Join(t.TempDir(), "fleet.db")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: configPath,
					DatabasePath: dbPath, HealthAddress: "127.0.0.1:0"}, d)
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})

			select {
			case <-started:
			case <-time.After(hangLimit):
				t.Fatal("scheduler never attempted tick 1")
			}
			deadline := time.After(min(hangLimit, 10*pollInterval))
			for i := range 5 {
				select {
				case delta := <-firstPolls:
					if delta != 0 {
						t.Fatalf("poll %d advertised configured capacity plus %d", i+1, delta)
					}
				case <-deadline:
					t.Fatalf("poll %d did not proceed with configured capacity", i+1)
				}
			}
		})
	}
}

type stubHostObserverInventory struct {
	runtimeInventory
	host domain.Observation[domain.Host]
}

func (s stubHostObserverInventory) ObserveHost(context.Context) domain.Observation[domain.Host] {
	return s.host
}

type stubStartupStore struct {
	runtimeStore
	live      []operations.Instance
	liveErr   error
	retrying  int
	countsErr error
}

func (s stubStartupStore) LiveInstances(context.Context) ([]operations.Instance, error) {
	return s.live, s.liveErr
}

func (s stubStartupStore) OperationCounts(context.Context) (int, int, error) {
	return s.retrying, 0, s.countsErr
}

func TestStartupWithdrawalReasonGuardsEveryPrecondition(t *testing.T) {
	now := time.Date(2026, 12, 1, 6, 53, 0, 0, time.UTC)
	refusedHost := domain.Fresh(domain.Host{
		Pressure: domain.HostPressure{AdmissionAllowed: false, AdmissionReason: "disk reserve"},
	}, now)
	healthyHost := domain.Fresh(domain.Host{
		Pressure: domain.HostPressure{AdmissionAllowed: true, AdmissionReason: "capacity available"},
	}, now)
	reasonlessHost := domain.Fresh(domain.Host{
		Pressure: domain.HostPressure{AdmissionAllowed: false},
	}, now)
	enabled := config.Config{SessionYield: config.SessionYield{Enabled: true}}
	disabled := config.Config{SessionYield: config.SessionYield{Enabled: false}}
	idleStore := stubStartupStore{}

	for _, tc := range []struct {
		name  string
		cfg   config.Config
		inv   app.Inventory
		store runtimeStore
		want  string
	}{
		{name: "disabled", cfg: disabled, inv: stubHostObserverInventory{host: refusedHost}, store: idleStore},
		{name: "no host observer", cfg: enabled, inv: runtimeInventory{}, store: idleStore},
		{name: "unusable host", cfg: enabled, inv: stubHostObserverInventory{host: domain.Unavailable[domain.Host]("probe failed")}, store: idleStore},
		{name: "healthy host", cfg: enabled, inv: stubHostObserverInventory{host: healthyHost}, store: idleStore},
		{name: "missing reason", cfg: enabled, inv: stubHostObserverInventory{host: reasonlessHost}, store: idleStore},
		{name: "live instances unreadable", cfg: enabled, inv: stubHostObserverInventory{host: refusedHost}, store: stubStartupStore{liveErr: errors.New("db busy")}},
		{name: "live instance present", cfg: enabled, inv: stubHostObserverInventory{host: refusedHost}, store: stubStartupStore{live: []operations.Instance{{ID: "trf-1"}}}},
		{name: "operation counts unreadable", cfg: enabled, inv: stubHostObserverInventory{host: refusedHost}, store: stubStartupStore{countsErr: errors.New("db busy")}},
		{name: "retrying operation present", cfg: enabled, inv: stubHostObserverInventory{host: refusedHost}, store: stubStartupStore{retrying: 1}},
		{name: "idle and refusing", cfg: enabled, inv: stubHostObserverInventory{host: refusedHost}, store: idleStore, want: "disk reserve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := startupWithdrawalReason(context.Background(), tc.cfg, tc.inv, tc.store); got != tc.want {
				t.Fatalf("startupWithdrawalReason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionYieldStartWithdrawn(t *testing.T) {
	start := time.Date(2026, 12, 1, 6, 53, 0, 0, time.UTC)

	var nilState *sessionYieldState
	nilState.StartWithdrawn(start)
	if nilState.Yielded() {
		t.Fatal("nil state reported yielded")
	}

	disabled := newSessionYieldState(sessionYieldPolicy{Enabled: false, BlockedFor: 10 * time.Minute, HealthyFor: 2 * time.Minute})
	disabled.StartWithdrawn(start)
	if disabled.Yielded() {
		t.Fatal("disabled state entered withdrawn posture")
	}

	state := newSessionYieldState(yieldPolicy())
	state.StartWithdrawn(start)
	if !state.Yielded() || !state.since().Equal(start) {
		t.Fatalf("StartWithdrawn yielded=%v since=%v, want true/%v", state.Yielded(), state.since(), start)
	}
	if action := state.Observe(sessionYieldFacts{At: start.Add(time.Minute), AdmissionAllowed: false}); action != sessionYieldNone {
		t.Fatalf("refused tick after StartWithdrawn returned %s, want none", action)
	}
	if action := state.Observe(sessionYieldFacts{At: start.Add(2 * time.Minute), AdmissionAllowed: true}); action != sessionYieldNone {
		t.Fatalf("first healthy tick rejoined immediately: %s", action)
	}
	if action := state.Observe(sessionYieldFacts{At: start.Add(4 * time.Minute), AdmissionAllowed: true}); action != sessionYieldRejoin {
		t.Fatalf("did not rejoin after HealthyFor elapsed: %s", action)
	}
}

func TestSuspendedStartingRecoveringSource(t *testing.T) {
	open := func(context.Context) (scaleSetSource, error) { return &successfulSessionSource{}, nil }
	limiter := make(chan struct{}, 1)

	if _, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{pending: true, suspended: true, open: open, limiter: limiter}); !errors.Is(err, operations.ErrInvalid) {
		t.Fatalf("pending+suspended = %v, want ErrInvalid", err)
	}
	if _, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{source: &successfulSessionSource{}, suspended: true, open: open, limiter: limiter}); !errors.Is(err, operations.ErrInvalid) {
		t.Fatalf("source+suspended = %v, want ErrInvalid", err)
	}

	var opens atomic.Int32
	source, err := newRecoveringScaleSetSource(recoveringScaleSetConfig{
		suspended: true,
		open: func(context.Context) (scaleSetSource, error) {
			opens.Add(1)
			return &successfulSessionSource{}, nil
		},
		limiter: limiter,
	})
	if err != nil {
		t.Fatalf("newRecoveringScaleSetSource(suspended): %v", err)
	}
	if !source.Suspended() || source.pendingOpen() {
		t.Fatalf("suspended=%v pendingOpen=%v, want true/false", source.Suspended(), source.pendingOpen())
	}
	if opens.Load() != 0 {
		t.Fatalf("opened %d sessions while starting suspended", opens.Load())
	}
	if err := source.Resume(context.Background()); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if source.Suspended() || opens.Load() != 1 {
		t.Fatalf("after Resume suspended=%v opens=%d, want false/1", source.Suspended(), opens.Load())
	}
	if err := source.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestBoundIngesterWaitsForReadyAndRechecksYield(t *testing.T) {
	health, err := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{Profiles: []string{"small"}, CriticalObservations: []string{"github-7"}})
	if err != nil {
		t.Fatal(err)
	}

	// Context cancelled while waiting on ready returns context.Canceled without polling.
	source := &stubMessageSource{}
	ready := make(chan struct{})
	ingester := boundIngester{binding: app.Binding{StoreKey: 7}, source: source, health: health,
		observation: "github-7", yield: newSessionYieldState(yieldPolicy()), ready: ready}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ingester.IngestChanged(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled while waiting on ready: err=%v, want context.Canceled", err)
	}
	if source.polled {
		t.Fatal("polled after context cancellation while waiting on ready")
	}

	// If the binding becomes suspended while waiting on ready, closing ready does not poll.
	flipped := &flipSuspendedSource{}
	closedReady := make(chan struct{})
	close(closedReady)
	ingester.source = flipped
	ingester.ready = closedReady
	if changed, err := ingester.IngestChanged(context.Background()); err != nil || changed {
		t.Fatalf("suspended after ready returned changed=%v err=%v, want false/nil", changed, err)
	}
	if flipped.polled {
		t.Fatal("polled after suspending while waiting on ready")
	}
}

type flipSuspendedSource struct {
	stubMessageSource
	calls atomic.Int32
}

func (s *flipSuspendedSource) Suspended() bool { return s.calls.Add(1) > 1 }
