package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/discharge"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
)

// legacyControllerTTL is the lease of every release before ADR 0106. Those
// releases know nothing of the kernel lock and look only at the lease row.
const legacyControllerTTL = 30 * time.Second

// TestAuthoritySurvivesTheOmarchyFsyncStalls replays issue #295 on 2026-12-22:
// other work on the disk held the controller's commits for up to 24 seconds, one
// stall after another, and every renewal in that time came back SQLITE_BUSY. The
// controller was alone on its host, yet it gave its authority up ten times in an
// hour. A hundred seconds of failed renewals must not end a controller.
func TestAuthoritySurvivesTheOmarchyFsyncStalls(t *testing.T) {
	base := time.Date(2026, 12, 22, 16, 38, 42, 0, time.UTC)
	busy := errors.New("database is locked (5) (SQLITE_BUSY)")
	store := &renewalStore{expires: base.Add(authorityLeaseTTL), outcomes: []error{busy, busy, busy, busy, busy, nil}}
	harness := startLeaseGuard(t, store, base)
	harness.nextDelay(t)
	for attempt := 1; attempt <= 6; attempt++ {
		harness.clock.Store(base.Add(time.Duration(attempt) * 20 * time.Second).UnixNano())
		harness.ticks <- time.Time{}
		select {
		case <-harness.guard.held.Done():
			err := context.Cause(harness.guard.held)
			t.Fatalf("authority surrendered %ds into a storage stall: %v", attempt*20, err)
		case <-harness.delays:
		case <-time.After(2 * time.Second):
			t.Fatal("renewal loop neither rescheduled nor surrendered")
		}
	}
	if got := store.renewals(); got != 6 {
		t.Fatalf("renewal attempts = %d, want 6", got)
	}
}

func openAuthorityStore(t *testing.T, path string) runtimeStore {
	t.Helper()
	store, err := testDependencies(t).openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// steppingClock advances by the requested delay whenever the code under test waits.
func steppingClock(base time.Time) (now func() time.Time, after func(time.Duration) <-chan time.Time) {
	var clock atomic.Int64
	clock.Store(base.UnixNano())
	return func() time.Time { return time.Unix(0, clock.Load()).UTC() }, func(delay time.Duration) <-chan time.Time {
		clock.Add(int64(delay))
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		return fired
	}
}

func parked(time.Duration) <-chan time.Time { return make(chan time.Time) }

// One database can be written as many URIs, and each would name another lock
// file. So authority takes only a plain path, and says so.
func TestAuthorityRefusesADatabaseWithoutAPlainPath(t *testing.T) {
	t.Chdir(t.TempDir())
	store := openAuthorityStore(t, filepath.Join(t.TempDir(), "fleet.db"))
	for _, database := range []string{"file:fleet.db", "file:fleet.db?mode=rw", ":memory:"} {
		guard, err := startAuthority(context.Background(), store, database, time.Now, parked)
		if !errors.Is(err, operations.ErrInvalid) {
			guard.Close()
			t.Errorf("%s: err = %v, want ErrInvalid", database, err)
		}
	}
}

// A crashed controller leaves its long-lived row behind. The successor holds the
// kernel lock, which proves that controller is gone, so it takes over at once.
func TestSuccessorTakesACrashedControllersRowWithoutWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	lock, err := filelock.TryAcquire(path + authorityLockSuffix)
	if err != nil {
		t.Fatal(err)
	}
	crashed, err := store.AcquireLease(context.Background(), authorityLeaseName, authorityLockOwner(lock), base, authorityLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
	now := func() time.Time { return base.Add(time.Second) }
	guard, err := startAuthority(context.Background(), store, path, now, parked)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	if _, err := store.RenewLease(context.Background(), crashed, now(), authorityLeaseTTL); !errors.Is(err, operations.ErrLeaseLost) {
		t.Fatalf("superseded row renewed: %v", err)
	}
}

// While one controller lives, a second one of this release is stopped by the
// kernel lock, however stale the row looks.
func TestTheKernelLockExcludesASecondControllerEvenWithAnExpiredRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	guard, err := startAuthority(context.Background(), store, path, func() time.Time { return base }, parked)
	if err != nil {
		t.Fatal(err)
	}
	now, after := steppingClock(base.Add(2 * authorityLeaseTTL))
	if _, err := startAuthority(context.Background(), store, path, now, after); !errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("second controller err = %v, want ErrLeaseHeld", err)
	}
	guard.Close()
	guard.Close()
	next, err := startAuthority(context.Background(), store, path, now, parked)
	if err != nil {
		t.Fatalf("authority was not free after a clean close: %v", err)
	}
	next.Close()
}

