package maat

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const reviewAttemptOne = "01234567-89ab-4cde-8fab-0123456789ab"
const reviewAttemptTwo = "01234567-89ab-4cde-8fab-0123456789ac"

func releaseReviewFixture(t *testing.T) (string, string, *FileDecisionJournal) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "build-dmg.sh"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, p.ReviewDigest, &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
}

func TestReviewedReleaseAttemptConcurrentReplay(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	const n = 8
	decisions := make([]ReviewedReleaseReceipt, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			decisions[i], errs[i] = j.RecordReviewedRelease(root, digest, reviewAttemptOne)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
		if decisions[i].Time != decisions[0].Time || decisions[i].Evidence != decisions[0].Evidence {
			t.Fatalf("caller %d got different receipt", i)
		}
	}
	rows, err := j.Recent(50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if rows[0].ReleaseReview == nil || rows[0].ReleaseReview.ReviewDigest != digest {
		t.Fatal("review binding missing")
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "build-dmg.sh"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	replay, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil || replay.Time != decisions[0].Time {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err == nil {
		t.Fatal("new attempt recorded changed source")
	}
	if _, err := j.RecordReviewedRelease(root, "sha256="+repeatHex('b'), reviewAttemptOne); err == nil {
		t.Fatal("conflicting replay accepted")
	}
}

func repeatHex(c byte) string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

func TestReviewedReleaseDistinctAttemptsShareScreen(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	first, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	second, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo)
	if err != nil {
		t.Fatal(err)
	}
	if first.Kind != "system one screen" || second.Kind != "release review attempt" || second.OriginEvidence != first.Evidence {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	rows, err := j.Recent(50)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	replay, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo)
	if err != nil || replay.Time != second.Time {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
}

func TestReviewedReleaseRefusesIncompleteJournal(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if err := os.WriteFile(j.Path, []byte(`{"incomplete":`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("incomplete journal accepted")
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || string(raw) != `{"incomplete":` {
		t.Fatalf("journal changed: %q %v", raw, err)
	}
}

func TestReviewedReleaseLegacyAndAmbiguousScreens(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	original, err := RecordSystemOne(j, "legacy", preflight.Verdict)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Kind != "release review attempt" || attempt.OriginEvidence != original.Evidence {
		t.Fatalf("attempt=%+v", attempt)
	}
	if _, err := RecordSystemOne(j, "another legacy", preflight.Verdict); err != nil {
		t.Fatal(err)
	}
	replay, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil || replay.ScreenCount != 2 || replay.Time != attempt.Time {
		t.Fatalf("ambiguous replay=%+v err=%v", replay, err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err == nil {
		t.Fatal("ambiguous screen accepted")
	}
	rows, err := j.Recent(50)
	if err != nil || len(rows) != 3 {
		t.Fatalf("unexpected history change: rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedReleaseRejectsCrossRootReplay(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(other, digest, reviewAttemptOne); err == nil {
		t.Fatal("cross-root replay accepted")
	}
	rows, err := j.Recent(50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("unexpected history change: rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedReleaseRejectsInconsistentStoredBinding(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	forged := "sha256=" + repeatHex('a')
	raw = []byte(strings.Replace(string(raw), digest, forged, 1))
	if err := os.WriteFile(j.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, forged, reviewAttemptOne); err == nil {
		t.Fatal("inconsistent screen binding accepted")
	}
	after, err := os.ReadFile(j.Path)
	if err != nil || string(after) != string(raw) {
		t.Fatalf("journal changed: %v", err)
	}
}

func TestReleaseAppendFits(t *testing.T) {
	for _, tc := range []struct {
		size   int64
		record int
		want   bool
	}{
		{0, 1, true}, {maxAppendOnceJournalBytes - 2, 1, true}, {maxAppendOnceJournalBytes - 1, 1, false},
		{0, 256*1024 - 2, true}, {0, 256*1024 - 1, false}, {-1, 1, false}, {0, -1, false},
	} {
		if got := releaseAppendFits(tc.size, tc.record) == nil; got != tc.want {
			t.Errorf("size=%d record=%d got=%v", tc.size, tc.record, got)
		}
	}
}

func TestReviewedReleaseRejectsInconsistentScreenEnvelope(t *testing.T) {
	for _, field := range []string{"resource", "assessed", "affected", "determination", "why"} {
		for _, both := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-both-%t", field, both), func(t *testing.T) {
				root, digest, j := releaseReviewFixture(t)
				if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
					t.Fatal(err)
				}
				if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err != nil {
					t.Fatal(err)
				}
				rows, err := j.Recent(20)
				if err != nil {
					t.Fatal(err)
				}
				for i := range rows {
					if rows[i].Kind != "system one screen" && !(both && rows[i].Kind == "release review attempt") {
						continue
					}
					switch field {
					case "resource":
						rows[i].Resource = "wrong"
					case "assessed":
						rows[i].Assessed = "wrong"
					case "affected":
						rows[i].Affected = "wrong"
					case "determination":
						rows[i].Determination = "wrong"
					case "why":
						rows[i].Why = "wrong"
					}
				}
				writeReviewRows(t, j.Path, rows)
				before, _ := os.ReadFile(j.Path)
				if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err == nil {
					t.Fatal("inconsistent envelope accepted")
				}
				after, _ := os.ReadFile(j.Path)
				if string(after) != string(before) {
					t.Fatal("history changed")
				}
			})
		}
	}
}

func writeReviewRows(t *testing.T, path string, rows []Decision) {
	t.Helper()
	var b []byte
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, raw...)
		b = append(b, '\n')
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReviewedReleaseRejectsMissingBindingAndEvidenceCollision(t *testing.T) {
	t.Run("missing binding", func(t *testing.T) {
		root, digest, j := releaseReviewFixture(t)
		if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
			t.Fatal(err)
		}
		if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err != nil {
			t.Fatal(err)
		}
		rows, err := j.Recent(20)
		if err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			if rows[i].Kind == "release review attempt" {
				rows[i].ReleaseReview = nil
			}
		}
		writeReviewRows(t, j.Path, rows)
		before, _ := os.ReadFile(j.Path)
		if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptTwo); err == nil {
			t.Fatal("missing binding accepted")
		}
		after, _ := os.ReadFile(j.Path)
		if string(after) != string(before) {
			t.Fatal("history changed")
		}
	})
	t.Run("cross-kind collision", func(t *testing.T) {
		root, digest, j := releaseReviewFixture(t)
		if err := j.Append(Decision{Kind: "reservation", Requester: "fixture", Assessed: "fixture", Determination: "grant", Why: "fixture", Evidence: "release-review-attempt:" + reviewAttemptOne}); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(j.Path)
		if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
			t.Fatal("evidence collision accepted")
		}
		after, _ := os.ReadFile(j.Path)
		if string(after) != string(before) {
			t.Fatal("history changed")
		}
	})
}

func TestReviewedReleaseCrossProcessReplay(t *testing.T) {
	if os.Getenv("SIRSI_REVIEW_TEST_CHILD") == "1" {
		j := &FileDecisionJournal{Path: os.Getenv("SIRSI_REVIEW_TEST_JOURNAL"), ReleaseIntentAnchor: os.Getenv("SIRSI_REVIEW_TEST_ANCHOR")}
		if _, err := j.RecordReviewedRelease(os.Getenv("SIRSI_REVIEW_TEST_ROOT"), os.Getenv("SIRSI_REVIEW_TEST_DIGEST"), reviewAttemptOne); err != nil {
			t.Fatal(err)
		}
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("recording is unavailable on Windows")
	}
	root, digest, j := releaseReviewFixture(t)
	commands := make([]*exec.Cmd, 2)
	for i := range commands {
		commands[i] = exec.Command(os.Args[0], "-test.run=^TestReviewedReleaseCrossProcessReplay$", "-test.count=1")
		commands[i].Env = append(os.Environ(), "SIRSI_REVIEW_TEST_CHILD=1", "SIRSI_REVIEW_TEST_ROOT="+root, "SIRSI_REVIEW_TEST_DIGEST="+digest, "SIRSI_REVIEW_TEST_JOURNAL="+j.Path, "SIRSI_REVIEW_TEST_ANCHOR="+j.ReleaseIntentAnchor)
		if err := commands[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child failed: %v", err)
		}
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedReleasePostAppendSyncFailureRetainsAttempt(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	_, err := j.recordReviewedRelease(root, digest, reviewAttemptOne, func(*os.File) error { return fmt.Errorf("injected sync failure") })
	if err == nil || !strings.Contains(err.Error(), "outcome may be recorded") || !strings.Contains(err.Error(), "same attempt ID") {
		t.Fatalf("unqualified result: %v", err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	replay, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil || replay.Time != rows[0].Time {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	rows, err = j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("replay appended: rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedReleaseReconcilesLegacyDuplicate(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	first, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSystemOne(j, "legacy", preflight.Verdict); err != nil {
		t.Fatal(err)
	}
	replay, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil || replay.ScreenCount != 2 || replay.Time != first.Time {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}
