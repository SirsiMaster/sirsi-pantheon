//go:build !windows

package routerstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyReceiptedImportRetainsAndRefusesRepeat(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	want := []Item{{ID: "good", Status: StatusOpen}, {ID: "bad", Status: "invalid"}}
	var retainedID, retainedAuthority string
	retained := false
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return want, nil }, func(id, authority string, items []Item) (string, error) {
		retainedID, retainedAuthority, retained = id, authority, true
		if len(items) != len(want) {
			t.Fatal("snapshot changed")
		}
		return "fixture-locator", nil
	})
	if err != nil || !retained || rep.BatchID != retainedID || rep.Inserted != 1 || len(rep.Errors) != 1 {
		t.Fatalf("result: %+v %v", rep, err)
	}
	a := readLegacyAttempt(t, s)
	if a.ID != retainedID || a.Authority != retainedAuthority || a.State != "completed" || a.ErrorCount != 1 || len(a.FailureIndices) != 1 || a.FailureIndices[0] != 1 {
		t.Fatalf("receipt: %+v", a)
	}
	called := false
	_, _, err = s.BackfillLegacyWithReceipt(func() ([]Item, error) { called = true; return nil, nil }, func(string, string, []Item) (string, error) { return "fixture-locator", nil })
	if !errors.Is(err, ErrLegacyAttemptActive) || called {
		t.Fatalf("repeat: called=%v err=%v", called, err)
	}
}

func TestLegacyReceiptedImportPreApplyFailuresAbort(t *testing.T) {
	for _, point := range []string{"source", "retain"} {
		t.Run(point, func(t *testing.T) {
			s, _ := legacyFencePair(t)
			if err := s.InitLegacyFileAuthority(); err != nil {
				t.Fatal(err)
			}
			sentinel := errors.New("fixture failure")
			source := func() ([]Item, error) {
				if point == "source" {
					return nil, sentinel
				}
				return []Item{{ID: "never-applied"}}, nil
			}
			retain := func(string, string, []Item) (string, error) {
				if point == "retain" {
					return "", sentinel
				}
				return "fixture-locator", nil
			}
			rep, _, err := s.BackfillLegacyWithReceipt(source, retain)
			if !errors.Is(err, sentinel) || rep.BatchID == "" {
				t.Fatalf("result: %+v %v", rep, err)
			}
			if point == "retain" {
				var retained *LegacyRetentionError
				if !errors.As(err, &retained) || retained.Locator != "" || retained.AttemptID != rep.BatchID {
					t.Fatalf("retention details unavailable: %v", err)
				}
			}
			if _, err := s.Get("never-applied"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("item unexpectedly written: %v", err)
			}
			var authority string
			if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
				t.Fatal(err)
			}
			err = s.withLegacyImportTx(func(tx *txHandle) error {
				r, err := readLegacyAttemptByIDTx(tx, rep.BatchID, authority)
				if err != nil {
					return err
				}
				if r.ActiveID != "" || r.Attempt.State != "aborted" {
					t.Fatalf("disposition: %+v", r)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.reserveLegacyAttempt(); err != nil {
				t.Fatalf("confirmed no-effect did not resume: %v", err)
			}
		})
	}
}

func TestLegacyReceiptedImportRetainsUncertainSnapshotPointer(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("publication may have happened")
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "never-applied"}}, nil }, func(string, string, []Item) (string, error) { return "fixture-private-locator", sentinel })
	var retained *LegacyRetentionError
	if !errors.Is(err, sentinel) || !errors.As(err, &retained) || retained.Locator != "fixture-private-locator" || retained.AttemptID != rep.BatchID || strings.Contains(err.Error(), retained.Locator) {
		t.Fatalf("retention result: %+v %v", rep, err)
	}
	if _, err := s.Get("never-applied"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected item: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != rep.BatchID || view.State != "pending" {
		t.Fatalf("active evidence: %+v found=%v err=%v", view, found, err)
	}
}

func TestLegacyReceiptedImportEmptySuccessIsUncertain(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "never-applied"}}, nil }, func(string, string, []Item) (string, error) { return "", nil })
	var retained *LegacyRetentionError
	if !errors.As(err, &retained) || rep.BatchID == "" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	if _, err := s.Get("never-applied"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected item: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != rep.BatchID || view.State != "pending" {
		t.Fatalf("active evidence: %+v found=%v err=%v", view, found, err)
	}
}

func TestLegacyReceiptedImportLeavesPendingAfterLockDrift(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "never-applied"}}, nil }, func(string, string, []Item) (string, error) {
		path := filepath.Join(filepath.Dir(s.path), legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			return "", err
		}
		return "fixture-locator", os.WriteFile(path, nil, 0600)
	})
	if !errors.Is(err, ErrLegacyTransactionUncertain) || rep.BatchID == "" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	var outcome *LegacyImportOutcomeError
	if !errors.As(err, &outcome) || outcome.Locator != "fixture-locator" || outcome.AttemptID != rep.BatchID || strings.Contains(err.Error(), outcome.Locator) {
		t.Fatalf("snapshot locator not safely retained: %v", err)
	}
	if _, err := s.Get("never-applied"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("item unexpectedly written: %v", err)
	}
	if a := readLegacyAttempt(t, s); a.ID != rep.BatchID || a.State != "pending" {
		t.Fatalf("pending: %+v", a)
	}
}