// Deleting the lock file under a live controller lets a second one lock a new
// file. The live controller's row names the old file, so it still excludes them.
func TestAReplacedLockFileDoesNotLetASecondControllerIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	guard, err := startAuthority(context.Background(), store, path, func() time.Time { return base }, parked)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	if err := os.Remove(path + authorityLockSuffix); err != nil {
		t.Fatal(err)
	}
	now, after := steppingClock(base)
	if second, err := startAuthority(context.Background(), store, path, now, after); !errors.Is(err, operations.ErrLeaseHeld) {
		second.Close()
		t.Fatalf("second controller err = %v, want ErrLeaseHeld", err)
	}
	if _, err := store.RenewLease(context.Background(), guard.lease, now(), authorityLeaseTTL); err != nil {
		t.Fatalf("the live controller lost its row: %v", err)
	}
}

// Whatever part of the lease acquisition and recovery consumed comes off the
// first renewal's delay, so the row cannot expire before it is first renewed.
func TestASlowStartRenewsSooner(t *testing.T) {
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	store := &renewalStore{expires: base.Add(authorityLeaseTTL - 4*time.Second), outcomes: []error{nil}}
	if delay := startLeaseGuard(t, store, base).nextDelay(t); delay != authorityLeaseRenewInterval-4*time.Second {
		t.Fatalf("first renewal after %s", delay)
	}
}

type stalledRenewalStore struct {
	*renewalStore
	entered chan struct{}
}

func (s stalledRenewalStore) RenewLease(ctx context.Context, _ operations.Lease, _ time.Time, _ time.Duration) (operations.Lease, error) {
	close(s.entered)
	<-ctx.Done()
	return operations.Lease{}, ctx.Err()
}

func TestCloseInterruptsAStalledRenewal(t *testing.T) {
	store := stalledRenewalStore{renewalStore: &renewalStore{expires: time.Now().Add(authorityLeaseTTL)}, entered: make(chan struct{})}
	due := make(chan time.Time, 1)
	due <- time.Time{}
	guard, err := startAuthorityLease(context.Background(), store, "authority", nil, func(time.Duration) <-chan time.Time { return due })
	if err != nil {
		t.Fatal(err)
	}
	<-store.entered
	closed := make(chan struct{})
	go func() { guard.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waited for a stalled renewal")
	}
}

// An update or a rollback can put a release that reads only the row beside one
// that holds the lock. Neither may act while the other does.
func TestReleasesWithoutTheLockAreExcludedBothWays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	guard, err := startAuthority(context.Background(), store, path, func() time.Time { return base }, parked)
	if err != nil {
		t.Fatal(err)
	}
	stalled := base.Add(authorityLeaseTTL - time.Second)
	if _, err := store.AcquireLease(context.Background(), authorityLeaseName, "octo/4242", stalled, legacyControllerTTL); !errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("an older release took over from a live controller: %v", err)
	}
	guard.Close()

	if _, err := store.AcquireLease(context.Background(), authorityLeaseName, "octo/4242", base, legacyControllerTTL); err != nil {
		t.Fatalf("a rollback after a clean stop had to wait: %v", err)
	}
	now, after := steppingClock(base)
	guard, err = startAuthority(context.Background(), store, path, now, after)
	if err != nil {
		t.Fatalf("a dead older release was not waited out: %v", err)
	}
	guard.Close()
	if now().Before(base.Add(legacyControllerTTL)) {
		t.Fatalf("took over at %v, before the older release's lease expired", now())
	}
}

// An older release names its row "<session owner>/<pid>", and the session owner is
// free text. No such name may equal ours, or either side would take over the
// other's live row as if it were its own.
func TestTheRowOwnerIsNeverAnOlderReleasesOwner(t *testing.T) {
	lock, err := filelock.TryAcquire(filepath.Join(t.TempDir(), "fleet.db"+authorityLockSuffix))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	owner := authorityLockOwner(lock)
	if _, err := strconv.Atoi(owner[strings.LastIndex(owner, "/")+1:]); err == nil {
		t.Fatalf("owner %q can be an older release's owner and pid", owner)
	}
}

