package routerstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func legacyFencePair(t *testing.T) (*SQLiteStore, *SQLiteStore) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	a, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenPath(path)
	if err != nil {
		_ = a.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return a, b
}

func TestLegacyFenceAuthorityAndBestEffortBatch(t *testing.T) {
	s, _ := legacyFencePair(t)
	item := Item{ID: "fixture", From: "a", To: "b", Status: StatusOpen, Instructions: "body"}
	if _, err := s.backfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("unknown import: %v", err)
	}
	if err := s.PromoteLegacyStoreAuthority(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("unknown promotion: %v", err)
	}
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(legacyAuthorityKey, legacyFiles); err == nil {
		t.Fatal("generic state write accepted")
	}
	if _, err := s.CompareAndSwapState(legacyAuthorityKey, legacyFiles, true, legacyFiles); err == nil {
		t.Fatal("generic state CAS accepted")
	}
	if rep, err := s.backfillLegacyGuarded([]Item{item}); err != nil || rep.Inserted != 1 {
		t.Fatalf("initial: %+v %v", rep, err)
	}
	item.Status, item.Closed, item.Result = StatusClosed, "closed-at", "file result"
	if rep, err := s.backfillLegacyGuarded([]Item{item}); err != nil || rep.Updated != 1 {
		t.Fatalf("file close: %+v %v", rep, err)
	}
	got, err := s.Get(item.ID)
	if err != nil || got.Status != StatusClosed || got.Result != "file result" {
		t.Fatalf("file close: %+v %v", got, err)
	}
	bad := Item{ID: "invalid", Status: "not-a-state"}
	item.Result = "valid update survives invalid item"
	if rep, err := s.backfillLegacyGuarded([]Item{item, bad}); err != nil || rep.Updated != 1 || len(rep.Errors) != 1 {
		t.Fatalf("invalid batch: %+v %v", rep, err)
	}
	got, err = s.Get(item.ID)
	if err != nil || got.Result != item.Result {
		t.Fatalf("valid item missing: %+v %v", got, err)
	}
	if err := s.PromoteLegacyStoreAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteLegacyStoreAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := s.InitLegacyFileAuthority(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("downgrade: %v", err)
	}
	if _, err := s.backfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("post-promotion import: %v", err)
	}
	item.Result = "direct Put remains supported"
	if err := s.Put(item); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get(item.ID)
	if err != nil || got.Result != item.Result {
		t.Fatalf("direct Put: %+v %v", got, err)
	}
}

