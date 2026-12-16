package maat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ReleaseReviewAttempt identifies one local request to record an observation.
// RootBinding is a digest of the canonical root, not the path itself.
type ReleaseReviewAttempt struct {
	Schema       int    `json:"schema"`
	AttemptID    string `json:"attempt_id"`
	ReviewDigest string `json:"review_digest"`
	RootBinding  string `json:"root_binding"`
}

func releaseReviewHash(s string) bool {
	if !strings.HasPrefix(s, "sha256=") || len(s) != 71 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s[7:])
	return err == nil
}

func releaseAttemptIDValid(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (a *ReleaseReviewAttempt) validate(d Decision) error {
	if a.Schema != 1 || !releaseAttemptIDValid(a.AttemptID) || !releaseReviewHash(a.ReviewDigest) || !releaseReviewHash(a.RootBinding) {
		return fmt.Errorf("invalid attempt binding")
	}
	switch d.Kind {
	case "system one screen":
		if d.SystemOne == nil {
			return fmt.Errorf("missing screen")
		}
	case "release review attempt":
		if d.SystemOne != nil || !strings.HasPrefix(d.OriginEvidence, "maat-system-one:sha256=") || d.Evidence != "release-review-attempt:"+a.AttemptID {
			return fmt.Errorf("invalid screen reference")
		}
	default:
		return fmt.Errorf("invalid decision kind")
	}
	return nil
}

type captureScreen struct{ decision Decision }

func (c *captureScreen) Append(d Decision) error        { c.decision = d; return nil }
func (c *captureScreen) Recent(int) ([]Decision, error) { return nil, nil }

// ReviewedReleaseReceipt reports the attempt and a point-in-time count of
// canonical screens sharing its verdict evidence. A count above one is
// ambiguous for consumers that require a unique screen.
type ReviewedReleaseReceipt struct {
	Decision
	ScreenCount int
	Replayed    bool
}

// RecordReviewedRelease records at most one decision per attempt. A replay
// returns the original record even if the source subsequently changed. A new
// attempt reobserves and checks its digest before appending. The caller must
// retain the attempt ID and binding before invocation to reconcile uncertainty.
func (j *FileDecisionJournal) RecordReviewedRelease(root, expected, attemptID string) (ReviewedReleaseReceipt, error) {
	return j.recordReviewedRelease(root, expected, attemptID, func(f *os.File) error { return f.Sync() })
}

func (j *FileDecisionJournal) recordReviewedRelease(root, expected, attemptID string, syncJournal func(*os.File) error) (ReviewedReleaseReceipt, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: invalid request binding")
	}
	sum := sha256.Sum256([]byte("sirsi.maat.release-root.v1\x00" + root))
	return j.recordReviewedObservation(expected, attemptID, "sha256="+hex.EncodeToString(sum[:]), "sirsi maat preflight release", func() (string, MaatVerdict, error) {
		p, err := PreflightReleaseContract(root)
		if err != nil {
			return "", MaatVerdict{}, err
		}
		if p.Root != root {
			return "", MaatVerdict{}, fmt.Errorf("release review: root changed")
		}
		return p.ReviewDigest, p.Verdict, nil
	}, func(rows []Decision, d Decision) error { return verifyReviewScreen(rows, d, root, expected, false) }, syncJournal)
}

// RecordReviewedCredentials durably records the reviewed public observation.
// Replay verifies retained evidence without re-observing the host.
func (j *FileDecisionJournal) RecordReviewedCredentials(expected, attemptID string) (ReviewedReleaseReceipt, error) {
	return j.recordReviewedCredentials(expected, attemptID, PreflightReleaseCredentials, func(f *os.File) error { return f.Sync() })
}