// slowRecoveryStore spends longer than the whole lease in recovery.
type slowRecoveryStore struct {
	*renewalStore
	recover func()
}

func (s slowRecoveryStore) RecoverExpired(context.Context, time.Time) (int64, error) {
	s.recover()
	return 0, nil
}

// A start that outlasted its own row has proved nothing: an older release may
// already hold the row. It must fail before the daemon serves or acts at all.
func TestAStartSlowerThanItsLeaseIsRefused(t *testing.T) {
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	now, after := steppingClock(base)
	store := slowRecoveryStore{renewalStore: &renewalStore{expires: base.Add(authorityLeaseTTL)},
		recover: func() { after(authorityLeaseTTL) }}
	guard, err := startAuthorityLease(context.Background(), store, "authority", now, parked)
	if !errors.Is(err, operations.ErrLeaseLost) {
		guard.Close()
		t.Fatalf("expired start err = %v, want ErrLeaseLost", err)
	}
}

// Recovery rewrites claimed operations, so it is an act of authority too: a row
// that expired while it was being acquired must not reach it.
func TestAnAcquisitionSlowerThanItsLeaseRecoversNothing(t *testing.T) {
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	recovered := false
	store := slowRecoveryStore{renewalStore: &renewalStore{expires: base}, recover: func() { recovered = true }}
	guard, err := startAuthorityLease(context.Background(), store, "authority", func() time.Time { return base }, parked)
	if !errors.Is(err, operations.ErrLeaseLost) {
		guard.Close()
		t.Fatalf("expired acquisition err = %v, want ErrLeaseLost", err)
	}
	if recovered {
		t.Fatal("operations were recovered under an expired lease")
	}
}

type stalledRecoveryStore struct{ unreleasableStore }

func (stalledRecoveryStore) RecoverExpired(ctx context.Context, _ time.Time) (int64, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(5 * time.Second):
		return 0, nil
	}
}

// Recovery that stalls is cut off when the lease ends, not after. A row the failed
// start could not remove either is logged like any other.
func TestRecoveryEndsWithTheLease(t *testing.T) {
	logged := captureLog(t)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	store := stalledRecoveryStore{unreleasableStore{&renewalStore{expires: base.Add(50 * time.Millisecond)}}}
	guard, err := startAuthorityLease(context.Background(), store, "authority", func() time.Time { return base }, parked)
	if !errors.Is(err, context.DeadlineExceeded) {
		guard.Close()
		t.Fatalf("stalled recovery err = %v, want a deadline", err)
	}
	if !strings.Contains(logged.String(), "authority lease row not released") {
		t.Fatalf("log = %q", logged.String())
	}
}

// A controller that slept past its lease, or whose row was taken, finds out at its
// next renewal, so that must not be far away.
func TestALostRowIsNoticedWithinTenSeconds(t *testing.T) {
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	store := &renewalStore{expires: base.Add(authorityLeaseTTL), outcomes: []error{nil}}
	if delay := startLeaseGuard(t, store, base).nextDelay(t); delay > 10*time.Second {
		t.Fatalf("first renewal after %s", delay)
	}
}

type unanswerableStore struct {
	*renewalStore
	release <-chan struct{}
}

func (s unanswerableStore) RenewLease(context.Context, operations.Lease, time.Time, time.Duration) (operations.Lease, error) {
	<-s.release
	return operations.Lease{}, errors.New("released")
}

// A renewal inside fsync does not return when its deadline passes. Authority ends
// with the row all the same.
func TestAuthorityEndsWithTheLeaseWhileARenewalIsStuck(t *testing.T) {
	release := make(chan struct{})
	due := make(chan time.Time, 1)
	due <- time.Time{}
	store := unanswerableStore{&renewalStore{expires: time.Now().Add(100 * time.Millisecond)}, release}
	guard, err := startAuthorityLease(context.Background(), store, "authority", nil, func(time.Duration) <-chan time.Time { return due })
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	defer close(release)
	select {
	case <-guard.held.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("authority outlived its lease behind a stuck renewal")
	}
}

