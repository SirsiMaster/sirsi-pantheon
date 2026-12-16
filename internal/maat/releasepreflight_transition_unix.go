//go:build !windows

package maat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/sys/unix"
)

// verifyRepairTransitionForIntent must run inside withPinnedReleaseJournalMode's
// callback. The caller supplies independently retained exact evidence bytes.
// It establishes only a single observed transition under cooperative locking;
// it neither authorizes replay nor proves a repair returned successfully.
func (j *pinnedReleaseJournal) verifyRepairTransitionForIntent(expectedIntent releaseIntent, observationName string, observationBytes, manifestBytes []byte) error {
	attempt := expectedIntent.Attempt
	fail := func() error { return fmt.Errorf("release review: repair transition evidence invalid or ambiguous") }
	if j == nil || !releaseAttemptIDValid(attempt.AttemptID) || len(observationBytes) > 16384 || len(manifestBytes) > 16384 {
		return fail()
	}
	if err := j.verify(); err != nil {
		return err
	}
	// Require canonical paths without symlink ancestors, including the intent anchor.
	if !filepath.IsAbs(j.path) || filepath.Clean(j.path) != j.path || !filepath.IsAbs(j.intentAnchor) || filepath.Clean(j.intentAnchor) != j.intentAnchor {
		return fail()
	}
	parent, err := openAbsoluteDirectory(filepath.Dir(j.path))
	if err != nil {
		return fail()
	}
	defer unix.Close(parent)
	pstat, err := fstatJournal(parent)
	if err != nil || pstat.dev != j.parentDev || pstat.ino != j.parentIno {
		return fail()
	}
	var obs repairTransitionObservation
	if json.Unmarshal(observationBytes, &obs) != nil {
		return fail()
	}
	canonical, err := json.Marshal(obs)
	if err != nil || !bytes.Equal(canonical, observationBytes) || obs.Version != 1 || obs.Kind != "pre_publication_transition_observation" || obs.ManifestSHA256 != repairDigest(manifestBytes) {
		return fail()
	}
	prefix := j.base + ".repair-observation-v1-"
	if !strings.HasPrefix(observationName, prefix) {
		return fail()
	}
	suffix := strings.TrimPrefix(observationName, prefix)
	if len(suffix) != 24 {
		return fail()
	}
	if _, err = hex.DecodeString(suffix); err != nil || strings.ToLower(suffix) != suffix {
		return fail()
	}
	if obs.ManifestName != j.base+".repair-manifest-v1-"+suffix {
		return fail()
	}
	b, observationID, e := transitionRead(parent, observationName, 16384)
	if e != nil || !bytes.Equal(b, observationBytes) {
		return fail()
	}
	b, manifestID, e := transitionRead(parent, obs.ManifestName, 16384)
	if e != nil || !bytes.Equal(b, manifestBytes) {
		return fail()
	}
	var m repairTransitionManifest
	if json.Unmarshal(manifestBytes, &m) != nil {
		return fail()
	}
	canonical, err = json.Marshal(m)
	if err != nil || !bytes.Equal(canonical, manifestBytes) {
		return fail()
	}
	if m.Version != 1 || m.ParentPath != filepath.Dir(j.path) || m.JournalName != j.base || m.Parent.Device != pstat.dev || m.Parent.Inode != pstat.ino || m.Parent.UID != pstat.uid || m.Parent.Mode != pstat.mode || m.Backup.Name != j.base+".invalid-backup-"+suffix || m.Replacement.Name != j.base || m.Source.Name != "" || m.RemovedCount < 1 || m.RetainedCount < 1 {
		return fail()
	}
	backup, backupID, err := transitionRead(parent, m.Backup.Name, maxAppendOnceJournalBytes)
	if err != nil || repairIdentity(backupID) != m.Backup.Identity || m.Backup.SHA256 != repairDigest(backup) || m.Source.SHA256 != m.Backup.SHA256 || m.Source.Identity.Size != int64(len(backup)) {
		return fail()
	}
	source := m.Source.Identity
	if source.Device == 0 || source.Inode == 0 || source.UID != uint32(os.Geteuid()) || source.Mode&unix.S_IFMT != unix.S_IFREG || source.Mode&0077 != 0 || source.Links != 1 || source.Device == m.Replacement.Identity.Device && source.Inode == m.Replacement.Identity.Inode {
		return fail()
	}
	valid, removed, retained := partitionDecisionJournal(backup)
	if removed != m.RemovedCount || retained != m.RetainedCount || m.Replacement.Identity.Size != int64(len(valid)) || m.Replacement.SHA256 != repairDigest(valid) {
		return fail()
	}
	current, currentID, err := transitionRead(parent, j.base, maxAppendOnceJournalBytes)
	if err != nil {
		return fail()
	}
	replacement := m.Replacement.Identity
	if currentID.dev != replacement.Device || currentID.ino != replacement.Inode || currentID.uid != replacement.UID || currentID.mode != replacement.Mode || currentID.nlink != replacement.Links || !bytes.HasPrefix(current, valid) || len(current) > 0 && current[len(current)-1] != '\n' {
		return fail()
	}
	// read() enforces the journal's strict line and size limits and verifies its pin.
	rows, size, err := j.read()
	if err != nil || size != int64(len(current)) {
		return fail()
	}
	for _, line := range bytes.Split(current, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) != 0 && !transitionUniqueJSON(line) {
			return fail()
		}
	}
	tail := current[len(valid):]
	if len(tail) > 0 {
		reconstructed, invalid, _ := partitionDecisionJournal(tail)
		if invalid != 0 || !bytes.Equal(reconstructed, tail) {
			return fail()
		}
	}
	anchor, err := openAbsoluteDirectory(j.intentAnchor)
	if err != nil {
		return fail()
	}
	defer unix.Close(anchor)
	var st unix.Stat_t
	if unix.Fstat(anchor, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		return fail()
	}
	dir, err := unix.Openat(anchor, ".sirsi-release-review-intents", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail()
	}
	defer unix.Close(dir)
	if unix.Fstat(dir, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0077 != 0 {
		return fail()
	}
	anchorID, err := fstatJournal(anchor)
	if err != nil {
		return fail()
	}
	dirID, err := fstatJournal(dir)
	if err != nil {
		return fail()
	}
	intentBytes, intentID, err := transitionRead(dir, attempt.AttemptID+".json", 384*1024)
	if err != nil {
		return fail()
	}
	var intent releaseIntent
	if json.Unmarshal(intentBytes, &intent) != nil {
		return fail()
	}
	canonical, err = json.Marshal(intent)
	canonical = append(canonical, '\n')
	expectedBytes, expectedErr := json.Marshal(expectedIntent)
	expectedBytes = append(expectedBytes, '\n')
	pathHash := sha256.Sum256([]byte(j.path))
	decisionHash := sha256.Sum256(intent.DecisionBytes)
	if err != nil || expectedErr != nil || !bytes.Equal(expectedBytes, intentBytes) || !bytes.Equal(canonical, intentBytes) || intent.Schema != 2 || intent.Attempt != attempt || intent.ParentDevice != j.parentDev || intent.ParentInode != j.parentIno || intent.JournalDevice != source.Device || intent.JournalInode != source.Inode || intent.JournalPathHash != hex.EncodeToString(pathHash[:]) || len(intent.DecisionBytes) == 0 || len(intent.DecisionBytes) >= 256*1024-1 || intent.DecisionHash != hex.EncodeToString(decisionHash[:]) {
		return fail()
	}
	var decision Decision
	if json.Unmarshal(intent.DecisionBytes, &decision) != nil || validateDecision(decision) != nil || decision.ReleaseReview == nil || *decision.ReleaseReview != attempt || attempt.validate(decision) != nil {
		return fail()
	}
	count := 0
	for _, row := range rows {
		if row.Evidence == "release-review-attempt:"+attempt.AttemptID && (row.ReleaseReview == nil || row.ReleaseReview.AttemptID != attempt.AttemptID || row.Kind != "release review attempt") {
			return fail()
		}
		if row.ReleaseReview != nil && row.ReleaseReview.AttemptID == attempt.AttemptID {
			count++
			if *row.ReleaseReview != attempt || !bytes.Equal([]byte(row.releaseRawJSON), intent.DecisionBytes) {
				return fail()
			}
		}
	}
	if count != 1 {
		return fail()
	}
	// Recheck all retained names and bytes at the end of the locked observation.
	for _, item := range []struct {
		name string
		data []byte
		id   journalObjectIdentity
	}{{m.Backup.Name, backup, backupID}, {j.base, current, currentID}} {
		if err := verifyNamedRepairBytes(parent, item.name, item.id, item.data); err != nil {
			return fail()
		}
	}
	for _, item := range []struct {
		name string
		data []byte
		id   journalObjectIdentity
	}{
		{observationName, observationBytes, observationID}, {obs.ManifestName, manifestBytes, manifestID},
	} {
		if verifyNamedRepairBytes(parent, item.name, item.id, item.data) != nil {
			return fail()
		}
	}
	if verifyNamedRepairBytes(dir, attempt.AttemptID+".json", intentID, intentBytes) != nil {
		return fail()
	}
	anchorAgain, err := openAbsoluteDirectory(j.intentAnchor)
	if err != nil {
		return fail()
	}
	anchorNow, e1 := fstatJournal(anchorAgain)
	dirNow, e2 := fstatatJournal(anchorAgain, ".sirsi-release-review-intents")
	_ = unix.Close(anchorAgain)
	if e1 != nil || e2 != nil || anchorNow.dev != anchorID.dev || anchorNow.ino != anchorID.ino || anchorNow.uid != anchorID.uid || anchorNow.mode != anchorID.mode || dirNow.dev != dirID.dev || dirNow.ino != dirID.ino || dirNow.uid != dirID.uid || dirNow.mode != dirID.mode {
		return fail()
	}

	return j.verify()
}

