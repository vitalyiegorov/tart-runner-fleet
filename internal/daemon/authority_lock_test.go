package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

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
		case err := <-harness.guard.errors:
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

// A crashed controller leaves its long-lived row behind. The successor holds the
// kernel lock, which proves that controller is gone, so it takes over at once.
func TestSuccessorTakesACrashedControllersRowWithoutWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	crashed, err := store.AcquireLease(context.Background(), authorityLeaseName, authorityLockOwner, base, authorityLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return base.Add(time.Second) }
	guard, err := startAuthority(context.Background(), store, path, lockAuthority, now, parked)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	// Should the lock file ever be deleted under a live controller, the row's
	// token still fences the older of the two out at its next renewal.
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
	guard, err := startAuthority(context.Background(), store, path, lockAuthority, func() time.Time { return base }, parked)
	if err != nil {
		t.Fatal(err)
	}
	now, after := steppingClock(base.Add(2 * authorityLeaseTTL))
	if _, err := startAuthority(context.Background(), store, path, lockAuthority, now, after); !errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("second controller err = %v, want ErrLeaseHeld", err)
	}
	guard.Close()
	guard.Close()
	next, err := startAuthority(context.Background(), store, path, lockAuthority, now, parked)
	if err != nil {
		t.Fatalf("authority was not free after a clean close: %v", err)
	}
	next.Close()
}

// An update or a rollback can put a release that reads only the row beside one
// that holds the lock. Neither may act while the other does.
func TestReleasesWithoutTheLockAreExcludedBothWays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	store := openAuthorityStore(t, path)
	base := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	guard, err := startAuthority(context.Background(), store, path, lockAuthority, func() time.Time { return base }, parked)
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
	guard, err = startAuthority(context.Background(), store, path, lockAuthority, now, after)
	if err != nil {
		t.Fatalf("a dead older release was not waited out: %v", err)
	}
	guard.Close()
	if now().Before(base.Add(legacyControllerTTL)) {
		t.Fatalf("took over at %v, before the older release's lease expired", now())
	}
}

func TestAuthorityLockFailuresAreNotAHeldLease(t *testing.T) {
	store := openAuthorityStore(t, filepath.Join(t.TempDir(), "fleet.db"))
	absent := filepath.Join(t.TempDir(), "absent", "fleet.db")
	if _, err := startAuthority(context.Background(), store, absent, lockAuthority, nil, nil); err == nil || errors.Is(err, operations.ErrLeaseHeld) {
		t.Fatalf("unusable lock path err = %v", err)
	}
	// A controller that takes the lock but not the row must not keep the lock.
	path := filepath.Join(t.TempDir(), "fleet.db")
	if _, err := startAuthority(context.Background(), recoverFailStore{Store: store}, path, lockAuthority, nil, nil); err == nil {
		t.Fatal("recovery failure ignored")
	}
	lock, err := lockAuthority(path + authorityLockSuffix)
	if err != nil {
		t.Fatalf("failed start kept the kernel lock: %v", err)
	}
	_ = lock.Close()
}

// The daemon itself, not only its helper, refuses to act without the lock.
func TestRunRefusesAuthorityWhileAnotherProcessHoldsTheLock(t *testing.T) {
	database := filepath.Join(t.TempDir(), "fleet.db")
	lock, err := lockAuthority(database + authorityLockSuffix)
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