// The stop signal cancels the daemon's context while its service, sessions and
// servers still drain. Renewal lasts until Close, and is not itself a lost lease.
func TestTheStopSignalDoesNotEndRenewal(t *testing.T) {
	store := stalledRenewalStore{renewalStore: &renewalStore{expires: time.Now().Add(time.Second)}, entered: make(chan struct{})}
	due := make(chan time.Time, 1)
	due <- time.Time{}
	ctx, stop := context.WithCancel(context.Background())
	guard, err := startAuthorityLease(ctx, store, "authority", nil, func(time.Duration) <-chan time.Time { return due })
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	<-store.entered
	stop()
	select {
	case <-guard.held.Done():
		err := context.Cause(guard.held)
		if errors.Is(err, context.Canceled) {
			t.Fatalf("a requested stop was reported as lost authority: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a renewal that could not land was never reported")
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logged
}

type unreleasableStore struct{ *renewalStore }

func (unreleasableStore) ReleaseLease(context.Context, operations.Lease) error {
	return errors.New("database is locked")
}

// A row that could not be removed delays a rollback, so the log says so.
func TestAFailedReleaseIsLogged(t *testing.T) {
	logged := captureLog(t)
	store := unreleasableStore{&renewalStore{expires: time.Now().Add(authorityLeaseTTL)}}
	guard, err := startAuthorityLease(context.Background(), store, "authority", nil, parked)
	if err != nil {
		t.Fatal(err)
	}
	guard.Close()
	if !strings.Contains(logged.String(), "database is locked") {
		t.Fatalf("log = %q", logged.String())
	}
}

func TestAuthorityLockFailuresAreNotAHeldLease(t *testing.T) {
	store := openAuthorityStore(t, filepath.Join(t.TempDir(), "fleet.db"))
	absent := filepath.Join(t.TempDir(), "absent", "fleet.db")
	if _, err := startAuthority(context.Background(), store, absent, nil, nil); err == nil || errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("unusable lock path err = %v", err)
	}
	// A controller that takes the lock but not the row must not keep the lock.
	path := filepath.Join(t.TempDir(), "fleet.db")
	if _, err := startAuthority(context.Background(), recoverFailStore{Store: store}, path, nil, nil); err == nil {
		t.Fatal("recovery failure ignored")
	}
	lock, err := filelock.TryAcquire(path + authorityLockSuffix)
	if err != nil {
		t.Fatalf("failed start kept the kernel lock: %v", err)
	}
	_ = lock.Close()
}

// The daemon itself, not only its helper, refuses to act without the lock.
func TestRunRefusesAuthorityWhileAnotherProcessHoldsTheLock(t *testing.T) {
	database := filepath.Join(t.TempDir(), "fleet.db")
	lock, err := filelock.TryAcquire(database + authorityLockSuffix)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	d := testDependencies(t)
	d.now, d.after = steppingClock(time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC))
	err = runWithDependencies(context.Background(), options{Mode: reconcile.Authority,
		ConfigPath: writeConfig(t, true), DatabasePath: database}, d)
	if !errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("daemon started beside a lock holder: %v", err)
	}
}

// failsWhenToldListener serves nothing and fails once told to.
type failsWhenToldListener struct {
	net.Listener
	fail <-chan struct{}
}

func (l failsWhenToldListener) Accept() (net.Conn, error) {
	<-l.fail
	return nil, errors.New("accept failed")
}

type stuckInventory struct {
	runtimeInventory
	entered chan struct{}
	release chan struct{}
	once    *sync.Once
}

func (i stuckInventory) Observe(ctx context.Context) (domain.Observation[[]domain.Instance], domain.Observation[domain.Host]) {
	i.once.Do(func() { close(i.entered) })
	<-i.release
	return i.runtimeInventory.Observe(ctx)
}

// A service that outlives its shutdown can still act, so the daemon must return
// with the lock held and leave freeing it to the end of the process.
func TestAShutdownThatTimesOutKeepsTheLock(t *testing.T) {
	database := filepath.Join(t.TempDir(), "fleet.db")
	stuck := stuckInventory{entered: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	defer close(stuck.release)
	d := testDependencies(t)
	d.inventory = func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory {
		return stuck
	}
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return &fakeSource{}, nil
	}
	d.listen = func(_, _ string) (net.Listener, error) {
		return failsWhenToldListener{Listener: newFakeListener(), fail: stuck.entered}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
		DatabasePath: database, HealthAddress: "127.0.0.1:0"}, d)
	if err == nil || !strings.Contains(err.Error(), "service shutdown timed out") {
		t.Fatalf("err = %v, want a timed-out shutdown", err)
	}
	if _, err := filelock.TryAcquire(database + authorityLockSuffix); !errors.Is(err, filelock.ErrHeld) {
		t.Fatalf("lock beside a running service: err = %v, want ErrHeld", err)
	}
}