func (j *FileDecisionJournal) recordReviewedCredentials(expected, attemptID string, observe func() (ReleaseCredentialPreflight, error), syncJournal func(*os.File) error) (ReviewedReleaseReceipt, error) {
	sum := sha256.Sum256([]byte("sirsi.maat.credential-observation.v1"))
	return j.recordReviewedObservation(expected, attemptID, "sha256="+hex.EncodeToString(sum[:]), "sirsi maat preflight credentials", func() (string, MaatVerdict, error) {
		p, err := observe()
		if err != nil {
			return "", MaatVerdict{}, err
		}
		digest, err := credentialReviewDigest(p.Fingerprint, p.Verdict)
		if err != nil || p.ReviewDigest != digest {
			return "", MaatVerdict{}, fmt.Errorf("credential review: invalid observation binding")
		}
		return digest, p.Verdict, nil
	}, func(rows []Decision, d Decision) error { return verifyReviewScreen(rows, d, "", expected, true) }, syncJournal)
}

func (j *FileDecisionJournal) recordReviewedObservation(expected, attemptID, rootBinding, requester string, observe func() (string, MaatVerdict, error), verify func([]Decision, Decision) error, syncJournal func(*os.File) error) (ReviewedReleaseReceipt, error) {
	return j.recordReviewedObservationWithHook(expected, attemptID, rootBinding, requester, observe, verify, syncJournal, nil)
}

