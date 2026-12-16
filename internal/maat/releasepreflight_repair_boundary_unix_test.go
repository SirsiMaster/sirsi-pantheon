//go:build !windows

package maat

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This control describes the existing fail-closed behavior, not a
// reconciliation implementation. Both domains must remain protected until an
// evidence-bound replacement for the original inode binding is available.
func TestReleaseRepairBoundaryExistingReplayRefuses(t *testing.T) {
	for _, domain := range []string{"source", "credentials"} {
		t.Run(domain, func(t *testing.T) {
			root, digest, j := releaseReviewFixture(t)
			var record func() error
			if domain == "source" {
				record = func() error { _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); return err }
			} else {
				p := syntheticCredentialObservation(t, "")
				record = func() error {
					_, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, func() (ReleaseCredentialPreflight, error) { return p, nil }, func(f *os.File) error { return f.Sync() })
					return err
				}
			}
			if err := record(); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString("{invalid\n"); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			repair, err := j.RepairInvalidRecords()
			if err != nil {
				t.Fatal(err)
			}
			if repair.ObservationPath == "" || repair.ManifestPath == "" || repair.BackupPath == "" {
				t.Fatalf("missing evidence: %+v", repair)
			}
			f, err = os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString("{\"time\":\"2026-09-26T10:01:00Z\",\"host\":\"m5\",\"kind\":\"reservation\",\"requester\":\"alpha\",\"assessed\":\"free\",\"determination\":\"grant\",\"why\":\"no overlap\"}\n"); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			if err = record(); err == nil || !strings.Contains(err.Error(), "reconcile") {
				t.Fatalf("unexpected replay result: %v", err)
			}
			after, err := os.ReadFile(j.Path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("journal changed: %v", err)
			}
		})
	}
}

// The final observation name can be durable while the repair returns an
// error. Its existence therefore cannot establish API success.
func TestReleaseRepairBoundaryObservationDoesNotProveReturnSuccess(t *testing.T) {
	path, _ := repairProvenanceFixture(t)
	old := journalRepairEvidenceHook
	t.Cleanup(func() { journalRepairEvidenceHook = old })
	journalRepairEvidenceHook = func(name, stage string) error {
		if strings.Contains(name, ".repair-observation-v1-") && stage == "after-sync" {
			return errors.New("injected post-publication failure")
		}
		return nil
	}
	_, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
	if err == nil || !strings.Contains(err.Error(), "injected post-publication failure") {
		t.Fatalf("expected uncertain repair: %v", err)
	}
	observations, err := filepath.Glob(path + ".repair-observation-v1-*")
	if err != nil || len(observations) != 1 {
		t.Fatalf("observations=%v err=%v", observations, err)
	}
}

func TestRepairIntentInspectionDoesNotAuthorizeReplay(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	receipt, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{invalid\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = j.RepairInvalidRecords(); err != nil {
		t.Fatal(err)
	}
	if receipt.Decision.ReleaseReview == nil {
		t.Fatal("missing attempt binding")
	}
	attempt := *receipt.Decision.ReleaseReview
	called := false
	err = withPinnedReleaseJournalMode(j.Path, j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		_, err := p.inspectRepairedAttempt(attempt, func(intent releaseIntent) error {
			called = true
			if intent.Schema != 2 || intent.JournalInode == p.leaf.ino || len(intent.DecisionBytes) == 0 {
				t.Fatalf("unexpected original intent: %+v", intent)
			}
			return nil
		})
		return err
	})
	if err != nil || !called {
		t.Fatalf("inspection err=%v called=%v", err, called)
	}
	// An inspection, even one whose callback accepts the transition, is not
	// a reconciliation receipt and must never make normal replay succeed.
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("normal replay unexpectedly accepted: %v", err)
	}
	err = withPinnedReleaseJournalMode(j.Path, j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		_, err := p.inspectRepairedAttempt(attempt, func(releaseIntent) error { return errors.New("rejected evidence") })
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "rejected evidence") {
		t.Fatalf("failed transition verification accepted: %v", err)
	}
	wrong := attempt
	wrong.ReviewDigest = "sha256=" + strings.Repeat("0", 64)
	called = false
	err = withPinnedReleaseJournalMode(j.Path, j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		_, err := p.inspectRepairedAttempt(wrong, func(releaseIntent) error { called = true; return nil })
		return err
	})
	if err == nil || called {
		t.Fatalf("conflicting attempt reached verifier: err=%v called=%v", err, called)
	}
}

func TestRepairIntentInspectionChecksRealTransition(t *testing.T) {
	f := newTransitionFixture(t)
	err := withPinnedReleaseJournalMode(f.j.Path, f.j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		decision, err := p.inspectRepairedAttempt(f.intent.Attempt, func(intent releaseIntent) error {
			return p.verifyRepairTransitionForIntent(intent, filepath.Base(f.receipt.ObservationPath), f.observation, f.manifest)
		})
		if err == nil && !bytes.Equal(decision, f.intent.DecisionBytes) {
			t.Fatal("inspection returned different retained decision bytes")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// The retained transition evidence is necessary to inspect the old intent.
	// It does not itself cause a normal replay to accept a new journal inode.
	err = withPinnedReleaseJournalMode(f.j.Path, f.j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		_, err := p.intentAttempt(f.intent.Attempt, nil, false)
		return err
	})
	if err == nil {
		t.Fatal("transition inspection authorized ordinary replay")
	}
}
