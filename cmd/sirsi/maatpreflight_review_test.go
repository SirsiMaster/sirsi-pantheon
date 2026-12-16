package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/output"
)

type releaseReviewJournal struct{ decisions []maat.Decision }

type credentialReviewJournal struct {
	releaseReviewJournal
	expected, attempt string
	recovered         bool
}

type preparedReleaseJournal struct {
	releaseReviewJournal
	root, expected, attempt string
	recovered               bool
}

func (j *preparedReleaseJournal) RecordReviewedRelease(root, expected, attempt string) (maat.ReviewedReleaseReceipt, error) {
	j.root, j.expected, j.attempt = root, expected, attempt
	return maat.ReviewedReleaseReceipt{Decision: maat.Decision{Evidence: "fixture-evidence", Time: "2026-01-01T00:00:00Z"}, ScreenCount: 1}, nil
}

func (j *preparedReleaseJournal) RecoverPreparedReleaseIntent(root, expected, attempt string) (maat.ReviewedReleaseReceipt, error) {
	j.recovered = true
	return j.RecordReviewedRelease(root, expected, attempt)
}

func TestReleasePreflightPreparedRecoveryIsExplicit(t *testing.T) {
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory
	})
	journal := &preparedReleaseJournal{}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared = "/fixture", false, "sha256="+strings.Repeat("a", 64), "01234567-89ab-4cde-8fab-0123456789ab", true, true
	if err := maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil); err == nil || journal.recovered {
		t.Fatalf("unconfirmed recovery accepted: %v", err)
	}
	maatPreflightConfirm = true
	var err error
	captureStdStreams(t, func() { err = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if err != nil || !journal.recovered || journal.root != maatPreflightRoot || journal.expected != maatPreflightExpectedReviewDigest || journal.attempt != maatPreflightAttemptID {
		t.Fatalf("recovery binding: %+v err=%v", journal, err)
	}
}

func TestReleasePreflightPreparedRecoveryUsesRealJournal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory
	})
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared = root, true, preflight.ReviewDigest, "01234567-89ab-4cde-8fab-0123456789ab", true, false
	var runErr error
	first, _ := captureStdStreams(t, func() { runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	maatPreflightRecoverPrepared = true
	recovered, _ := captureStdStreams(t, func() { runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	var original, replay map[string]any
	if json.Unmarshal([]byte(first), &original) != nil || json.Unmarshal([]byte(recovered), &replay) != nil || original["decision_evidence"] != replay["decision_evidence"] || original["attempt_id"] != replay["attempt_id"] || replay["replayed"] != true {
		t.Fatalf("recovery receipt mismatch: %s / %s", first, recovered)
	}
	rows, err := journal.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("recovery added a decision: rows=%d err=%v", len(rows), err)
	}
}

func (j *credentialReviewJournal) RecordReviewedCredentials(expected, attempt string) (maat.ReviewedReleaseReceipt, error) {
	j.expected, j.attempt = expected, attempt
	return maat.ReviewedReleaseReceipt{Decision: maat.Decision{Evidence: "fixture-evidence", Time: "2026-01-01T00:00:00Z"}, ScreenCount: 1}, nil
}

func (j *credentialReviewJournal) RecoverPreparedCredentialsIntent(expected, attempt string) (maat.ReviewedReleaseReceipt, error) {
	j.recovered = true
	return j.RecordReviewedCredentials(expected, attempt)
}

func TestCredentialPreflightAttemptReceivesBinding(t *testing.T) {
	oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
	})
	journal := &credentialReviewJournal{}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = true, "sha256="+strings.Repeat("a", 64), "01234567-89ab-4cde-8fab-0123456789ab", true
	var runErr error
	out, _ := captureStdStreams(t, func() { runErr = maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil) })
	if runErr != nil || journal.expected != maatPreflightExpectedReviewDigest || journal.attempt != maatPreflightAttemptID {
		t.Fatalf("credential attempt binding: err=%v journal=%+v", runErr, journal)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt["attempt_id"] != maatPreflightAttemptID || receipt["decision_evidence"] != "fixture-evidence" {
		t.Fatalf("credential receipt %q: %v", out, err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writer
	runErr = maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil)
	os.Stdout = oldStdout
	if runErr == nil || !strings.Contains(runErr.Error(), "same attempt ID") {
		t.Fatalf("unqualified receipt failure: %v", runErr)
	}
	journal.expected = ""
	maatPreflightExpectedReviewDigest = "sha256=bad"
	if err := maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil); err == nil || journal.expected != "" {
		t.Fatalf("invalid binding recorded: %v", err)
	}
}