func (j *FileDecisionJournal) recordReviewedObservationWithHook(expected, attemptID, rootBinding, requester string, observe func() (string, MaatVerdict, error), verify func([]Decision, Decision) error, syncJournal func(*os.File) error, prepared func()) (ReviewedReleaseReceipt, error) {
	if runtime.GOOS == "windows" {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: idempotent recording is unavailable on this platform")
	}
	if j == nil || strings.TrimSpace(j.Path) == "" {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: empty journal path")
	}
	if !releaseReviewHash(rootBinding) || !releaseReviewHash(expected) || !releaseAttemptIDValid(attemptID) {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: invalid request binding")
	}
	binding := ReleaseReviewAttempt{Schema: 1, AttemptID: attemptID, ReviewDigest: expected, RootBinding: rootBinding}
	var result Decision
	var screenCount int
	var replayed bool
	mayBeRecorded := false
	anchor := j.ReleaseIntentAnchor
	if anchor == "" {
		defaultAnchor, err := defaultReleaseIntentAnchor()
		if err != nil {
			return ReviewedReleaseReceipt{}, fmt.Errorf("release review: resolve intent anchor: %w", err)
		}
		anchor = defaultAnchor
	}
	err := withPinnedReleaseJournal(j.Path, anchor, func(pinned *pinnedReleaseJournal) error {
		rows, existingSize, err := pinned.read()
		if err != nil {
			return err
		}
		attempts := 0
		for _, row := range rows {
			if row.Evidence == "release-review-attempt:"+attemptID && (row.Kind != "release review attempt" || row.ReleaseReview == nil || row.ReleaseReview.AttemptID != attemptID) {
				return fmt.Errorf("release review: attempt evidence collision")
			}
			if row.ReleaseReview == nil || row.ReleaseReview.AttemptID != attemptID {
				continue
			}
			attempts++
			if *row.ReleaseReview != binding {
				return fmt.Errorf("release review: attempt binding conflict")
			}
			result = row
		}
		if attempts > 1 {
			return fmt.Errorf("release review: duplicate attempt history")
		}
		if attempts == 1 {
			mayBeRecorded = true
			replayed = true
			if err := verify(rows, result); err != nil {
				return err
			}
			if err := pinned.bindAttempt(binding, result, false); err != nil {
				return err
			}
			screenCount = countReviewScreens(rows, result)
			return pinned.sync(syncJournal)
		}
		observedDigest, verdict, err := observe()
		if err != nil {
			return err
		}
		if observedDigest != expected {
			return fmt.Errorf("release review: reviewed observation changed")
		}
		capture := &captureScreen{}
		screen, err := RecordSystemOne(capture, requester, verdict)
		if err != nil {
			return err
		}
		priorScreens := 0
		for _, row := range rows {
			if row.Kind == "system one screen" && row.Evidence == screen.Evidence {
				priorScreens++
				old, _ := json.Marshal(row.SystemOne)
				now, _ := json.Marshal(screen.SystemOne)
				if string(old) != string(now) {
					return fmt.Errorf("release review: inconsistent existing screen")
				}
			}
		}
		if priorScreens > 1 {
			return fmt.Errorf("release review: ambiguous existing screen")
		}
		if priorScreens == 0 {
			screen.ReleaseReview = &binding
			result = screen
		} else {
			result = Decision{Kind: "release review attempt", Requester: requester, Resource: screen.Resource, Assessed: screen.Assessed, Affected: screen.Affected, Determination: screen.Determination, Why: screen.Why, Evidence: "release-review-attempt:" + attemptID, OriginEvidence: screen.Evidence, ReleaseReview: &binding}
		}
		if err := normalizeDecision(&result); err != nil {
			return err
		}
		candidate := append(append([]Decision(nil), rows...), result)
		if err := verify(candidate, result); err != nil {
			return err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if err := releaseAppendFits(existingSize, len(encoded)); err != nil {
			return err
		}
		mayBeRecorded = true // preparation can leave a sidecar even when it returns an error
		if err := pinned.bindAttempt(binding, result, true); err != nil {
			return err
		}
		if prepared != nil {
			prepared()
		}
		if err := pinned.append(append(encoded, '\n')); err != nil {
			return fmt.Errorf("release review: append outcome unknown: %w", err)
		}
		retained, _, err := pinned.read()
		if err != nil {
			return err
		}
		count := 0
		for _, row := range retained {
			if row.ReleaseReview != nil && row.ReleaseReview.AttemptID == attemptID {
				count++
				if *row.ReleaseReview != binding {
					return fmt.Errorf("release review: readback binding conflict")
				}
				if row.releaseRawJSON != string(encoded) {
					return fmt.Errorf("release review: readback payload conflict")
				}
			}
		}
		if count != 1 {
			return fmt.Errorf("release review: readback attempt count %d", count)
		}
		if err := verify(retained, result); err != nil {
			return err
		}
		screenCount = countReviewScreens(retained, result)
		return pinned.sync(syncJournal)
	})
	if err != nil {
		if mayBeRecorded {
			return ReviewedReleaseReceipt{}, fmt.Errorf("release review: outcome may be recorded or the attempt may be prepared; retain the same attempt ID and reconcile journal and intent before any retry: %w", err)
		}
		return ReviewedReleaseReceipt{}, err
	}
	return ReviewedReleaseReceipt{Decision: result, ScreenCount: screenCount, Replayed: replayed}, nil
}

// RecoverPreparedReleaseIntent recovers a v2 prepared intent using its retained bytes.
// Legacy v1 intents require independently retained bytes through RecoverPreparedRelease.
func (j *FileDecisionJournal) RecoverPreparedReleaseIntent(root, expected, attemptID string) (ReviewedReleaseReceipt, error) {
	return j.RecoverPreparedRelease(root, expected, attemptID, nil)
}

// RecoverPreparedRelease uses independently retained exact decision bytes, including for v1 intents.
func (j *FileDecisionJournal) RecoverPreparedRelease(root, expected, attemptID string, decisionBytes []byte) (ReviewedReleaseReceipt, error) {
	return j.recoverPreparedObservation(root, expected, attemptID, decisionBytes, false)
}

// RecoverPreparedCredentialsIntent recovers a v2 credential intent without observing the host again.
func (j *FileDecisionJournal) RecoverPreparedCredentialsIntent(expected, attemptID string) (ReviewedReleaseReceipt, error) {
	return j.recoverPreparedObservation("", expected, attemptID, nil, true)
}

// RecoverPreparedCredentials accepts separately retained bytes, including for a v1 intent.
func (j *FileDecisionJournal) RecoverPreparedCredentials(expected, attemptID string, decisionBytes []byte) (ReviewedReleaseReceipt, error) {
	return j.recoverPreparedObservation("", expected, attemptID, decisionBytes, true)
}

func (j *FileDecisionJournal) recoverPreparedObservation(root, expected, attemptID string, decisionBytes []byte, credential bool) (ReviewedReleaseReceipt, error) {
	if j == nil || strings.TrimSpace(j.Path) == "" || (!credential && (!filepath.IsAbs(root) || filepath.Clean(root) != root)) || !releaseReviewHash(expected) || !releaseAttemptIDValid(attemptID) {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: invalid recovery binding")
	}
	domain := "sirsi.maat.release-root.v1\x00" + root
	requester := "sirsi maat preflight release"
	if credential {
		domain = "sirsi.maat.credential-observation.v1"
		requester = "sirsi maat preflight credentials"
	}
	sum := sha256.Sum256([]byte(domain))
	binding := ReleaseReviewAttempt{Schema: 1, AttemptID: attemptID, ReviewDigest: expected, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	anchor := j.ReleaseIntentAnchor
	var err error
	if anchor == "" {
		anchor, err = defaultReleaseIntentAnchor()
		if err != nil {
			return ReviewedReleaseReceipt{}, err
		}
	}
	var receipt ReviewedReleaseReceipt
	appendAttempted := false
	err = withPinnedReleaseJournalMode(j.Path, anchor, false, func(p *pinnedReleaseJournal) error {
		rows, size, err := p.read()
		if err != nil {
			return err
		}
		if decisionBytes == nil {
			decisionBytes, err = p.intentAttempt(binding, nil, false)
			if err != nil {
				return err
			}
		}
		var decision Decision
		if err := json.Unmarshal(decisionBytes, &decision); err != nil {
			return fmt.Errorf("release review: invalid recovery decision: %w", err)
		}
		canonical, err := json.Marshal(decision)
		if err != nil || string(canonical) != string(decisionBytes) {
			return fmt.Errorf("release review: recovery decision bytes are not canonical")
		}
		if err := validateDecision(decision); err != nil {
			return err
		}
		if decision.ReleaseReview == nil || *decision.ReleaseReview != binding || decision.Requester != requester {
			return fmt.Errorf("release review: recovery decision binding conflict")
		}
		if err := p.bindAttempt(binding, decision, false); err != nil {
			return err
		}
		found := false
		for _, row := range rows {
			if row.Evidence == "release-review-attempt:"+attemptID && (row.ReleaseReview == nil || row.ReleaseReview.AttemptID != attemptID) {
				return fmt.Errorf("release review: attempt evidence collision")
			}
			if row.ReleaseReview != nil && row.ReleaseReview.AttemptID == attemptID {
				if found || row.releaseRawJSON != string(decisionBytes) {
					return fmt.Errorf("release review: conflicting attempt history")
				}
				found = true
			}
		}
		candidate := rows
		if !found {
			candidate = append(append([]Decision(nil), rows...), decision)
		}
		if err := verifyReviewScreen(candidate, decision, root, expected, credential); err != nil {
			return err
		}
		if countReviewScreens(candidate, decision) != 1 {
			return fmt.Errorf("release review: ambiguous recovery screen")
		}
		if !found {
			if err := releaseAppendFits(size, len(decisionBytes)); err != nil {
				return err
			}
			appendAttempted = true
			if err := p.append(append(append([]byte(nil), decisionBytes...), '\n')); err != nil {
				return fmt.Errorf("release review: append outcome unknown: %w", err)
			}
			retained, _, err := p.read()
			if err != nil {
				return err
			}
			count := 0
			for _, row := range retained {
				if row.ReleaseReview != nil && row.ReleaseReview.AttemptID == attemptID {
					count++
					if row.releaseRawJSON != string(decisionBytes) {
						return fmt.Errorf("release review: readback conflict")
					}
				}
			}
			if count != 1 {
				return fmt.Errorf("release review: readback attempt count %d", count)
			}
		}
		if err := p.sync(func(f *os.File) error { return f.Sync() }); err != nil {
			return err
		}
		receipt = ReviewedReleaseReceipt{Decision: decision, ScreenCount: 1, Replayed: found}
		return nil
	})
	if err != nil {
		if appendAttempted {
			return ReviewedReleaseReceipt{}, fmt.Errorf("release review: recovery append outcome unknown; retain evidence and reconcile: %w", err)
		}
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: recovery refused before append: %w", err)
	}
	return receipt, nil
}

func countReviewScreens(rows []Decision, attempt Decision) int {
	evidence := attempt.Evidence
	if attempt.Kind == "release review attempt" {
		evidence = attempt.OriginEvidence
	}
	count := 0
	for _, row := range rows {
		if row.Kind == "system one screen" && row.Evidence == evidence {
			count++
		}
	}
	return count
}

func releaseAppendFits(existingSize int64, recordSize int) error {
	if existingSize < 0 || existingSize > maxAppendOnceJournalBytes || recordSize < 0 || recordSize >= 256*1024-1 {
		return fmt.Errorf("release review: record exceeds strict lookup limit")
	}
	if int64(recordSize)+1 > maxAppendOnceJournalBytes-existingSize {
		return fmt.Errorf("release review: journal would exceed strict lookup limit")
	}
	return nil
}

func verifyReviewScreen(rows []Decision, attempt Decision, root, expected string, credential bool) error {
	evidence := attempt.Evidence
	if attempt.Kind == "release review attempt" {
		evidence = attempt.OriginEvidence
	}
	count := 0
	evidenceCount := 0
	for _, row := range rows {
		if row.Evidence == evidence {
			evidenceCount++
		}
		if row.Kind == "system one screen" && row.Evidence == evidence && row.SystemOne != nil {
			raw, err := json.Marshal(row.SystemOne)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			if evidence != "maat-system-one:sha256="+hex.EncodeToString(sum[:]) {
				return fmt.Errorf("release review: screen evidence mismatch")
			}
			v := row.SystemOne
			canonical, err := RecordSystemOne(&captureScreen{}, "sirsi maat preflight release", *v)
			if err != nil {
				return err
			}
			if row.Resource != canonical.Resource || row.Assessed != canonical.Assessed || row.Affected != canonical.Affected || row.Determination != canonical.Determination || row.Why != canonical.Why {
				return fmt.Errorf("release review: screen fields differ from its verdict")
			}
			var digest string
			if credential {
				const prefix = "release-credentials:sha256="
				if v.Subject.Kind != "host" || v.Subject.Repo != "local-macos" || v.Subject.Ref != "release-credential-readiness" || v.Subject.Boundary != "delivery" || !strings.HasPrefix(v.Subject.HeadSHA, prefix) {
					return fmt.Errorf("credential review: unexpected screen subject")
				}
				fingerprint := "sha256=" + strings.TrimPrefix(v.Subject.HeadSHA, prefix)
				if !releaseReviewHash(fingerprint) {
					return fmt.Errorf("credential review: invalid screen fingerprint")
				}
				digest, err = credentialReviewDigest(fingerprint, *v)
			} else {
				const prefix = "release-contract:sha256="
				if v.Subject.Kind != "commit" || v.Subject.Repo != filepath.Base(root) || v.Subject.Ref != "release-artifact-contract" || v.Subject.Boundary != "delivery" || !strings.HasPrefix(v.Subject.HeadSHA, prefix) {
					return fmt.Errorf("release review: unexpected screen subject")
				}
				fingerprint := "sha256=" + strings.TrimPrefix(v.Subject.HeadSHA, prefix)
				if !releaseReviewHash(fingerprint) {
					return fmt.Errorf("release review: invalid screen fingerprint")
				}
				digest, err = releaseReviewDigest(ReleaseContractPreflight{Root: root, Fingerprint: fingerprint, Verdict: *v})
			}
			if err != nil || digest != expected {
				return fmt.Errorf("release review: screen binding mismatch")
			}

			if attempt.Kind == "release review attempt" && (attempt.Resource != row.Resource || attempt.Assessed != row.Assessed || attempt.Affected != row.Affected || attempt.Determination != row.Determination || attempt.Why != row.Why) {
				return fmt.Errorf("release review: attempt and screen fields differ")
			}
			count++
		}
	}
	if count == 0 || evidenceCount != count {
		return fmt.Errorf("release review: screen history is missing or ambiguous")
	}
	return nil
}