func transitionRead(parent int, name string, limit int64) ([]byte, journalObjectIdentity, error) {
	var zero journalObjectIdentity
	if name == "" || name == "." || filepath.Base(name) != name {
		return nil, zero, fmt.Errorf("invalid leaf")
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, zero, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	id, err := fstatJournal(fd)
	if err != nil || !isOwnedRegular(id) || !isPrivateRegular(id) || id.size < 0 || id.size > limit {
		return nil, zero, fmt.Errorf("invalid object")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) != id.size {
		return nil, zero, fmt.Errorf("invalid bytes")
	}
	after, e1 := fstatJournal(fd)
	named, e2 := fstatatJournal(parent, name)
	if e1 != nil || e2 != nil || !id.same(after) || !id.same(named) {
		return nil, zero, fmt.Errorf("object changed")
	}
	return b, id, nil
}

// Reject duplicate object keys, including case-folded aliases and nested keys:
// encoding/json matches struct fields case-insensitively.
func transitionUniqueJSON(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func() error
	value = func() error {
		token, err := d.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := make(map[string]bool)
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("ambiguous object")
				}
				name = transitionFoldName(name)
				if seen[name] {
					return fmt.Errorf("ambiguous object")
				}
				seen[name] = true
				if err := value(); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("invalid object")
			}
			return nil
		case '[':
			for d.More() {
				if err := value(); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("invalid array")
			}
			return nil
		default:
			return fmt.Errorf("invalid value")
		}
	}
	if value() != nil {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

// Match encoding/json's Unicode simple-fold equivalence rather than only
// lowercasing: some Unicode folds have more than two equivalent runes.
func transitionFoldName(name string) string {
	return strings.Map(func(r rune) rune {
		for next := unicode.SimpleFold(r); next > r; next = unicode.SimpleFold(next) {
			r = next
		}
		return r
	}, name)
}
