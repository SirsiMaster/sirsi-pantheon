//go:build !windows

package maat

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reconcileCredential(f transitionFixture) (ReviewedReleaseReceipt, error) {
	return f.j.ReconcileRepairedCredentialsIntent(f.intent.Attempt.ReviewDigest, f.intent.Attempt.AttemptID, filepath.Base(f.receipt.ObservationPath), f.observation, f.manifest)
}

func TestReconcileRepairedReceiptPublicationFailure(t *testing.T) {
	for _, stage := range []string{"before-link", "after-link", "after-sync"} {
		t.Run(stage, func(t *testing.T) {
			f := newTransitionFixture(t)
			old := journalRepairEvidenceHook
			t.Cleanup(func() { journalRepairEvidenceHook = old })
			journalRepairEvidenceHook = func(name, point string) error {
				if strings.Contains(name, ".reconciliation-observation-v1.json") && point == stage {
					return errors.New("injected publication error")
				}
				return nil
			}
			if _, err := reconcileCredential(f); err == nil {
				t.Fatal("injected error not returned")
			}
			journalRepairEvidenceHook = old
			_, err := reconcileCredential(f)
			if stage == "after-link" {
				// The linked staging file remains after this interrupted phase;
				// its extra hard link is retained for explicit reconciliation.
				if err == nil {
					t.Fatal("uncertain linked staging unexpectedly accepted")
				}
			} else if err != nil {
				t.Fatalf("same-evidence retry refused after %s: %v", stage, err)
			}
		})
	}
}

func TestReconcileRepairedCredentialsIdempotentAndNoAppend(t *testing.T) {
	f := newTransitionFixture(t)
	before, err := os.ReadFile(f.j.Path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := reconcileCredential(f)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Replayed || first.ScreenCount != 1 || first.ReleaseReview == nil || *first.ReleaseReview != f.intent.Attempt {
		t.Fatalf("unexpected first receipt: %+v", first)
	}
	name := filepath.Join(f.j.ReleaseIntentAnchor, ".sirsi-release-review-intents", f.intent.Attempt.AttemptID+".reconciliation-observation-v1.json")
	original, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a lost response by discarding the first result and calling again.
	second, err := reconcileCredential(f)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Replayed || second.ScreenCount != 1 || second.Evidence != first.Evidence {
		t.Fatalf("unexpected retry: %+v", second)
	}
	after, err := os.ReadFile(f.j.Path)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !bytes.Equal(original, retained) {
		t.Fatal("journal or receipt changed")
	}
	// Retry does not trust an earlier receipt if independently retained bytes drift.
	f.observation = append(f.observation, ' ')
	if _, err := reconcileCredential(f); err == nil {
		t.Fatal("accepted changed evidence on retry")
	}
}

func TestReconcileRepairedRejectsConflicts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *transitionFixture)
	}{
		{"observation", func(t *testing.T, f *transitionFixture) { f.observation = append(f.observation, ' ') }},
		{"manifest", func(t *testing.T, f *transitionFixture) { f.manifest = append(f.manifest, ' ') }},
		{"different attempt", func(t *testing.T, f *transitionFixture) {
			f.intent.Attempt.AttemptID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		}},
		{"different digest", func(t *testing.T, f *transitionFixture) {
			f.intent.Attempt.ReviewDigest = "sha256=" + string(bytes.Repeat([]byte("a"), 64))
		}},
		{"receipt conflict", func(t *testing.T, f *transitionFixture) {
			name := filepath.Join(f.j.ReleaseIntentAnchor, ".sirsi-release-review-intents", f.intent.Attempt.AttemptID+".reconciliation-observation-v1.json")
			if err := os.WriteFile(name, []byte("conflict"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"legacy intent", func(t *testing.T, f *transitionFixture) {
			f.intent.Schema = 1
			raw, err := jsonMarshalIntent(f.intent)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(f.intentPath, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newTransitionFixture(t)
			before, err := os.ReadFile(f.j.Path)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, &f)
			if _, err = reconcileCredential(f); err == nil {
				t.Fatal("accepted conflict")
			}
			after, err := os.ReadFile(f.j.Path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("journal changed")
			}
		})
	}
}

func jsonMarshalIntent(intent releaseIntent) ([]byte, error) {
	b, err := json.Marshal(intent)
	return append(b, '\n'), err
}

func TestReconcileRepairedReleaseAndCredentialSeparation(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	anchor, err := filepath.EvalSymlinks(j.ReleaseIntentAnchor)
	if err != nil {
		t.Fatal(err)
	}
	j.ReleaseIntentAnchor = anchor
	parent, err := filepath.EvalSymlinks(filepath.Dir(j.Path))
	if err != nil {
		t.Fatal(err)
	}
	j.Path = filepath.Join(parent, filepath.Base(j.Path))
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString("{broken\n"); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	repair, err := j.RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	obs, err := os.ReadFile(repair.ObservationPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(repair.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(repair.ObservationPath)
	if _, err = j.ReconcileRepairedCredentialsIntent(digest, reviewAttemptOne, name, obs, manifest); err == nil {
		t.Fatal("accepted release as credentials")
	}
	first, err := j.ReconcileRepairedReleaseIntent(root, digest, reviewAttemptOne, name, obs, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if first.ScreenCount != 1 || !first.Replayed {
		t.Fatalf("unexpected result: %+v", first)
	}
	if _, err = j.ReconcileRepairedReleaseIntent(root+"/other", digest, reviewAttemptOne, name, obs, manifest); err == nil {
		t.Fatal("accepted different root")
	}
}

func TestReconcileRepairedSeparateAttempts(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(dir, "journal.jsonl"), ReleaseIntentAnchor: anchor}
	observation := syntheticCredentialObservation(t, "")
	for _, id := range []string{reviewAttemptOne, reviewAttemptTwo} {
		_, err = j.recordReviewedCredentials(observation.ReviewDigest, id, func() (ReleaseCredentialPreflight, error) { return observation, nil }, func(f *os.File) error { return f.Sync() })
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{broken\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	repair, err := j.RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	obs, err := os.ReadFile(repair.ObservationPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(repair.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{reviewAttemptOne, reviewAttemptTwo} {
		receipt, err := j.ReconcileRepairedCredentialsIntent(observation.ReviewDigest, id, filepath.Base(repair.ObservationPath), obs, manifest)
		if err != nil {
			t.Fatal(err)
		}
		if !receipt.Replayed || receipt.ReleaseReview.AttemptID != id {
			t.Fatalf("wrong receipt: %+v", receipt)
		}
	}
}