func TestLegacyFenceBestEffortWriteFailure(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TABLE fixture_side_effect (value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_fixture AFTER INSERT ON items WHEN NEW.id = 'bad' BEGIN INSERT INTO fixture_side_effect VALUES ('must roll back'); SELECT RAISE(FAIL, 'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	rep, err := s.backfillLegacyGuarded([]Item{{ID: "first"}, {ID: "bad"}, {ID: "last"}})
	if err != nil || rep.Inserted != 2 || len(rep.Errors) != 1 {
		t.Fatalf("report: %+v %v", rep, err)
	}
	for _, id := range []string{"first", "last"} {
		if _, err := s.Get(id); err != nil {
			t.Fatalf("%s missing: %v", id, err)
		}
	}
	if _, err := s.Get("bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed item landed: %v", err)
	}
	var sideEffects int
	if err := s.db.QueryRow(`SELECT count(*) FROM fixture_side_effect`).Scan(&sideEffects); err != nil || sideEffects != 0 {
		t.Fatalf("side effects: %d %v", sideEffects, err)
	}
}

func TestLegacyFenceRetryableItemFailure(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Unix() + 2
	trigger := fmt.Sprintf(`CREATE TRIGGER retry_fixture BEFORE INSERT ON items WHEN NEW.id = 'retry' AND CAST(strftime('%%s', 'now') AS INTEGER) < %d BEGIN SELECT RAISE(FAIL, 'database is locked'); END`, until)
	if _, err := s.db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	rep, err := s.backfillLegacyGuarded([]Item{{ID: "first"}, {ID: "retry"}})
	if err != nil || rep.Inserted != 2 || len(rep.Errors) != 0 {
		t.Fatalf("retry report: %+v %v", rep, err)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("fixture did not exercise contention retry")
	}
	for _, id := range []string{"first", "retry"} {
		if _, err := s.Get(id); err != nil {
			t.Fatalf("%s missing: %v", id, err)
		}
	}
}

func TestLegacyFenceCleanupFailureIsNotRetried(t *testing.T) {
	s, _ := legacyFencePair(t)
	attempts := 0
	err := s.retryWrite(func() error {
		attempts++
		return errors.Join(errLegacySavepointCleanup, errors.New("database is locked"), errors.New("cleanup failed"))
	})
	if attempts != 1 || !errors.Is(err, errLegacySavepointCleanup) {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
}

func TestLegacyFenceUncertainTransactionIsNotRetried(t *testing.T) {
	s, _ := legacyFencePair(t)
	attempts := 0
	err := s.retryWrite(func() error {
		attempts++
		return errors.Join(ErrLegacyTransactionUncertain, errors.New("database is locked"))
	})
	if attempts != 1 || !errors.Is(err, ErrLegacyTransactionUncertain) {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
}

func TestLegacyImportTransactionFailureDoesNotReplay(t *testing.T) {
	s, _ := legacyFencePair(t)
	for _, mode := range []string{"rollback", "commit"} {
		t.Run(mode, func(t *testing.T) {
			attempts := 0
			err := s.withLegacyImportTx(func(tx *txHandle) error {
				attempts++
				if mode == "rollback" {
					if err := tx.Rollback(); err != nil {
						return err
					}
					return errors.New("database is locked")
				}
				return tx.Commit()
			})
			if attempts != 1 || !errors.Is(err, ErrLegacyTransactionUncertain) {
				t.Fatalf("attempts=%d err=%v", attempts, err)
			}
		})
	}
}

// This uses the actual SQLite driver: deferred foreign keys fail at COMMIT,
// rather than a mock returning an error from transaction finalization.
func TestLegacyImportRealCommitFailureConnectionState(t *testing.T) {
	s, _ := legacyFencePair(t)
	for _, statement := range []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE fixture_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE fixture_child (parent_id INTEGER REFERENCES fixture_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	err := s.withLegacyImportTx(func(tx *txHandle) error {
		_, err := tx.Exec(`INSERT INTO fixture_child VALUES (987654)`)
		return err
	})
	if !errors.Is(err, ErrLegacyTransactionUncertain) {
		t.Fatalf("commit failure: %v", err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatalf("connection unusable after failed commit: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("new transaction rollback: %v", err)
	}
	var rows int
	if err := s.db.QueryRow(`SELECT count(*) FROM fixture_child`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("failed transaction left rows: %d %v", rows, err)
	}
}

func TestLegacyImportPanicDoesNotLeakTransaction(t *testing.T) {
	s, _ := legacyFencePair(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected panic")
			}
		}()
		_ = s.withLegacyImportTx(func(tx *txHandle) error {
			if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES('panic-fixture','uncommitted')`); err != nil {
				t.Fatal(err)
			}
			panic("fixture")
		})
	}()
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM state WHERE key='panic-fixture'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("uncommitted write leaked: count=%d err=%v", count, err)
	}
}

func TestLegacyFenceRejectsInvalidAuthority(t *testing.T) {
	s, _ := legacyFencePair(t)
	if _, err := s.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAuthorityKey, "unexpected"); err != nil {
		t.Fatal(err)
	}
	if err := s.InitLegacyFileAuthority(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("init corrupt: %v", err)
	}
	if err := s.PromoteLegacyStoreAuthority(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("promote corrupt: %v", err)
	}
	if _, err := s.backfillLegacyGuarded(nil); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("import corrupt: %v", err)
	}
}

func TestLegacyFencePromotionBlocksStaleImport(t *testing.T) {
	a, b := legacyFencePair(t)
	if err := a.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	stale := Item{ID: "stale", Status: StatusOpen, Instructions: "old"}
	if _, err := a.backfillLegacyGuarded([]Item{stale}); err != nil {
		t.Fatal(err)
	}
	tx, err := a.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value=? WHERE key=?`, legacyStore, legacyAuthorityKey); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE items SET status='closed', acked_at='ack', result='done' WHERE id=?`, stale.ID); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() { close(started); _, e := b.backfillLegacyGuarded([]Item{stale}); done <- e }()
	<-started
	select {
	case err := <-done:
		t.Fatalf("import finished before promotion commit: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrLegacyAuthority) {
			t.Fatalf("stale import: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("import did not finish")
	}
	got, err := a.Get(stale.ID)
	if err != nil || got.Status != StatusClosed || got.AckedAt != "ack" || got.Result != "done" {
		t.Fatalf("stale overwrite: %+v %v", got, err)
	}
}

func TestLegacyFencePromotionWaitsForLegacyWriter(t *testing.T) {
	a, b := legacyFencePair(t)
	if err := a.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.backfillLegacyGuarded([]Item{{ID: "before-promotion", Status: StatusOpen}}); err != nil {
		t.Fatal(err)
	}
	// Hold the same database writer lock used by an import and make a fixture
	// write in that transaction; promotion must wait for its commit.
	tx, err := a.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
		t.Fatal(err)
	}
	if err := requireLegacyAuthority(tx, legacyFiles); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE items SET result=? WHERE id=?`, "committed before promotion", "before-promotion"); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() { close(started); done <- b.PromoteLegacyStoreAuthority() }()
	<-started
	select {
	case err := <-done:
		t.Fatalf("promotion finished while writer held lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("promotion did not finish")
	}
	if item, err := b.Get("before-promotion"); err != nil || item.Result != "committed before promotion" {
		t.Fatalf("writer commit: %+v %v", item, err)
	}
	if _, err := a.backfillLegacyGuarded([]Item{{ID: "late", Status: StatusOpen}}); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("late import: %v", err)
	}
}

func TestLegacyFenceConcurrentActualOperations(t *testing.T) {
	for i := 0; i < 12; i++ {
		t.Run(string(rune('a'+i)), func(t *testing.T) {
			a, b := legacyFencePair(t)
			if err := a.InitLegacyFileAuthority(); err != nil {
				t.Fatal(err)
			}
			item := Item{ID: "race", Status: StatusOpen, Instructions: "snapshot"}
			start := make(chan struct{})
			importDone := make(chan error, 1)
			promoteDone := make(chan error, 1)
			go func() { <-start; _, err := a.backfillLegacyGuarded([]Item{item}); importDone <- err }()
			go func() { <-start; promoteDone <- b.PromoteLegacyStoreAuthority() }()
			close(start)
			if err := <-promoteDone; err != nil {
				t.Fatal(err)
			}
			if err := <-importDone; err != nil && !errors.Is(err, ErrLegacyAuthority) {
				t.Fatal(err)
			}
			if err := b.Put(Item{ID: "race", Status: StatusClosed, AckedAt: "ack", Result: "new"}); err != nil {
				t.Fatal(err)
			}
			before, err := b.Get("race")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.backfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
				t.Fatalf("post-promotion import: %v", err)
			}
			after, err := b.Get("race")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("changed: %+v %+v %v", before, after, err)
			}
		})
	}
}
