package routerstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func readLegacyAttempt(t *testing.T, s *SQLiteStore) legacyAttempt {
	t.Helper()
	var result legacyAttempt
	if err := s.withLegacyImportTx(func(tx *txHandle) error {
		var err error
		result, err = loadLegacyAttemptTx(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLegacyAttemptReservationAndAtomicReceipt(t *testing.T) {
	s, _ := legacyFencePair(t)
	if _, err := s.reserveLegacyAttempt(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("unclassified: %v", err)
	}
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil || a.State != "pending" {
		t.Fatalf("reserve: %+v %v", a, err)
	}
	if blocked, err := s.reserveLegacyAttempt(); !errors.Is(err, ErrLegacyAttemptActive) || blocked.ID != "" {
		t.Fatalf("second reserve: %+v %v", blocked, err)
	}
	if err := s.SetState(legacyAttemptActiveKey, "forged"); err == nil {
		t.Fatal("generic write forged active attempt")
	}
	if err := s.SetState(legacyAttemptPrefix+a.ID, "forged"); err == nil {
		t.Fatal("generic write forged attempt")
	}
	items := []Item{{ID: "fixture", From: "a", To: "b", Title: "x", Status: StatusOpen}}
	rep := BackfillReport{Seen: 1, Inserted: 1}
	sentinel := errors.New("force rollback")
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		if _, err := tx.Exec(`INSERT INTO items(id,from_agent,to_agent,title,status) VALUES(?,?,?,?,?)`, "fixture", "a", "b", "x", StatusOpen); err != nil {
			return err
		}
		if err := completeLegacyAttemptTx(tx, a.ID, a.Authority, items, rep, nil); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("rollback: %v", err)
	}
	if got := readLegacyAttempt(t, s); got.State != "pending" {
		t.Fatalf("rollback receipt: %+v", got)
	}
	if _, err := s.Get("fixture"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back item: %v", err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		if _, err := tx.Exec(`INSERT INTO items(id,from_agent,to_agent,title,status) VALUES(?,?,?,?,?)`, "fixture", "a", "b", "x", StatusOpen); err != nil {
			return err
		}
		return completeLegacyAttemptTx(tx, a.ID, a.Authority, items, rep, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("fixture"); err != nil {
		t.Fatalf("committed item: %v", err)
	}
	got := readLegacyAttempt(t, s)
	if got.State != "completed" || got.InputHash == "" || got.Seen != 1 || got.Inserted != 1 || got.ID != a.ID {
		t.Fatalf("receipt: %+v", got)
	}
	if _, err := s.reserveLegacyAttempt(); !errors.Is(err, ErrLegacyAttemptActive) {
		t.Fatalf("unacknowledged completion: %v", err)
	}
}

func TestLegacyAttemptRejectsMismatchAndPromotion(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		return completeLegacyAttemptTx(tx, "00000000000000000000000000000000", a.Authority, nil, BackfillReport{}, nil)
	})
	if err == nil {
		t.Fatal("mismatched ID accepted")
	}
	if got := readLegacyAttempt(t, s); got.State != "pending" {
		t.Fatalf("changed on mismatch: %+v", got)
	}
	if err := s.PromoteLegacyStoreAuthority(); !errors.Is(err, ErrLegacyAttemptActive) {
		t.Fatalf("promotion with active attempt: %v", err)
	}
	if got := readLegacyAttempt(t, s); got.State != "pending" {
		t.Fatalf("promotion stranded attempt: %+v", got)
	}
}

func TestLegacyAttemptRejectsMalformedReceipts(t *testing.T) {
	id := strings.Repeat("a", 32)
	authority := strings.Repeat("b", 32)
	a := legacyAttempt{Version: 1, ID: id, Authority: authority, State: "completed", InputHash: strings.Repeat("c", 64), Seen: 1, Inserted: 1, FailureIndices: []int{}}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		strings.Replace(string(raw), `"seen":1`, `"seen":1,"seen":1`, 1),
		strings.Replace(string(raw), `"seen":1`, `"seen":null`, 1),
		strings.Replace(string(raw), `"seen":1`, `"seen":9223372036854775807,"updated":9223372036854775807`, 1),
		strings.Replace(string(raw), `"seen":1`, `"unknown":1`, 1),
		string(raw) + ` {}`,
	}
	for i, value := range cases {
		if _, err := decodeLegacyAttempt(value, id, authority); err == nil {
			t.Errorf("case %d accepted: %s", i, value)
		}
	}
	if _, err := decodeLegacyAttempt(string(raw), id, authority); err != nil {
		t.Fatal(err)
	}
	a.Inserted, a.ErrorCount, a.FailureIndices = 0, 1, []int{0}
	withFailure, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	nullEntry := strings.Replace(string(withFailure), `"failure_indices":[0]`, `"failure_indices":[null]`, 1)
	if _, err := decodeLegacyAttempt(nullEntry, id, authority); err == nil {
		t.Fatal("null failure position accepted")
	}
	if _, err := decodeLegacyAttempt(fmt.Sprintf(`{"version":1,"id":%q}`, id), id, authority); err == nil {
		t.Fatal("missing fields accepted")
	}
}

func TestLegacyAttemptRejectsIncorrectCounts(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{{ID: "one"}}
	for _, rep := range []BackfillReport{{}, {Seen: 1, Unchanged: 1}, {Seen: 1, Inserted: 2}} {
		err := s.withLegacyImportTx(func(tx *txHandle) error { return completeLegacyAttemptTx(tx, a.ID, a.Authority, items, rep, nil) })
		if err == nil {
			t.Fatalf("invalid report accepted: %+v", rep)
		}
	}
	if got := readLegacyAttempt(t, s); got.State != "pending" {
		t.Fatalf("invalid completion changed attempt: %+v", got)
	}
}

func TestLegacyAttemptRejectsCorruptActiveState(t *testing.T) {
	for _, corruption := range []string{"invalid-pointer", "missing-record", "missing-authority"} {
		t.Run(corruption, func(t *testing.T) {
			s, _ := legacyFencePair(t)
			if err := s.InitLegacyFileAuthority(); err != nil {
				t.Fatal(err)
			}
			a, err := s.reserveLegacyAttempt()
			if err != nil {
				t.Fatal(err)
			}
			switch corruption {
			case "invalid-pointer":
				_, err = s.db.Exec(`UPDATE state SET value=? WHERE key=?`, "invalid", legacyAttemptActiveKey)
			case "missing-record":
				_, err = s.db.Exec(`DELETE FROM state WHERE key=?`, legacyAttemptPrefix+a.ID)
			case "missing-authority":
				_, err = s.db.Exec(`DELETE FROM state WHERE key=?`, importAuthorityKey)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = s.withLegacyImportTx(func(tx *txHandle) error { _, err := loadLegacyAttemptTx(tx); return err })
			if err == nil {
				t.Fatal("corrupt state accepted")
			}
			if _, err := s.reserveLegacyAttempt(); !errors.Is(err, ErrLegacyAttemptActive) {
				t.Fatalf("new reservation despite corruption: %v", err)
			}
		})
	}
}

func TestLegacyAttemptRaceWithPromotion(t *testing.T) {
	for i := 0; i < 10; i++ {
		a, b := legacyFencePair(t)
		if err := a.InitLegacyFileAuthority(); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		reserved, promoted := make(chan error, 1), make(chan error, 1)
		go func() { <-start; _, err := a.reserveLegacyAttempt(); reserved <- err }()
		go func() { <-start; promoted <- b.PromoteLegacyStoreAuthority() }()
		close(start)
		r, p := <-reserved, <-promoted
		if !((r == nil && errors.Is(p, ErrLegacyAttemptActive)) || (p == nil && errors.Is(r, ErrLegacyAuthority))) {
			t.Fatalf("attempt %d: reserve=%v promote=%v", i, r, p)
		}
	}
}

func TestLegacyAttemptActualImporterReceiptAtomicity(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{{ID: "good", From: "a", To: "b", Status: StatusOpen}, {ID: "bad", Status: "invalid"}}
	if _, err := s.backfillLegacyGuarded(items); !errors.Is(err, ErrLegacyAttemptActive) {
		t.Fatalf("nil attempt with active record: %v", err)
	}
	if _, err := s.Get("good"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nil attempt wrote item: %v", err)
	}
	wrong := a
	wrong.ID = strings.Repeat("0", 32)
	if _, err := s.backfillLegacyWithAttempt(items, &wrong); err == nil {
		t.Fatal("mismatched attempt accepted")
	}
	if _, err := s.Get("good"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write leaked after receipt mismatch: %v", err)
	}
	if got := readLegacyAttempt(t, s); got.State != "pending" {
		t.Fatalf("attempt changed on rollback: %+v", got)
	}
	rep, err := s.backfillLegacyWithAttempt(items, &a)
	if err != nil || rep.Inserted != 1 || len(rep.Errors) != 1 {
		t.Fatalf("import: %+v %v", rep, err)
	}
	if _, err := s.Get("good"); err != nil {
		t.Fatal(err)
	}
	got := readLegacyAttempt(t, s)
	if got.State != "completed" || got.Seen != 2 || got.Inserted != 1 || got.ErrorCount != 1 || len(got.FailureIndices) != 1 || got.FailureIndices[0] != 1 || got.FailuresOmitted != 0 {
		t.Fatalf("receipt: %+v", got)
	}
	indices, err := got.failureIndicesFor(items)
	if err != nil || len(indices) != 1 || indices[0] != 1 {
		t.Fatalf("matching failures: %v %v", indices, err)
	}
	changed := append([]Item{}, items...)
	changed[1].ID = "different"
	if _, err := got.failureIndicesFor(changed); err == nil {
		t.Fatal("different snapshot accepted")
	}
}

func TestLegacyAttemptBoundsFailureIndices(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	count := maxLegacyReceiptFailures + 2
	items, failures, indices := make([]Item, count), make([]string, count), make([]int, count)
	for i := range items {
		items[i].ID = fmt.Sprint(i)
		failures[i] = "private detail"
		indices[i] = i
	}
	rep := BackfillReport{Seen: count, Errors: failures}
	if err := s.withLegacyImportTx(func(tx *txHandle) error { return completeLegacyAttemptTx(tx, a.ID, a.Authority, items, rep, indices) }); err != nil {
		t.Fatal(err)
	}
	got := readLegacyAttempt(t, s)
	if got.ErrorCount != count || len(got.FailureIndices) != maxLegacyReceiptFailures || got.FailuresOmitted != 2 {
		t.Fatalf("bounded receipt: %+v", got)
	}
	if _, err := got.failureIndicesFor(items); !errors.Is(err, errLegacyReceiptTruncated) {
		t.Fatalf("truncated receipt: %v", err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptPrefix+a.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "private detail") {
		t.Fatal("receipt retained raw error text")
	}
}

func TestLegacyAttemptReadbackAfterAcknowledgement(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	read := func() (legacyAttemptReadback, error) {
		var result legacyAttemptReadback
		err := s.withLegacyImportTx(func(tx *txHandle) error {
			var err error
			result, err = readLegacyAttemptByIDTx(tx, a.ID, a.Authority)
			return err
		})
		return result, err
	}
	if got, err := read(); err != nil || got.ActiveID != a.ID || got.Attempt.State != "pending" {
		t.Fatalf("before ack: %+v err=%v", got, err)
	}
	if view, err := s.InspectLegacyAttempt(a.ID); err != nil || view.ActiveAttemptID != a.ID || view.State != "pending" {
		t.Fatalf("inspection: %+v %v", view, err)
	}
	if err := s.withLegacyImportTx(func(tx *txHandle) error { return acknowledgeLegacyAttemptTx(tx, a.ID, a.Authority) }); err != nil {
		t.Fatal(err)
	}
	if got, err := read(); err != nil || got.ActiveID != "" || got.Attempt.State != "aborted" {
		t.Fatalf("after ack: %+v err=%v", got, err)
	}
	next, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := read(); err != nil || got.ActiveID != next.ID || got.Attempt.State != "aborted" {
		t.Fatalf("after new attempt: %+v err=%v", got, err)
	}
	if view, err := s.InspectLegacyAttempt(a.ID); err != nil || view.ActiveAttemptID != next.ID || view.State != "aborted" {
		t.Fatalf("inspection with other active: %+v %v", view, err)
	}
	if _, err := s.db.Exec(`DELETE FROM state WHERE key=?`, legacyAttemptPrefix+next.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil {
		t.Fatal("missing other active record accepted")
	}
}

func TestLegacyAttemptActiveInspection(t *testing.T) {
	s, _ := legacyFencePair(t)
	if _, _, err := s.InspectActiveLegacyAttempt(); err == nil {
		t.Fatal("unclassified ledger accepted")
	}
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.InspectActiveLegacyAttempt(); err != nil || found {
		t.Fatalf("empty: found=%v err=%v", found, err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != a.ID || view.ActiveAttemptID != a.ID || view.State != "pending" {
		t.Fatalf("pending: %+v found=%v err=%v", view, found, err)
	}
	if err := s.withLegacyImportTx(func(tx *txHandle) error { return acknowledgeLegacyAttemptTx(tx, a.ID, a.Authority) }); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.InspectActiveLegacyAttempt(); err != nil || found {
		t.Fatalf("after ack: found=%v err=%v", found, err)
	}
}

func TestLegacyAttemptActiveInspectionDoesNotRuleOutOrphans(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM state WHERE key=?`, legacyAttemptActiveKey); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.InspectActiveLegacyAttempt(); err != nil || found {
		t.Fatalf("pointer observation: found=%v err=%v", found, err)
	}
	if _, err := s.InspectLegacyAttempt(a.ID); err == nil {
		t.Fatal("orphaned pending record accepted by ID")
	}
}

func TestLegacyAttemptReservationCommitFailureReturnsIdentity(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE attempt_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE attempt_child (parent_id INTEGER REFERENCES attempt_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
		fmt.Sprintf(`CREATE TRIGGER attempt_commit_failure AFTER INSERT ON state WHEN NEW.key = '%s' BEGIN INSERT INTO attempt_child VALUES (12345); END`, legacyAttemptActiveKey),
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	attempt, err := s.reserveLegacyAttempt()
	if !errors.Is(err, ErrLegacyTransactionUncertain) || ValidateImportBatchID(attempt.ID) != nil {
		t.Fatalf("attempt=%+v err=%v", attempt, err)
	}
	var active string
	if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptActiveKey).Scan(&active); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("active pointer after failed commit: %q %v", active, err)
	}
}

func TestLegacyAttemptReadbackRejectsOrphanedPending(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM state WHERE key=?`, legacyAttemptActiveKey); err != nil {
		t.Fatal(err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error { _, err := readLegacyAttemptByIDTx(tx, a.ID, a.Authority); return err })
	if err == nil {
		t.Fatal("orphaned pending record treated as acknowledged")
	}
}

func TestLegacyAttemptReadbackRejectsActiveAfterStorePromotion(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	a, err := s.reserveLegacyAttempt()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate corrupt or non-cooperating state; normal promotion refuses it.
	if _, err := s.db.Exec(`UPDATE state SET value=? WHERE key=?`, legacyStore, legacyAuthorityKey); err != nil {
		t.Fatal(err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error { _, err := readLegacyAttemptByIDTx(tx, a.ID, a.Authority); return err })
	if err == nil {
		t.Fatal("active attempt under store authority accepted")
	}
}

func TestLegacyAttemptOutstandingRefusesApplyAfterSourceRead(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reserveLegacyAttempt(); err != nil {
		t.Fatal(err)
	}
	called := false
	_, _, err := s.BackfillLegacyFromSource(func() ([]Item, error) { called = true; return nil, nil })
	if !errors.Is(err, ErrLegacyAttemptActive) || !called {
		t.Fatalf("outstanding attempt: called=%v err=%v", called, err)
	}
}