func TestLegacyReceiptedImportRetainerErrorWithLockDrift(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("uncertain publication")
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return nil, nil }, func(string, string, []Item) (string, error) {
		path := filepath.Join(filepath.Dir(s.path), legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return "private-locator", sentinel
	})
	var retained *LegacyRetentionError
	if !errors.Is(err, ErrLegacyTransactionUncertain) || !errors.Is(err, sentinel) || !errors.As(err, &retained) || retained.Locator != "private-locator" || retained.AttemptID != rep.BatchID {
		t.Fatalf("result: %+v %v", rep, err)
	}
	if a := readLegacyAttempt(t, s); a.ID != rep.BatchID || a.State != "pending" {
		t.Fatalf("pending: %+v", a)
	}
}

func TestLegacyReceiptedImportRollbackKeepsRetainedAttempt(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "rolled-back"}}, nil }, func(string, string, []Item) (string, error) {
		_, err := s.db.Exec(`CREATE TRIGGER reject_completion BEFORE UPDATE ON state WHEN NEW.key LIKE '%local-legacy-attempt-v1%' BEGIN SELECT RAISE(ABORT, 'fixture completion failure'); END`)
		if err != nil {
			t.Fatal(err)
		}
		return "private-locator", nil
	})
	var outcome *LegacyImportOutcomeError
	if err == nil || !errors.As(err, &outcome) || outcome.Locator != "private-locator" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	if _, err := s.Get("rolled-back"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("item not rolled back: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != rep.BatchID || view.State != "pending" {
		t.Fatalf("active evidence: %+v found=%v err=%v", view, found, err)
	}
}

func TestLegacyReceiptedImportApplyFailureReportsLockDrift(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	hooks := legacyImportHooks{afterApplyAttempt: func() {
		path := filepath.Join(filepath.Dir(s.path), legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}}
	rep, _, err := s.backfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "rolled-back"}}, nil }, func(string, string, []Item) (string, error) {
		_, err := s.db.Exec(`CREATE TRIGGER reject_completion BEFORE UPDATE ON state WHEN NEW.key LIKE '%local-legacy-attempt-v1%' BEGIN SELECT RAISE(ABORT, 'fixture completion failure'); END`)
		if err != nil {
			t.Fatal(err)
		}
		return "private-locator", nil
	}, hooks)
	var outcome *LegacyImportOutcomeError
	if !errors.Is(err, ErrLegacyTransactionUncertain) || !errors.As(err, &outcome) || outcome.Locator != "private-locator" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	if _, err := s.Get("rolled-back"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("item not rolled back: %v", err)
	}
	if a := readLegacyAttempt(t, s); a.ID != rep.BatchID || a.State != "pending" {
		t.Fatalf("pending: %+v", a)
	}
}

func TestLegacyReceiptedImportDriftAfterAbortNeedsIDReadback(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("source failure")
	hooks := legacyImportHooks{afterAbortAck: func() error {
		path := filepath.Join(filepath.Dir(s.path), legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			return err
		}
		return os.WriteFile(path, nil, 0600)
	}}
	rep, _, err := s.backfillLegacyWithReceipt(func() ([]Item, error) { return nil, sentinel }, func(string, string, []Item) (string, error) { t.Fatal("retainer called"); return "", nil }, hooks)
	if !errors.Is(err, ErrLegacyTransactionUncertain) || !errors.Is(err, sentinel) || rep.BatchID == "" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	var authority string
	if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
		t.Fatal(err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		r, err := readLegacyAttemptByIDTx(tx, rep.BatchID, authority)
		if err != nil {
			return err
		}
		if r.ActiveID != "" || r.Attempt.State != "aborted" {
			t.Fatalf("readback: %+v", r)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyReceiptedImportRejectsMutatingRetainer(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	original := []Item{{ID: "original", Status: StatusOpen}}
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]Item, error) { return original, nil }, func(_ string, _ string, items []Item) (string, error) {
		items[0].ID = "changed"
		return "fixture-locator", nil
	})
	var retained *LegacyRetentionError
	if !errors.As(err, &retained) || retained.AttemptID != rep.BatchID || original[0].ID != "original" {
		t.Fatalf("result: %+v %v", rep, err)
	}
	for _, id := range []string{"original", "changed"} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s unexpectedly written: %v", id, err)
		}
	}
	if view, found, err := s.InspectActiveLegacyAttempt(); err != nil || !found || view.AttemptID != rep.BatchID || view.State != "pending" {
		t.Fatalf("active evidence: %+v found=%v err=%v", view, found, err)
	}
}

func TestLegacyReceiptedImportPostCommitErrorRetainsOutcome(t *testing.T) {
	s, _ := legacyFencePair(t)
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("response interrupted")
	hooks := legacyImportHooks{afterApply: func() error { return sentinel }}
	rep, _, err := s.backfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "committed"}}, nil }, func(string, string, []Item) (string, error) { return "private-locator", nil }, hooks)
	var outcome *LegacyImportOutcomeError
	if !errors.Is(err, ErrLegacyTransactionUncertain) || !errors.Is(err, sentinel) || !errors.As(err, &outcome) || outcome.AttemptID != rep.BatchID || outcome.Locator != "private-locator" || strings.Contains(err.Error(), outcome.Locator) {
		t.Fatalf("result: %+v %v", rep, err)
	}
	if _, err := s.Get("committed"); err != nil {
		t.Fatalf("committed item: %v", err)
	}
	view, found, err := s.InspectActiveLegacyAttempt()
	if err != nil || !found || view.AttemptID != rep.BatchID || view.State != "completed" {
		t.Fatalf("receipt: %+v found=%v err=%v", view, found, err)
	}
}