func TestCredentialPreflightPreparedRecoveryIsExplicit(t *testing.T) {
	oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory := maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared, newMaatDecisionJournal = oldConfirm, oldExpected, oldAttempt, oldJSON, oldRecover, oldFactory
	})
	journal := &credentialReviewJournal{}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, maatPreflightRecoverPrepared = false, "sha256="+strings.Repeat("a", 64), "01234567-89ab-4cde-8fab-0123456789ab", true, true
	if err := maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil); err == nil || journal.recovered {
		t.Fatalf("unconfirmed recovery accepted: %v", err)
	}
	maatPreflightConfirm = true
	var err error
	captureStdStreams(t, func() { err = maatPreflightCredentialsCmd.RunE(maatPreflightCredentialsCmd, nil) })
	if err != nil || !journal.recovered || journal.attempt != maatPreflightAttemptID {
		t.Fatalf("recovery binding: %+v err=%v", journal, err)
	}
}

func TestReleaseReviewSuggestedCommandRequiresRetainedAttempt(t *testing.T) {
	command := releaseReviewRecordCommand("/tmp/project with spaces", "sha256=example")
	if !strings.Contains(command, `--attempt-id "$MAAT_RELEASE_ATTEMPT_ID"`) || !strings.Contains(command, "--expected-review-digest") {
		t.Fatalf("suggested command does not bind the reviewed attempt: %s", command)
	}
}

func (j *releaseReviewJournal) Append(d maat.Decision) error {
	j.decisions = append(j.decisions, d)
	return nil
}
func (j *releaseReviewJournal) Recent(_ int) ([]maat.Decision, error) { return j.decisions, nil }