// stuckReaper is a host that never answers, met in the middle of a discharge.
type stuckReaper struct {
	discharge.VM
	entered chan struct{}
	release chan struct{}
}

func (r stuckReaper) Power(context.Context, string) (domain.InstancePower, error) {
	close(r.entered)
	<-r.release
	return domain.InstancePowerUnknown, errors.New("released")
}

// An operator's discharge can delete a VM. One that outlives the admin server's
// shutdown still acts, so the lock must outlive it too.
func TestADischargeThatOutlivesShutdownKeepsTheLock(t *testing.T) {
	database := filepath.Join(t.TempDir(), "fleet.db")
	stuck := stuckReaper{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(stuck.release)
	d := testDependencies(t)
	d.newReaper = func(runtimeStore, config.Config) discharge.VM { return stuck }
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return &fakeSource{}, nil
	}
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.adminListen = func(string) (net.Listener, error) { return admin, nil }
	logged := captureLog(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: database, HealthAddress: "127.0.0.1:0"}, d)
	}()
	go func() { _, _ = postDischarge(admin.Addr()) }()
	select {
	case <-stuck.entered:
	case err := <-done:
		t.Fatalf("daemon ended before the discharge: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the discharge never reached the host")
	}
	stop()
	<-done
	if _, err := filelock.TryAcquire(database + authorityLockSuffix); !errors.Is(err, filelock.ErrHeld) {
		t.Fatalf("lock beside a running discharge: err = %v, want ErrHeld", err)
	}
	if !strings.Contains(logged.String(), "authority lease row not released") {
		t.Fatalf("a row left behind on purpose was not logged: %q", logged.String())
	}
}

var reapRequest = adminapi.DischargeRequest{OperationID: "operation", InstanceID: "instance",
	ReapInstance: true, Confirm: adminapi.DischargeConfirmation, Reason: "test"}

func postDischarge(admin net.Addr) (string, error) {
	body, err := json.Marshal(reapRequest)
	if err != nil {
		return "", err
	}
	response, err := http.Post("http://"+admin.String()+adminapi.DischargePath, "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	return string(answer), err
}

// losingDependencies is an authority node whose lease is lost once lose is closed.
func losingDependencies(t *testing.T, lose <-chan struct{}) dependencies {
	t.Helper()
	d := testDependencies(t)
	open := d.openStore
	d.openStore = func(ctx context.Context, path string) (runtimeStore, error) {
		store, err := open(ctx, path)
		return renewFailRuntimeStore{runtimeStore: store}, err
	}
	d.after = func(time.Duration) <-chan time.Time {
		due := make(chan time.Time)
		go func() { <-lose; close(due) }()
		return due
	}
	return d
}

type slowClosingSource struct {
	*fakeSource
	closing chan<- struct{}
	release <-chan struct{}
}

func (s slowClosingSource) Close(context.Context) error {
	s.closing <- struct{}{}
	<-s.release
	return nil
}

// A daemon that lost its authority still waits for its work to stop, and its admin
// socket answers meanwhile. It must refuse to touch a VM that may be another's.
func TestALostAuthorityRefusesDischarges(t *testing.T) {
	lose, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	d := losingDependencies(t, lose)
	stuck := stuckInventory{entered: make(chan struct{}), release: release, once: &sync.Once{}}
	d.inventory = func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory {
		return stuck
	}
	d.newReaper = func(runtimeStore, config.Config) discharge.VM {
		return stuckReaper{entered: make(chan struct{}, 1), release: release}
	}
	handling, cancelled := make(chan struct{}, 16), make(chan struct{}, 16)
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return reportingSource{fakeSource: &fakeSource{}, handling: handling, cancelled: cancelled}, nil
	}
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.adminListen = func(string) (net.Listener, error) { return admin, nil }
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(context.Background(), options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: filepath.Join(t.TempDir(), "fleet.db"), HealthAddress: "127.0.0.1:0"}, d)
	}()
	<-stuck.entered
	<-handling
	close(lose)
	<-cancelled
	answer, err := postDischarge(admin.Addr())
	if err != nil || !strings.Contains(answer, adminapi.RefusalNotAuthority) {
		t.Errorf("discharge after the loss: %s, %v", answer, err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "controller authority lost") {
		t.Fatalf("err = %v, want lost authority", err)
	}
}

