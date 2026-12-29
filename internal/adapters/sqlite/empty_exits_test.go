package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

func seedInstanceRow(t *testing.T, store *Store, id string, state operations.State, updatedAt time.Time, key domain.DemandKey, image string) {
	t.Helper()
	metadata, err := json.Marshal(schedulingMetadata{SchemaVersion: 1, Repo: key.Repo, Demand: key, Image: image})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO instances(id,state,version,drain_phase,ownership,scheduling_metadata,last_error,created_at,updated_at)
		VALUES(?,?,1,0,'{}',?,'',?,?)`, id, state, metadata, updatedAt.UnixNano(), updatedAt.UnixNano()); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyExitsCountsDeletedIncarnationsOnly(t *testing.T) {
	store := overdueStore(t)
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	poisoned := domain.DemandKey{Repo: "o/r", RunID: 41979555666, Attempt: 1, JobID: 5099379140235310121}
	other := domain.DemandKey{Repo: "o/r", RunID: 2, Attempt: 1, JobID: 8}

	seedInstanceRow(t, store, "a", operations.StateDeleted, now.Add(-time.Hour), poisoned, "base@1")
	seedInstanceRow(t, store, "b", operations.StateDeleted, now.Add(-time.Minute), poisoned, "base@1")
	seedInstanceRow(t, store, "c", operations.StateFailed, now, poisoned, "base@1")
	seedInstanceRow(t, store, "d", operations.StateRunning, now, poisoned, "base@1")
	seedInstanceRow(t, store, "e", operations.StateDeleted, now.Add(-72*time.Hour), other, "base@1")
	seedInstanceRow(t, store, "f", operations.StateDeleted, now, poisoned, "base@2")
	seedInstanceRow(t, store, "g", operations.StateDeleted, now, poisoned, "")
	if _, err := store.db.Exec(`INSERT INTO instances(id,state,version,drain_phase,ownership,scheduling_metadata,last_error,created_at,updated_at)
		VALUES('legacy',?,1,0,'{}','{}','',?,?)`, operations.StateDeleted, now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}
	// A guest that helped another node spent no guest of a job here.
	if _, err := store.db.Exec(`INSERT INTO instances(id,state,version,drain_phase,ownership,scheduling_metadata,last_error,created_at,updated_at)
		SELECT 'helper',state,1,0,'{}',json_set(scheduling_metadata,'$.helps_set',12),'',created_at,updated_at FROM instances WHERE id='b'`); err != nil {
		t.Fatal(err)
	}

	exits, err := store.EmptyExits(context.Background(), now.Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(exits) != 3 {
		t.Fatalf("got %+v", exits)
	}
	got := exits[domain.EmptyExitKey{Demand: poisoned, Image: "base@1"}]
	if got.Count != 2 || !got.Last.Equal(now.Add(-time.Minute)) {
		t.Fatalf("got %+v", got)
	}
	if rebuilt := exits[domain.EmptyExitKey{Demand: poisoned, Image: "base@2"}]; rebuilt.Count != 1 {
		t.Fatalf("each generation counts its own: %+v", rebuilt)
	}
	if older := exits[domain.EmptyExitKey{Demand: poisoned}]; older.Count != 1 {
		t.Fatalf("a row older than the field is its own, empty, generation: %+v", older)
	}
}

func TestEmptyExitsReportsARowItCannotReadAndAStoreItCannotQuery(t *testing.T) {
	store := overdueStore(t)
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	// A text ID satisfies the >0 filter (SQLite orders text above numbers) and
	// cannot be scanned, so the malformed row fails the read rather than vanishing.
	if _, err := store.db.Exec(`INSERT INTO instances(id,state,version,drain_phase,ownership,scheduling_metadata,last_error,created_at,updated_at)
		VALUES('bad',?,1,0,'{}','{"demand":{"Repo":"o/r","RunID":1,"Attempt":1,"JobID":"x"}}','',?,?)`,
		operations.StateDeleted, now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EmptyExits(context.Background(), now.Add(-time.Hour)); err == nil {
		t.Fatal("a row that cannot be read must not read as no exits")
	}
	_ = store.Close()
	if _, err := store.EmptyExits(context.Background(), now.Add(-time.Hour)); err == nil {
		t.Fatal("an unreadable store must not read as no exits")
	}
}

// One job named on a row of this generation ends the run of unassigned exits, on this
// generation only.
func TestAnAssignmentOnAGenerationEndsItsUnassignedRun(t *testing.T) {
	ctx := context.Background()
	store := overdueStore(t)
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	queued := domain.DemandKey{Repo: "o/r", RunID: 1, Attempt: 1, JobID: 8}
	seedInstanceRow(t, store, "a", operations.StateDeleted, now.Add(-time.Hour), queued, "base@1")
	seedInstanceRow(t, store, "b", operations.StateDeleted, now.Add(-time.Minute), queued, "base@1")
	seedInstanceRow(t, store, "c", operations.StateDeleted, now.Add(-time.Minute), queued, "base@2")
	seedInstanceRow(t, store, "ran", operations.StateRunning, now.Add(-time.Second), domain.DemandKey{Repo: "o/r", RunID: 2, Attempt: 1, JobID: 9}, "base@1")
	read := func() map[domain.EmptyExitKey]domain.EmptyExits {
		t.Helper()
		exits, err := store.EmptyExits(ctx, now.Add(-2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return exits
	}
	before := read()[domain.EmptyExitKey{Demand: queued, Image: "base@1"}]
	if before.Count != 2 || before.Unassigned != 2 || !before.Assigned.IsZero() {
		t.Fatalf("got %+v", before)
	}

	store.clock = func() time.Time { return now.Add(-30 * time.Minute) }
	started := demandEvent(operations.DemandJobStarted, 9)
	started.RunnerName = "ran"
	if _, err := store.ApplyDemandBatch(ctx, overdueScaleSet, 9, []operations.DemandEvent{started}); err != nil {
		t.Fatal(err)
	}
	after := read()
	if got := after[domain.EmptyExitKey{Demand: queued, Image: "base@1"}]; got.Count != 2 || got.Unassigned != 1 || !got.Assigned.Equal(now.Add(-30*time.Minute)) {
		t.Fatalf("only the exit after the assignment still counts: %+v", got)
	}
	if got := after[domain.EmptyExitKey{Demand: queued, Image: "base@2"}]; got.Unassigned != 1 {
		t.Fatalf("an assignment on another generation clears nothing here: %+v", got)
	}

	unnamed := demandEvent(operations.DemandJobAssigned, 10)
	if _, err := store.ApplyDemandBatch(ctx, overdueScaleSet, 10, []operations.DemandEvent{unnamed}); err != nil {
		t.Fatal(err)
	}
	if got := read()[domain.EmptyExitKey{Demand: queued, Image: "base@1"}]; got.Unassigned != 1 {
		t.Fatalf("a row naming no runner says nothing about a generation: %+v", got)
	}
}

// An operator reaping a Failed instance is clearing up a provisioning failure that
// never reached a runner, and it must not read as that demand's runner exiting empty.
func TestAReapedFailedInstanceIsNotAnEmptyExit(t *testing.T) {
	ctx := context.Background()
	store := overdueStore(t)
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	key := domain.DemandKey{Repo: "o/r", RunID: 1, Attempt: 1, JobID: 8}
	metadata, err := json.Marshal(schedulingMetadata{SchemaVersion: 1, Repo: key.Repo, Demand: key, Image: "base@1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id        string
		state     operations.State
		lastError string
	}{{"failed", operations.StateFailed, "acquire"}, {"stopping", operations.StateStopping, ""}} {
		if _, err := store.db.Exec(`INSERT INTO instances(id,state,version,drain_phase,ownership,scheduling_metadata,last_error,created_at,updated_at)
			VALUES(?,?,1,0,'{}',?,?,?,?)`, row.id, row.state, metadata, row.lastError, now.UnixNano(), now.UnixNano()); err != nil {
			t.Fatal(err)
		}
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.reapInstance(ctx, tx, operations.Instance{ID: row.id, State: row.state, Version: 1}, now.UnixNano()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	exits, err := store.EmptyExits(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := exits[domain.EmptyExitKey{Demand: key, Image: "base@1"}]; got.Count != 1 {
		t.Fatalf("only the instance that reached a runner counts: %+v", got)
	}
}

// The reviewed failure end to end: rows written under a clock an hour ahead, then a
// restart under the corrected clock. The hold may not outlast its bound.
func TestExitsWrittenAheadOfACorrectedClockCannotExtendAHold(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fleet.db")
	corrected := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	ahead, err := Open(ctx, path, WithClock(func() time.Time { return corrected.Add(time.Hour) }))
	if err != nil {
		t.Fatal(err)
	}
	key := domain.DemandKey{Repo: "o/r", RunID: 1, Attempt: 1, JobID: 8}
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		seedInstanceRow(t, ahead, id, operations.StateDeleted, corrected.Add(time.Hour), key, "base@1")
	}
	if err := ahead.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(ctx, path, WithClock(func() time.Time { return corrected }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	exits, err := restarted.EmptyExits(ctx, corrected.Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	spent := exits[domain.EmptyExitKey{Demand: key, Image: "base@1"}]
	if retry := domain.EmptyExitBackoff.RetryAt(spent); domain.EmptyExitBackoff.Holds(spent, corrected) {
		t.Fatalf("a row from the future held the job until %s, an hour past the bound", retry)
	}
}

// A guest worth displaying is one the broker never gave a job.
func TestInstanceTookJobReadsOnlyWhatTheBrokerSaid(t *testing.T) {
	ctx := context.Background()
	store := overdueStore(t)
	took := func(id string) bool {
		t.Helper()
		result, err := store.InstanceTookJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if _, err := store.db.Exec(`INSERT INTO transition_history(instance_id,from_state,to_state,version,created_at)
		VALUES('assigned-only',?,?,1,1),('ran',?,?,2,1)`, operations.StateRegistering, operations.StateAssigned,
		operations.StateAssigned, operations.StateRunning); err != nil {
		t.Fatal(err)
	}
	if took("assigned-only") {
		t.Fatal("provisioning reaches Assigned with no job at all")
	}
	if !took("ran") {
		t.Fatal("an instance that entered Running took a job")
	}
	assigned := demandEvent(operations.DemandJobAssigned, 7)
	assigned.RunnerName = "named"
	if _, err := store.ApplyDemandBatch(ctx, overdueScaleSet, 7, []operations.DemandEvent{assigned}); err != nil {
		t.Fatal(err)
	}
	if !took("named") {
		t.Fatal("GitHub naming the runner on a job's row is a job, whatever the instance row says")
	}
	if took("stranger") {
		t.Fatal("no evidence is no evidence")
	}
	_ = store.Close()
	if _, err := store.InstanceTookJob(ctx, "ran"); err == nil {
		t.Fatal("an unreadable store must not read as no job")
	}
}