func TestReleasePreflightReviewedDigestFencesRecording(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "scripts", "build-dmg.sh")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	reviewed, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatJSON, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldJSON, oldFactory
	})
	journal := &releaseReviewJournal{}
	opens := 0
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { opens++; return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatJSON = root, true, true
	flag := maatPreflightReleaseCmd.Flags().Lookup("expected-review-digest")
	oldChanged := flag.Changed
	t.Cleanup(func() { flag.Changed = oldChanged })
	run := func() error {
		var e error
		captureStdStreams(t, func() { e = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
		return e
	}
	maatPreflightExpectedReviewDigest = "sha256=bad"
	if err := run(); err == nil || opens != 0 {
		t.Fatalf("malformed digest opened journal: %v", err)
	}
	maatPreflightExpectedReviewDigest = ""
	flag.Changed = true
	if err := run(); err == nil || opens != 0 {
		t.Fatalf("explicit empty digest opened journal: %v", err)
	}
	flag.Changed = false
	maatPreflightExpectedReviewDigest = reviewed.ReviewDigest
	maatPreflightConfirm = false
	if err := run(); err == nil || opens != 0 {
		t.Fatalf("unconfirmed digest opened journal: %v", err)
	}
	maatPreflightConfirm = true
	other := t.TempDir()
	maatPreflightRoot = other
	if err := run(); err == nil || opens != 0 {
		t.Fatalf("different root recorded: %v", err)
	}
	maatPreflightRoot = root
	if err := os.WriteFile(file, []byte("changed fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "reviewed observation changed") || opens != 0 {
		t.Fatalf("stale review recorded: %v", err)
	}
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil || opens != 1 || len(journal.decisions) != 1 {
		t.Fatalf("matching review did not record: err=%v opens=%d rows=%d", err, opens, len(journal.decisions))
	}
	if journal.decisions[0].SystemOne == nil || !reflect.DeepEqual(*journal.decisions[0].SystemOne, reviewed.Verdict) {
		t.Fatal("recorded verdict differs from reviewed verdict")
	}
	maatPreflightExpectedReviewDigest = ""
	if err := run(); err != nil || len(journal.decisions) != 2 {
		t.Fatalf("legacy fresh confirmation changed: %v", err)
	}
}

func TestReleasePreflightAttemptReplayUsesOriginalReceipt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "scripts", "build-dmg.sh")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
	})
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = root, true, preflight.ReviewDigest, "01234567-89ab-4cde-8fab-0123456789ab", true
	run := func() (string, error) {
		var e error
		out, _ := captureStdStreams(t, func() { e = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
		return out, e
	}
	first, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	replay, err := run()
	var firstReceipt, replayReceipt map[string]any
	if json.Unmarshal([]byte(first), &firstReceipt) != nil || json.Unmarshal([]byte(replay), &replayReceipt) != nil || firstReceipt["replayed"] != false || replayReceipt["replayed"] != true {
		t.Fatalf("replay status missing: first=%s replay=%s", first, replay)
	}
	delete(firstReceipt, "replayed")
	delete(replayReceipt, "replayed")
	if err != nil || !reflect.DeepEqual(firstReceipt, replayReceipt) {
		t.Fatalf("replay differs: %v\nfirst=%s\nreplay=%s", err, first, replay)
	}
	rows, err := journal.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	maatPreflightAttemptID = "01234567-89ab-4cde-8fab-0123456789ac"
	if _, err := run(); err == nil {
		t.Fatal("new attempt accepted changed source")
	}
}

func TestReleasePreflightAttemptOutputFailureReconciles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
	})
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = root, true, preflight.ReviewDigest, "01234567-89ab-4cde-8fab-0123456789ab", true
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writer
	err = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil)
	os.Stdout = oldStdout
	if err == nil || !strings.Contains(err.Error(), "record succeeded") || !strings.Contains(err.Error(), "same attempt ID") {
		t.Fatalf("unqualified output error: %v", err)
	}
	var replayErr error
	captureStdStreams(t, func() { replayErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if replayErr != nil {
		t.Fatal(replayErr)
	}
	rows, err := journal.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReleasePreflightAttemptQuietTextReportsAmbiguityAndOutputFailure(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	oldOutJSON, oldQuiet := output.IsJSON(), output.IsQuiet()
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
		output.SetOutputMode(oldOutJSON, oldQuiet)
	})
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = root, true, preflight.ReviewDigest, "01234567-89ab-4cde-8fab-0123456789ab", false
	first, err := journal.RecordReviewedRelease(root, preflight.ReviewDigest, maatPreflightAttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maat.RecordSystemOne(journal, "legacy", preflight.Verdict); err != nil {
		t.Fatal(err)
	}
	output.SetOutputMode(false, true)
	var runErr error
	out, _ := captureStdStreams(t, func() { runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if runErr != nil || !strings.Contains(out, "ambiguous") || !strings.Contains(out, "matching screens: 2") || !strings.Contains(out, "Recorded at: "+first.Time) {
		t.Fatalf("quiet result=%q err=%v", out, runErr)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writer
	runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil)
	os.Stdout = oldStdout
	if runErr == nil || !strings.Contains(runErr.Error(), "record succeeded") || !strings.Contains(runErr.Error(), "same attempt ID") {
		t.Fatalf("unqualified text output error: %v", runErr)
	}
}

func TestReleasePreflightAttemptJSONReportsOriginalTimeAndAmbiguity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := maat.PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory := maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal
	t.Cleanup(func() {
		maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON, newMaatDecisionJournal = oldRoot, oldConfirm, oldExpected, oldAttempt, oldJSON, oldFactory
	})
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return journal, nil }
	maatPreflightRoot, maatPreflightConfirm, maatPreflightExpectedReviewDigest, maatPreflightAttemptID, maatJSON = root, true, preflight.ReviewDigest, "01234567-89ab-4cde-8fab-0123456789ab", true
	first, err := journal.RecordReviewedRelease(root, preflight.ReviewDigest, maatPreflightAttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maat.RecordSystemOne(journal, "legacy", preflight.Verdict); err != nil {
		t.Fatal(err)
	}
	var runErr error
	raw, _ := captureStdStreams(t, func() { runErr = maatPreflightReleaseCmd.RunE(maatPreflightReleaseCmd, nil) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	var receipt struct {
		RecordedAt      string `json:"recorded_at"`
		ScreenCount     int    `json:"screen_count"`
		ScreenAmbiguous bool   `json:"screen_ambiguous"`
	}
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.RecordedAt != first.Time || receipt.ScreenCount != 2 || !receipt.ScreenAmbiguous {
		t.Fatalf("receipt=%+v", receipt)
	}
}