// reportingSource says when the service runs and when it has been told to stop.
type reportingSource struct {
	*fakeSource
	handling, cancelled chan<- struct{}
}

func (s reportingSource) Handle(ctx context.Context, _ func(context.Context, githubscaleset.Demand) error) error {
	s.handling <- struct{}{}
	<-ctx.Done()
	s.cancelled <- struct{}{}
	return ctx.Err()
}

// Closing the sessions can take twenty seconds. No operator may start a discharge
// in a daemon that is already on its way out.
func TestTheAdminServerStopsBeforeTheSessionsClose(t *testing.T) {
	closing, release := make(chan struct{}, 16), make(chan struct{})
	d := testDependencies(t)
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return slowClosingSource{fakeSource: &fakeSource{}, closing: closing, release: release}, nil
	}
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.adminListen = func(string) (net.Listener, error) { return admin, nil }
	ready := make(chan struct{})
	d.inventory = func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory {
		return notifyingInventory{ready: ready, once: &sync.Once{}}
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: filepath.Join(t.TempDir(), "fleet.db"), HealthAddress: "127.0.0.1:0"}, d)
	}()
	<-ready
	stop()
	<-closing
	if answer, err := postDischarge(admin.Addr()); err == nil {
		t.Errorf("a stopping daemon answered a discharge: %s", answer)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type waitingMutator struct{ entered chan struct{} }

func (m waitingMutator) DischargeDeadLetter(ctx context.Context, _ adminapi.DischargeRequest) (adminapi.DischargeResult, error) {
	close(m.entered)
	<-ctx.Done()
	return adminapi.DischargeResult{}, ctx.Err()
}

func TestADischargeInFlightIsCancelledByTheLoss(t *testing.T) {
	held, lose := context.WithCancel(context.Background())
	inner := waitingMutator{entered: make(chan struct{})}
	go func() { <-inner.entered; lose() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := (heldMutator{Mutator: inner, held: held}).DischargeDeadLetter(ctx, reapRequest); !errors.Is(err, context.Canceled) {
		t.Fatalf("discharge under a lost authority ended with %v", err)
	}
}

// Opening every session can take minutes. A loss in that time ends the start.
func TestAnAuthorityLostDuringStartupEndsIt(t *testing.T) {
	lose := make(chan struct{})
	d := losingDependencies(t, lose)
	var opened sync.Once
	d.newScaleSet = func(ctx context.Context, _ githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		opened.Do(func() { close(lose) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := runWithDependencies(ctx, options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
		DatabasePath: filepath.Join(t.TempDir(), "fleet.db"), HealthAddress: "127.0.0.1:0"}, d)
	if err == nil || !strings.Contains(err.Error(), "controller authority lost") || ctx.Err() != nil {
		t.Fatalf("err = %v, want lost authority before the timeout", err)
	}
}

// Work that ignores cancellation must not keep a daemon that lost its authority
// alive, nor may cleanup add its own waits: only the exit ends that work.
func TestALossDoesNotWaitForStuckWork(t *testing.T) {
	database := filepath.Join(t.TempDir(), "fleet.db")
	lose := make(chan struct{})
	stuck := stuckInventory{entered: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	defer close(stuck.release)
	d := losingDependencies(t, lose)
	d.inventory = func(runtimeStore, config.Config, app.RecoveryObserver, *updateDrainController, *domain.StallHold) app.Inventory {
		return stuck
	}
	d.newScaleSet = func(context.Context, githubscaleset.GitHubAppScaleSetConfig) (scaleSetSource, error) {
		return slowClosingSource{fakeSource: &fakeSource{}, closing: make(chan struct{}, 1), release: stuck.release}, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(context.Background(), options{Mode: reconcile.Authority, ConfigPath: writeConfig(t, true),
			DatabasePath: database, HealthAddress: "127.0.0.1:0"}, d)
	}()
	<-stuck.entered
	close(lose)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "controller authority lost") {
			t.Fatalf("err = %v, want lost authority", err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("the daemon waited for work that ignores cancellation")
	}
	if _, err := filelock.TryAcquire(database + authorityLockSuffix); !errors.Is(err, filelock.ErrHeld) {
		t.Fatalf("lock beside running work: err = %v, want ErrHeld", err)
	}
}
