package maat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func syntheticCredentialObservation(t *testing.T, output string) ReleaseCredentialPreflight {
	t.Helper()
	old := securityFindIdentity
	securityFindIdentity = func() ([]byte, error) { return []byte(output), nil }
	defer func() { securityFindIdentity = old }()
	p, err := PreflightReleaseCredentials()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func credentialJournal(t *testing.T) *FileDecisionJournal {
	t.Helper()
	return &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "journal.jsonl"), ReleaseIntentAnchor: t.TempDir()}
}

func TestReviewedCredentialsPublicEntryReplaysWithoutNewObservation(t *testing.T) {
	old := securityFindIdentity
	t.Cleanup(func() { securityFindIdentity = old })
	calls := 0
	securityFindIdentity = func() ([]byte, error) { calls++; return []byte(""), nil }
	preflight, err := PreflightReleaseCredentials()
	if err != nil {
		t.Fatal(err)
	}
	j := credentialJournal(t)
	first, err := j.RecordReviewedCredentials(preflight.ReviewDigest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	securityFindIdentity = func() ([]byte, error) { calls++; return nil, fmt.Errorf("unexpected observation on replay") }
	replay, err := j.RecordReviewedCredentials(preflight.ReviewDigest, reviewAttemptOne)
	if err != nil || calls != 2 || first.Replayed || !replay.Replayed || replay.Time != first.Time || replay.Evidence != first.Evidence {
		t.Fatalf("public replay: calls=%d first=%+v replay=%+v err=%v", calls, first, replay, err)
	}
}

func TestReviewedCredentialsReplayAndChangedObservation(t *testing.T) {
	first := syntheticCredentialObservation(t, `  1) AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA "Developer ID Application: Example (9D382WV988)"`)
	changed := syntheticCredentialObservation(t, `  1) BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB "Developer ID Application: Example (9D382WV988)"`)
	if first.ReviewDigest == changed.ReviewDigest {
		t.Fatal("changed observation has same digest")
	}
	j := credentialJournal(t)
	calls := 0
	observe := func() (ReleaseCredentialPreflight, error) { calls++; return first, nil }
	syncFile := func(f *os.File) error { return f.Sync() }
	recorded, err := j.recordReviewedCredentials(first.ReviewDigest, reviewAttemptOne, observe, syncFile)
	if err != nil {
		t.Fatal(err)
	}
	observeChanged := func() (ReleaseCredentialPreflight, error) { calls++; return changed, nil }
	replay, err := j.recordReviewedCredentials(first.ReviewDigest, reviewAttemptOne, observeChanged, syncFile)
	if err != nil || replay.Time != recorded.Time || calls != 1 {
		t.Fatalf("replay=%+v calls=%d err=%v", replay, calls, err)
	}
	if _, err := j.recordReviewedCredentials(first.ReviewDigest, reviewAttemptTwo, observeChanged, syncFile); err == nil {
		t.Fatal("changed observation accepted")
	}
	if _, err := j.recordReviewedCredentials(changed.ReviewDigest, reviewAttemptOne, observeChanged, syncFile); err == nil {
		t.Fatal("changed binding accepted on replay")
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedCredentialsConcurrentAndUncertainReplay(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	j := credentialJournal(t)
	observe := func() (ReleaseCredentialPreflight, error) { return p, nil }
	_, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, observe, func(*os.File) error { return fmt.Errorf("injected sync failure") })
	if err == nil || !strings.Contains(err.Error(), "outcome may be recorded") {
		t.Fatalf("uncertainty not reported: %v", err)
	}
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	receipts := make([]ReviewedReleaseReceipt, n)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			receipts[i], errs[i] = j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, observe, func(f *os.File) error { return f.Sync() })
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil || receipts[i].Time != receipts[0].Time {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedCredentialsRejectsTamperedEvidenceAndCrossDomain(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	root, sourceDigest, j := releaseReviewFixture(t)
	observe := func() (ReleaseCredentialPreflight, error) { return p, nil }
	syncFile := func(f *os.File) error { return f.Sync() }
	if _, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, observe, syncFile); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, sourceDigest, reviewAttemptOne); err == nil {
		t.Fatal("cross-domain attempt reuse accepted")
	}
	rows, err := j.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	rows[0].SystemOne.Subject.Ref = "forged"
	writeReviewRows(t, j.Path, rows)
	if _, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, observe, syncFile); err == nil {
		t.Fatal("tampered evidence accepted")
	}
}

func TestReviewedCredentialsDistinctAttemptsAndMissingSidecar(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	j := credentialJournal(t)
	observe := func() (ReleaseCredentialPreflight, error) { return p, nil }
	syncFile := func(f *os.File) error { return f.Sync() }
	first, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, observe, syncFile)
	if err != nil {
		t.Fatal(err)
	}
	second, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptTwo, observe, syncFile)
	if err != nil || second.Kind != "release review attempt" || second.OriginEvidence != first.Evidence {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	intent := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptTwo+".json")
	if err := os.Remove(intent); err != nil {
		t.Fatal(err)
	}
	if _, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptTwo, observe, syncFile); err == nil {
		t.Fatal("missing sidecar accepted")
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedCredentialsFailsClosedOnObserverFailure(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	j := credentialJournal(t)
	_, err := j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, func() (ReleaseCredentialPreflight, error) {
		return ReleaseCredentialPreflight{}, fmt.Errorf("synthetic observation failed")
	}, func(f *os.File) error { return f.Sync() })
	if err == nil {
		t.Fatal("failed observation accepted")
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}
