package routerstore

import (
	"errors"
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

func TestLegacyFenceAuthorityAndAtomicBatch(t *testing.T) {
	s, _ := legacyFencePair(t)
	item := Item{ID: "fixture", From: "a", To: "b", Status: StatusOpen, Instructions: "body"}
	if _, err := s.BackfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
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
	if rep, err := s.BackfillLegacyGuarded([]Item{item}); err != nil || rep.Inserted != 1 {
		t.Fatalf("initial: %+v %v", rep, err)
	}
	item.Status, item.Closed, item.Result = StatusClosed, "closed-at", "file result"
	if rep, err := s.BackfillLegacyGuarded([]Item{item}); err != nil || rep.Updated != 1 {
		t.Fatalf("file close: %+v %v", rep, err)
	}
	got, err := s.Get(item.ID)
	if err != nil || got.Status != StatusClosed || got.Result != "file result" {
		t.Fatalf("file close: %+v %v", got, err)
	}
	bad := Item{ID: "invalid", Status: "not-a-state"}
	item.Result = "must roll back"
	if rep, err := s.BackfillLegacyGuarded([]Item{item, bad}); err == nil || rep.Updated != 0 {
		t.Fatalf("invalid batch: %+v %v", rep, err)
	}
	got, err = s.Get(item.ID)
	if err != nil || got.Result != "file result" {
		t.Fatalf("partial batch: %+v %v", got, err)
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
	if _, err := s.BackfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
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
	if _, err := s.BackfillLegacyGuarded(nil); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("import corrupt: %v", err)
	}
}

func TestLegacyFencePromotionBlocksStaleImport(t *testing.T) {
	a, b := legacyFencePair(t)
	if err := a.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	stale := Item{ID: "stale", Status: StatusOpen, Instructions: "old"}
	if _, err := a.BackfillLegacyGuarded([]Item{stale}); err != nil {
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
	go func() { close(started); _, e := b.BackfillLegacyGuarded([]Item{stale}); done <- e }()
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
	if _, err := a.BackfillLegacyGuarded([]Item{{ID: "before-promotion", Status: StatusOpen}}); err != nil {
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
	if _, err := a.BackfillLegacyGuarded([]Item{{ID: "late", Status: StatusOpen}}); !errors.Is(err, ErrLegacyAuthority) {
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
			go func() { <-start; _, err := a.BackfillLegacyGuarded([]Item{item}); importDone <- err }()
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
			if _, err := a.BackfillLegacyGuarded([]Item{item}); !errors.Is(err, ErrLegacyAuthority) {
				t.Fatalf("post-promotion import: %v", err)
			}
			after, err := b.Get("race")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("changed: %+v %+v %v", before, after, err)
			}
		})
	}
}
