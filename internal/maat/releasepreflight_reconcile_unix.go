//go:build !windows

package maat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ReconcileRepairedReleaseIntent confirms an already recorded attempt survived
// one verified repair. The caller must independently retain and trust the exact
// observation and manifest bytes: files found beside the journal alone are not
// independent evidence. This neither observes the release nor appends a decision.
func (j *FileDecisionJournal) ReconcileRepairedReleaseIntent(root, expected, attemptID, observationName string, observationBytes, manifestBytes []byte) (ReviewedReleaseReceipt, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: invalid root")
	}
	return j.reconcileRepairedIntent(root, expected, attemptID, observationName, observationBytes, manifestBytes, false)
}

// ReconcileRepairedCredentialsIntent has the same independent evidence trust
// requirement as ReconcileRepairedReleaseIntent, for a credential observation.
func (j *FileDecisionJournal) ReconcileRepairedCredentialsIntent(expected, attemptID, observationName string, observationBytes, manifestBytes []byte) (ReviewedReleaseReceipt, error) {
	return j.reconcileRepairedIntent("", expected, attemptID, observationName, observationBytes, manifestBytes, true)
}

type reconciledReleaseBinding struct {
	Schema            int           `json:"schema"`
	Kind              string        `json:"kind"`
	Intent            releaseIntent `json:"intent"`
	ObservationName   string        `json:"observation_name"`
	ObservationSHA256 string        `json:"observation_sha256"`
	ManifestSHA256    string        `json:"manifest_sha256"`
	JournalDevice     uint64        `json:"journal_device"`
	JournalInode      uint64        `json:"journal_inode"`
}

func (j *FileDecisionJournal) reconcileRepairedIntent(root, expected, attemptID, observationName string, observationBytes, manifestBytes []byte, credential bool) (ReviewedReleaseReceipt, error) {
	if j == nil || strings.TrimSpace(j.Path) == "" || !releaseReviewHash(expected) || !releaseAttemptIDValid(attemptID) || len(observationBytes) == 0 || len(manifestBytes) == 0 {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: invalid reconciliation binding")
	}
	domain, requester := "sirsi.maat.release-root.v1\x00"+root, "sirsi maat preflight release"
	if credential {
		domain, requester = "sirsi.maat.credential-observation.v1", "sirsi maat preflight credentials"
	}
	sum := sha256.Sum256([]byte(domain))
	attempt := ReleaseReviewAttempt{Schema: 1, AttemptID: attemptID, ReviewDigest: expected, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	anchor := j.ReleaseIntentAnchor
	if anchor == "" {
		var err error
		anchor, err = defaultReleaseIntentAnchor()
		if err != nil {
			return ReviewedReleaseReceipt{}, err
		}
	}
	var result ReviewedReleaseReceipt
	err := withPinnedReleaseJournalMode(j.Path, anchor, false, func(p *pinnedReleaseJournal) error {
		var intent releaseIntent
		decisionBytes, err := p.inspectRepairedAttempt(attempt, func(i releaseIntent) error {
			intent = i
			return p.verifyRepairTransitionForIntent(i, observationName, observationBytes, manifestBytes)
		})
		if err != nil {
			return err
		}
		var decision Decision
		if json.Unmarshal(decisionBytes, &decision) != nil || validateDecision(decision) != nil || decision.ReleaseReview == nil || *decision.ReleaseReview != attempt || decision.Requester != requester {
			return fmt.Errorf("release review: invalid retained decision binding")
		}
		canonical, err := json.Marshal(decision)
		if err != nil || !bytes.Equal(canonical, decisionBytes) {
			return fmt.Errorf("release review: noncanonical retained decision")
		}
		rows, _, err := p.read()
		if err != nil {
			return err
		}
		if err = verifyReviewScreen(rows, decision, root, expected, credential); err != nil {
			return err
		}
		if countReviewScreens(rows, decision) != 1 {
			return fmt.Errorf("release review: ambiguous screen")
		}
		binding := reconciledReleaseBinding{Schema: 1, Kind: "pre_final_reconciliation_observation", Intent: intent, ObservationName: observationName, ObservationSHA256: repairDigest(observationBytes), ManifestSHA256: repairDigest(manifestBytes), JournalDevice: p.leaf.dev, JournalInode: p.leaf.ino}
		raw, err := json.Marshal(binding)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		_, err = p.storeReconciledReceipt(attemptID, raw)
		if err != nil {
			return err
		}
		// Recheck evidence even after publication: a failed check leaves a receipt
		// whose existence alone never authorizes success on a subsequent retry.
		if err = p.verifyRepairTransitionForIntent(intent, observationName, observationBytes, manifestBytes); err != nil {
			return err
		}
		if err = p.sync(func(f *os.File) error { return f.Sync() }); err != nil {
			return err
		}
		// The decision was already present before the repair; even the first
		// reconciliation is a replay of that observation, not a new review.
		result = ReviewedReleaseReceipt{Decision: decision, ScreenCount: 1, Replayed: true}
		return nil
	})
	if err != nil {
		return ReviewedReleaseReceipt{}, fmt.Errorf("release review: reconciliation outcome may be incomplete; preserve the same evidence, attempt and any staged or final receipt for inspection: %w", err)
	}
	return result, nil
}

func (j *pinnedReleaseJournal) storeReconciledReceipt(attemptID string, raw []byte) (bool, error) {
	anchor, err := openAbsoluteDirectory(j.intentAnchor)
	if err != nil {
		return false, err
	}
	defer unix.Close(anchor)
	var st unix.Stat_t
	if unix.Fstat(anchor, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		return false, fmt.Errorf("release review: unsafe receipt anchor")
	}
	dir, err := unix.Openat(anchor, ".sirsi-release-review-intents", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	defer unix.Close(dir)
	if unix.Fstat(dir, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0077 != 0 {
		return false, fmt.Errorf("release review: unsafe receipt directory")
	}
	anchorID, err := fstatJournal(anchor)
	if err != nil {
		return false, err
	}
	dirID, err := fstatJournal(dir)
	if err != nil {
		return false, err
	}
	name := attemptID + ".reconciliation-observation-v1.json"
	_, _, err = transitionRead(dir, name, int64(len(raw)))
	created := false
	if err != nil {
		if !os.IsNotExist(err) {
			return false, err
		}
		if err = publishRepairEvidence(dir, name, raw, nil); err != nil {
			return false, err
		}
		created = true
	}
	if err = unix.Fsync(dir); err != nil {
		return false, err
	}
	if err = unix.Fsync(anchor); err != nil {
		return false, err
	}
	got, _, err := transitionRead(dir, name, int64(len(raw)))
	if err != nil || !bytes.Equal(got, raw) {
		return false, fmt.Errorf("release review: receipt conflict or incomplete publication")
	}
	again, err := openAbsoluteDirectory(j.intentAnchor)
	if err != nil {
		return false, err
	}
	defer unix.Close(again)
	now, e1 := fstatJournal(again)
	named, e2 := fstatatJournal(again, ".sirsi-release-review-intents")
	if e1 != nil || e2 != nil || now.dev != anchorID.dev || now.ino != anchorID.ino || now.uid != anchorID.uid || now.mode != anchorID.mode || named.dev != dirID.dev || named.ino != dirID.ino || named.uid != dirID.uid || named.mode != dirID.mode {
		return false, fmt.Errorf("release review: receipt directory changed")
	}
	return !created, j.verify()
}
