//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

type repairedCredentialJournal struct {
	credentialReviewJournal
	name                  string
	observation, manifest []byte
}

func (j *repairedCredentialJournal) ReconcileRepairedCredentialsIntent(expected, attempt, name string, observation, manifest []byte) (maat.ReviewedReleaseReceipt, error) {
	j.expected, j.attempt, j.name = expected, attempt, name
	j.observation, j.manifest = observation, manifest
	return maat.ReviewedReleaseReceipt{Decision: maat.Decision{Evidence: "fixture-evidence", Time: "2026-01-01T00:00:00Z"}, ScreenCount: 1, Replayed: true}, nil
}

func TestCredentialPreflightRepairUsesExactRetainedInputs(t *testing.T) {
	oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	oldName, oldObs, oldManifest, oldRecover := maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared
	t.Cleanup(func() {
		maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
		maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared = oldName, oldObs, oldManifest, oldRecover
	})
	dir := t.TempDir()
	obs, manifest := filepath.Join(dir, "observation"), filepath.Join(dir, "manifest")
	if err := os.WriteFile(obs, []byte("retained observation"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte("retained manifest"), 0600); err != nil {
		t.Fatal(err)
	}
	journal := &repairedCredentialJournal{}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = true, "sha256="+strings.Repeat("a", 64), "01234567-89ab-4cde-8fab-0123456789ab", true
	maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared = "original-observation", obs, manifest, false
	var runErr error
	out, _ := captureStdStreams(t, func() { runErr = maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil) })
	if runErr != nil || journal.expected != maatPreflightExpectedReviewDigest || journal.attempt != maatPreflightAttemptID || journal.name != maatPreflightRepairName || string(journal.observation) != "retained observation" || string(journal.manifest) != "retained manifest" {
		t.Fatalf("incorrect recovery binding: %+v, %v", journal, runErr)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil || result["repair_reconciled"] != true || result["history_continuity_unverified"] != true {
		t.Fatalf("incorrect result: %s (%v)", out, err)
	}
}

func TestRepairEvidenceRequiresExplicitCompleteConfirmation(t *testing.T) {
	oldName, oldObs, oldManifest, oldConfirm, oldAttempt, oldDigest, oldRecover := maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightConfirm, maatPreflightAttemptID, maatPreflightExpectedReviewDigest, maatPreflightRecoverPrepared
	t.Cleanup(func() {
		maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightConfirm, maatPreflightAttemptID, maatPreflightExpectedReviewDigest, maatPreflightRecoverPrepared = oldName, oldObs, oldManifest, oldConfirm, oldAttempt, oldDigest, oldRecover
	})
	maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest = "receipt", "missing-observation", "missing-manifest"
	maatPreflightConfirm, maatPreflightAttemptID, maatPreflightExpectedReviewDigest, maatPreflightRecoverPrepared = false, "attempt", "sha256=review", false
	if _, err := readRetainedRepairEvidence(); err == nil {
		t.Fatal("unconfirmed recovery accepted")
	}
	maatPreflightConfirm, maatPreflightRecoverPrepared = true, true
	if _, err := readRetainedRepairEvidence(); err == nil {
		t.Fatal("combined recovery modes accepted")
	}
	maatPreflightRecoverPrepared, maatPreflightRepairName = false, "../receipt"
	if _, err := readRetainedRepairEvidence(); err == nil {
		t.Fatal("non-leaf observation name accepted")
	}
}

func TestReleasePreflightReconcilesRepairedIntent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	journal := &maat.FileDecisionJournal{Path: filepath.Join(dir, "journal.jsonl"), ReleaseIntentAnchor: anchor}
	const attempt = "01234567-89ab-4cde-8fab-0123456789ab"
	if _, err = journal.RecordReviewedRelease(root, preflight.ReviewDigest, attempt); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(journal.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{invalid\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	repair, err := journal.RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	retained := t.TempDir()
	for _, pair := range [][2]string{{repair.ObservationPath, "observation"}, {repair.ManifestPath, "manifest"}} {
		b, e := os.ReadFile(pair[0])
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(retained, pair[1]), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	oldName, oldObs, oldManifest, oldRecover := maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
		maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared = oldName, oldObs, oldManifest, oldRecover
	})
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = root, true, preflight.ReviewDigest, attempt, true
	maatPreflightRepairName, maatPreflightRepairObservation, maatPreflightRepairManifest, maatPreflightRecoverPrepared = filepath.Base(repair.ObservationPath), filepath.Join(retained, "observation"), filepath.Join(retained, "manifest"), false
	before, err := os.ReadFile(journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		var runErr error
		out, _ := captureStdStreams(t, func() { runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
		if runErr != nil {
			t.Fatal(runErr)
		}
		var result struct {
			Replayed                    bool `json:"replayed"`
			RepairReconciled            bool `json:"repair_reconciled"`
			HistoryContinuityUnverified bool `json:"history_continuity_unverified"`
		}
		if err = json.Unmarshal([]byte(out), &result); err != nil || !result.Replayed || !result.RepairReconciled || !result.HistoryContinuityUnverified {
			t.Fatalf("repair result = %+v, parse error = %v", result, err)
		}
	}
	after, err := os.ReadFile(journal.Path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("reconciliation changed journal: %v", err)
	}
	if err = os.WriteFile(maatPreflightRepairManifest, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil); err == nil {
		t.Fatal("tampered independently retained evidence accepted")
	}
}
