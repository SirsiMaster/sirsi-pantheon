//go:build !windows

package routerstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func promotionFixture(t *testing.T, items []Item) (*SQLiteStore, string, string) {
	t.Helper()
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	var authority string
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return items, nil }, func(_ string, a string, _ []Item) (string, error) { authority = a; return "fixture-snapshot", nil })
	if err != nil {
		t.Fatal(err)
	}
	return s, rep.BatchID, authority
}

func TestLegacyReceiptPromotionCommitFailureIsReconciled(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	for _, statement := range []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE promotion_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE promotion_child (parent_id INTEGER REFERENCES promotion_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
		fmt.Sprintf(`CREATE TRIGGER promotion_commit_failure AFTER INSERT ON state WHEN NEW.key = '%s' BEGIN INSERT INTO promotion_child VALUES (12345); END`, legacyPromotionReceiptKey),
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PromoteLegacyWithReceipt(id, authority, items); !errors.Is(err, ErrLegacyTransactionUncertain) {
		t.Fatalf("commit failure: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != id || view.State != "completed" {
		t.Fatalf("post-failure receipt: %+v %v %v", view, found, err)
	}
	if _, _, err := s.InspectPromotedLegacyAttempt(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("unexpected promoted authority: %v", err)
	}
}

func TestLegacyReceiptPromotionReportsRollbackLockDrift(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_promotion BEFORE INSERT ON state WHEN NEW.key LIKE '%local-legacy-promotion-v1' BEGIN SELECT RAISE(ABORT, 'fixture promotion failure'); END`); err != nil {
		t.Fatal(err)
	}
	err := s.promoteLegacyWithReceipt(id, authority, items, legacyPromotionHooks{afterTransaction: func() {
		path := filepath.Join(filepath.Dir(s.path), legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}})
	if !errors.Is(err, ErrLegacyTransactionUncertain) {
		t.Fatalf("lock drift not reported: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != id || view.State != "completed" {
		t.Fatalf("rollback receipt: %+v %v %v", view, found, err)
	}
}

func TestLegacyReceiptPromotionRacesExistingPromotion(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	other, err := OpenPath(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start := make(chan struct{})
	result := make(chan error, 1)
	go func() { <-start; result <- other.PromoteLegacyStoreAuthority() }()
	close(start)
	if err := s.PromoteLegacyWithReceipt(id, authority, items); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil && !errors.Is(err, ErrLegacyAttemptActive) {
		t.Fatalf("concurrent existing promotion: %v", err)
	}
	view, found, err := s.InspectPromotedLegacyAttempt()
	if err != nil || !found || view.AttemptID != id {
		t.Fatalf("promoted receipt: %+v %v %v", view, found, err)
	}
}

func TestLegacyReceiptPromotionIsAtomicAndDiscoverable(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	if err := s.PromoteLegacyWithReceipt(id, authority, []Item{{ID: "other"}}); err == nil {
		t.Fatal("mismatched snapshot promoted")
	}
	if err := s.PromoteLegacyWithReceipt(strings.Repeat("a", 32), authority, items); err == nil {
		t.Fatal("wrong receipt promoted")
	}
	if view, found, err := s.InspectActiveLegacyAttempt(); err != nil || !found || view.AttemptID != id {
		t.Fatalf("active: %+v %v %v", view, found, err)
	}
	if err := s.PromoteLegacyWithReceipt(id, authority, items); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteLegacyWithReceipt(id, authority, items); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	view, found, err := s.InspectPromotedLegacyAttempt()
	if err != nil || !found || view.AttemptID != id || view.AuthorityID != authority || view.State != "completed" || view.ActiveAttemptID != "" {
		t.Fatalf("promoted receipt: %+v %v %v", view, found, err)
	}
	if _, found, err := s.InspectActiveLegacyAttempt(); err != nil || found {
		t.Fatalf("active remains: %v %v", found, err)
	}
	if _, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { t.Fatal("source executed after promotion"); return nil, nil }, func(string, string, []Item) (string, error) { return "", nil }); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("new import after promotion: %v", err)
	}
	if err := s.SetState(legacyPromotionReceiptKey, "forged"); err == nil {
		t.Fatal("promotion pointer was not protected")
	}
}

func TestLegacyReceiptPromotionFreezesInputBeforeLock(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	err := s.promoteLegacyWithReceipt(id, authority, items, legacyPromotionHooks{afterFingerprint: func() { items[0].ID = "changed-after-fingerprint" }})
	if err != nil {
		t.Fatalf("promotion did not use frozen input: %v", err)
	}
	view, found, err := s.InspectPromotedLegacyAttempt()
	if err != nil || !found || view.AttemptID != id {
		t.Fatalf("receipt: %+v %v %v", view, found, err)
	}
	if _, err := s.Get("one"); err != nil {
		t.Fatalf("original item missing: %v", err)
	}
	if _, err := s.Get("changed-after-fingerprint"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mutated input unexpectedly imported: %v", err)
	}
}

func TestLegacyReceiptPromotionRejectsPartialImport(t *testing.T) {
	items := []Item{{ID: "ok"}, {ID: "bad", Status: "invalid"}}
	s, id, authority := promotionFixture(t, items)
	if err := s.PromoteLegacyWithReceipt(id, authority, items); err == nil {
		t.Fatal("partial import promoted")
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != id || view.ErrorCount != 1 {
		t.Fatalf("partial receipt: %+v %v %v", view, found, err)
	}
}

func TestLegacyReceiptPromotionRollsBackPointerAndAuthority(t *testing.T) {
	items := []Item{{ID: "one"}}
	s, id, authority := promotionFixture(t, items)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_promotion BEFORE INSERT ON state WHEN NEW.key LIKE '%local-legacy-promotion-v1' BEGIN SELECT RAISE(ABORT, 'fixture promotion failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteLegacyWithReceipt(id, authority, items); err == nil {
		t.Fatal("promotion failure was lost")
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != id || view.State != "completed" {
		t.Fatalf("rollback lost receipt: %+v %v %v", view, found, err)
	}
	if _, _, err := s.InspectPromotedLegacyAttempt(); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("authority changed on rollback: %v", err)
	}
}
