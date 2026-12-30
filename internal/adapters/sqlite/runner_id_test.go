package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

func TestRecordRunnerKeepsTheRowItWasReadFrom(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	created := time.Unix(500, 0).UTC()
	if err := store.CreateInstance(ctx, operations.Instance{ID: "guest", State: operations.StateReachable, Version: 4, CreatedAt: created,
		Ownership: operations.Ownership{ControllerID: "controller", ResourceID: "guest", OperationID: "spawn"}}); err != nil {
		t.Fatal(err)
	}
	read, err := store.Instance(ctx, "guest")
	if err != nil || read.RunnerID != 0 {
		t.Fatalf("new guest = %+v, %v", read, err)
	}
	recorded, err := store.RecordRunner(ctx, read, 41)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.Instance(ctx, "guest")
	if err != nil || stored != recorded || stored.RunnerID != 41 || stored.Version != 4 || !stored.UpdatedAt.Equal(created) {
		t.Fatalf("stored = %+v, %v; recorded = %+v", stored, err, recorded)
	}
	stale := stored
	stale.Version--
	if _, err := store.RecordRunner(ctx, stale, 42); !errors.Is(err, operations.ErrConflict) {
		t.Fatalf("a stale write = %v, want a conflict", err)
	}
	if live, err := store.LiveInstances(ctx); err != nil || len(live) != 1 || live[0].RunnerID != 41 {
		t.Fatalf("live = %+v, %v", live, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordRunner(ctx, stored, 42); err == nil || errors.Is(err, operations.ErrConflict) {
		t.Fatalf("a failed write = %v, want the store's error", err)
	}
}

func TestAReplacedGuestDrainsOnceItsProvisionEnds(t *testing.T) {
	ctx := context.Background()
	store := raceStore(t, operations.StateReachable, "")
	read, err := store.Instance(ctx, "runner-alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceGuest(ctx, read); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Instance(ctx, read.ID)
	if err != nil || stored.State != operations.StateDraining || stored.DrainPhase != operations.DrainPhaseProvisionStalled {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	var waitsFor string
	if err := store.db.QueryRow(`SELECT depends_on FROM operation_dependencies WHERE operation_id='event-drain-runner-alpha'`).Scan(&waitsFor); err != nil || waitsFor != "spawn-101" {
		t.Fatalf("the drain waits for %q, %v", waitsFor, err)
	}
}

// A guest an older release created has no ID; the upgrade must read it as none.
func TestMigrationEighteenAddsTheRunnerIDToExistingGuests(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.CreateInstance(ctx, operations.Instance{ID: "older", State: operations.StateRunning, Version: 6,
		Ownership: operations.Ownership{ControllerID: "controller", ResourceID: "older", OperationID: "spawn"}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`ALTER TABLE instances DROP COLUMN runner_id`, `DELETE FROM schema_migrations WHERE version>=18`} {
		if _, err := store.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if instance, err := store.Instance(ctx, "older"); err != nil || instance.RunnerID != 0 || instance.Version != 6 {
		t.Fatalf("upgraded guest = %+v, %v", instance, err)
	}
}
