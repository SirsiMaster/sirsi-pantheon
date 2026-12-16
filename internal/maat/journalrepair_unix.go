//go:build !windows

package maat

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// journalRepairBeforeInstall is a narrow test seam for the last substitution
// boundary. Production leaves it empty; the repair retains the parent and
// source descriptors, then checks the governed name immediately before the
// descriptor-relative rename.
var journalRepairBeforeInstall = func() {}

// Adversarial tests may replace or mutate the installed name before readback.
var journalRepairAfterInstall = func() {}

// Adversarial tests may replace the named parent after its lock is acquired.
var journalRepairAfterLock = func() {}

// Adversarial tests may mutate a synced backup before its readback.
var journalRepairBeforeBackupReadback = func() {}

// journalRepairBeforeSourceRevalidation lets the adversarial tests mutate the
// same open inode after the first read. The subsequent retained-descriptor
// reread must refuse that case even when size and pathname are unchanged.
var journalRepairBeforeSourceRevalidation = func() {}

type journalObjectIdentity struct {
	dev   uint64
	ino   uint64
	uid   uint32
	mode  uint32
	nlink uint64
	size  int64
}

func journalIdentity(stat *unix.Stat_t) journalObjectIdentity {
	return journalObjectIdentity{
		dev: uint64(stat.Dev), ino: stat.Ino, uid: stat.Uid, mode: uint32(stat.Mode),
		nlink: uint64(stat.Nlink), size: stat.Size,
	}
}

func (identity journalObjectIdentity) same(other journalObjectIdentity) bool {
	return identity.dev == other.dev && identity.ino == other.ino && identity.uid == other.uid && identity.mode == other.mode && identity.nlink == other.nlink && identity.size == other.size
}

func isPrivateRegular(identity journalObjectIdentity) bool {
	return identity.mode&unix.S_IFMT == unix.S_IFREG && identity.nlink == 1 && identity.mode&0o077 == 0
}

func isOwnedRegular(identity journalObjectIdentity) bool {
	return identity.mode&unix.S_IFMT == unix.S_IFREG && identity.nlink == 1 && identity.uid == uint32(os.Geteuid())
}

// journalLockWait bounds how long a writer waits for another local writer.
// The flock is released by the kernel when its holder dies, so a leftover
// zero-byte lock file is never "stale"; the only way to see it held is a live
// writer, and holders keep it for one append+fsync (or a readback scan of a
// large journal), i.e. milliseconds. A non-waiting try-lock turned that
// overlap into a spurious failure. Tests lower it to 0 to assert refusal.
var journalLockWait = 3 * time.Second

// flockWithin retries a non-blocking exclusive flock with jitter until wait elapses.
func flockWithin(fd int, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err != unix.EWOULDBLOCK && err != unix.EINTR {
			return err
		}
		if !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(time.Duration(5+time.Now().UnixNano()%20) * time.Millisecond) // jitter de-syncs waiters
	}
}

func withJournalMutationLock(path string, fn func() error) error {
	return withJournalMutationLockAt(path, func(_ int, _ string) error { return fn() })
}

func withJournalMutationLockAt(path string, fn func(parentFD int, base string) error) error {
	parentFD, _, base, err := openJournalParent(path)
	if err != nil {
		return err
	}
	defer unix.Close(parentFD)
	lockFD, err := openJournalMutationLockAt(parentFD, "."+base+".lock", unix.Openat)
	if err != nil {
		return fmt.Errorf("maat decision journal: open mutation lock: %w", err)
	}
	defer unix.Close(lockFD)
	lockIdentity, err := fstatJournal(lockFD)
	if err != nil {
		return fmt.Errorf("maat decision journal: inspect mutation lock: %w", err)
	}
	if !isPrivateRegular(lockIdentity) || lockIdentity.uid != uint32(os.Geteuid()) {
		return fmt.Errorf("maat decision journal: mutation lock is not an owned private singly-linked regular file")
	}
	if err := flockWithin(lockFD, journalLockWait); err != nil {
		return fmt.Errorf("maat decision journal: another local write or repair is in progress; retry after it finishes")
	}
	defer func() { _ = unix.Flock(lockFD, unix.LOCK_UN) }()
	return fn(parentFD, base)
}

// openJournalMutationLockAt avoids Darwin's concurrent openat(O_CREAT) without
// O_EXCL first-create failure. Only EEXIST transitions to one open of the
// existing named leaf without creation. Every other error is returned as-is.
func openJournalMutationLockAt(parentFD int, name string, openat func(int, string, int, uint32) (int, error)) (int, error) {
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := openat(parentFD, name, flags|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err == nil {
		return fd, err
	}
	if !errors.Is(err, unix.EEXIST) {
		return -1, err
	}
	return openat(parentFD, name, flags, 0)
}

func repairInvalidRecords(j *FileDecisionJournal) (JournalRepairReceipt, error) {
	if j == nil || strings.TrimSpace(j.Path) == "" {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: empty path")
	}
	returnReceipt := JournalRepairReceipt{}
	err := withJournalMutationLockAt(j.Path, func(parentFD int, base string) error {
		journalRepairAfterLock()
		if err := verifyRepairParent(j.Path, parentFD); err != nil {
			return fmt.Errorf("maat decision journal: parent changed after mutation lock; no repair performed")
		}
		receipt, err := repairInvalidRecordsLocked(parentFD, filepath.Dir(filepath.Clean(j.Path)), base)
		returnReceipt = receipt
		return err
	})
	return returnReceipt, err
}

func verifyRepairParent(path string, lockedFD int) error {
	checkFD, _, _, err := openJournalParent(path)
	if err != nil {
		return err
	}
	defer unix.Close(checkFD)
	locked, lockErr := fstatJournal(lockedFD)
	named, nameErr := fstatJournal(checkFD)
	if lockErr != nil || nameErr != nil || locked.dev != named.dev || locked.ino != named.ino {
		return fmt.Errorf("journal parent identity changed")
	}
	return nil
}

func repairInvalidRecordsLocked(parentFD int, parentPath, base string) (result JournalRepairReceipt, resultErr error) {
	installedForOutcome := false
	defer func() {
		if installedForOutcome && resultErr != nil {
			resultErr = fmt.Errorf("maat decision journal: post-install outcome uncertain: %w", resultErr)
		}
	}()
	sourceFD, err := unix.Openat(parentFD, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ENOENT {
			return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: no journal exists to repair")
		}
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: open repair source: %w", err)
	}
	source := os.NewFile(uintptr(sourceFD), base)
	defer source.Close()
	beforeStat, err := fstatJournal(sourceFD)
	if err != nil {
		return JournalRepairReceipt{}, err
	}
	// A confirmed repair may tighten an owned, singly-linked regular legacy
	// journal through its retained descriptor. This is the only pre-rebuild
	// mutation: it never follows a pathname, never widens permissions, and
	// refuses a different owner, symlink, hard link, or non-regular object.
	if !isOwnedRegular(beforeStat) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: repair source is not an owned singly-linked regular file")
	}
	if beforeStat.mode&0o077 != 0 {
		if err := unix.Fchmod(sourceFD, 0o600); err != nil {
			return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: tighten legacy journal permissions: %w", err)
		}
		if err := unix.Fsync(sourceFD); err != nil {
			return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: sync tightened legacy journal permissions: %w", err)
		}
		beforeStat, err = fstatJournal(sourceFD)
		if err != nil {
			return JournalRepairReceipt{}, err
		}
	}
	if !isPrivateRegular(beforeStat) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: repair source is not a private singly-linked regular file")
	}
	raw, err := io.ReadAll(source)
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: read repair source: %w", err)
	}
	valid, invalid, retained := partitionDecisionJournal(raw)
	if invalid == 0 {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: no invalid records need repair")
	}

	backupFD, backupName, err := createJournalLeaf(parentFD, base+".invalid-backup-")
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: create preserved backup: %w", err)
	}
	backup := os.NewFile(uintptr(backupFD), backupName)
	backupKept := false
	defer func() {
		_ = backup.Close()
		if !backupKept {
			_ = unix.Unlinkat(parentFD, backupName, 0)
		}
	}()
	if err := writeAllFile(backup, raw); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: write preserved backup: %w", err)
	}
	if err := backup.Sync(); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: sync preserved backup: %w", err)
	}
	// Once synced, keep even a failed readback for investigation rather than
	// silently removing a possibly useful preserved copy.
	backupKept = true
	journalRepairBeforeBackupReadback()
	backupIdentity, err := fstatJournal(backupFD)
	if err != nil || !isPrivateRegular(backupIdentity) || backupIdentity.uid != uint32(os.Geteuid()) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: synced backup identity invalid; name %s may have moved or been replaced, and directory durability is uncertain", filepath.Join(parentPath, backupName))
	}
	backupReadFD, err := unix.Openat(parentFD, backupName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: synced backup readback failed; name %s may have moved or been replaced, and directory durability is uncertain: %w", filepath.Join(parentPath, backupName), err)
	}
	backupRead := os.NewFile(uintptr(backupReadFD), backupName)
	openedBackup, openErr := fstatJournal(backupReadFD)
	backupBytes, readErr := io.ReadAll(io.LimitReader(backupRead, int64(len(raw))+1))
	afterBackup, afterErr := fstatJournal(backupReadFD)
	namedBackup, nameErr := fstatatJournal(parentFD, backupName)
	closeErr := backupRead.Close()
	if openErr != nil || readErr != nil || afterErr != nil || nameErr != nil || closeErr != nil || !backupIdentity.same(openedBackup) || !backupIdentity.same(afterBackup) || !backupIdentity.same(namedBackup) || !bytes.Equal(backupBytes, raw) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: backup readback mismatch at %s; the original backup name may have moved or been replaced, and directory durability is uncertain", filepath.Join(parentPath, backupName))
	}
	if err := unix.Fsync(parentFD); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: backup written at %s but directory sync failed; its durability is uncertain: %w", filepath.Join(parentPath, backupName), err)
	}

	replacementFD, replacementName, err := createJournalLeaf(parentFD, base+".repair-")
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: create replacement: %w", err)
	}
	replacement := os.NewFile(uintptr(replacementFD), replacementName)
	replacementInstalled := false
	defer func() {
		_ = replacement.Close()
		if !replacementInstalled {
			_ = unix.Unlinkat(parentFD, replacementName, 0)
		}
	}()
	if err := writeAllFile(replacement, valid); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: write replacement: %w", err)
	}
	if err := replacement.Sync(); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: sync replacement: %w", err)
	}
	replacementIdentity, err := fstatJournal(replacementFD)
	if err != nil || !isPrivateRegular(replacementIdentity) || replacementIdentity.uid != uint32(os.Geteuid()) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement identity is invalid")
	}
	if err := unix.Fsync(parentFD); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: sync replacement directory: %w", err)
	}

	parentIdentity, err := fstatJournal(parentFD)
	if err != nil {
		return JournalRepairReceipt{}, err
	}
	manifest := repairTransitionManifest{
		Version: 1, ParentPath: parentPath, JournalName: base,
		Parent:       repairIdentity(parentIdentity),
		Source:       repairArtifact{Identity: repairIdentity(beforeStat), SHA256: repairDigest(raw)},
		Backup:       repairArtifact{Name: backupName, Identity: repairIdentity(backupIdentity), SHA256: repairDigest(raw)},
		Replacement:  repairArtifact{Name: base, Identity: repairIdentity(replacementIdentity), SHA256: repairDigest(valid)},
		RemovedCount: invalid, RetainedCount: retained,
	}
	manifestName := base + ".repair-manifest-v1-" + strings.TrimPrefix(backupName, base+".invalid-backup-")
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return JournalRepairReceipt{}, err
	}
	var manifestIdentity journalObjectIdentity
	if err = publishRepairEvidence(parentFD, manifestName, manifestBytes, &manifestIdentity); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: prepare repair manifest; backup %s preserved: %w", filepath.Join(parentPath, backupName), err)
	}

	// Re-read through the retained source descriptor. This catches same-inode,
	// same-size content edits after the first read, while the mutation lock
	// serializes current Pantheon appenders through the final rename.
	journalRepairBeforeSourceRevalidation()
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: rewind source before install: %w", err)
	}
	currentBytes, err := io.ReadAll(source)
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: reread source before install: %w", err)
	}
	afterStat, err := fstatJournal(sourceFD)
	if err != nil {
		return JournalRepairReceipt{}, err
	}
	if !beforeStat.same(afterStat) || !bytes.Equal(raw, currentBytes) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: source changed during repair; original was preserved at %s and no replacement was installed", filepath.Join(parentPath, backupName))
	}

	journalRepairBeforeInstall()
	if err := verifyRepairParent(filepath.Join(parentPath, base), parentFD); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: parent changed before install; no replacement installed; backup name %s was created under the formerly locked parent", backupName)
	}
	nameStat, err := fstatatJournal(parentFD, base)
	if err != nil || !beforeStat.same(nameStat) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: governed journal name changed during repair; original was preserved at %s and no replacement was installed", filepath.Join(parentPath, backupName))
	}
	if err := unix.Renameat(parentFD, replacementName, parentFD, base); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: install replacement: %w", err)
	}
	replacementInstalled = true
	installedForOutcome = true
	journalRepairAfterInstall()
	if err := unix.Fsync(parentFD); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement installed but parent sync failed; preserve and inspect backup %s: %w", filepath.Join(parentPath, backupName), err)
	}
	installed, err := fstatatJournal(parentFD, base)
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement installed but named readback failed; preserve and inspect backup %s: %w", filepath.Join(parentPath, backupName), err)
	}
	if !replacementIdentity.same(installed) || !isPrivateRegular(installed) || installed.uid != uint32(os.Geteuid()) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: installed replacement identity is invalid; preserve and inspect backup %s", filepath.Join(parentPath, backupName))
	}
	installedFD, err := unix.Openat(parentFD, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement installed but readback failed; preserve and inspect backup %s: %w", filepath.Join(parentPath, backupName), err)
	}
	installedFile := os.NewFile(uintptr(installedFD), base)
	defer installedFile.Close()
	opened, err := fstatJournal(installedFD)
	if err != nil || !replacementIdentity.same(opened) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: installed replacement changed before readback; preserve and inspect backup %s", filepath.Join(parentPath, backupName))
	}
	installedBytes, err := io.ReadAll(io.LimitReader(installedFile, int64(len(valid))+1))
	if err != nil || !bytes.Equal(installedBytes, valid) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: installed replacement bytes differ; preserve and inspect backup %s", filepath.Join(parentPath, backupName))
	}
	afterRead, readErr := fstatJournal(installedFD)
	namedAfterRead, nameErr := fstatatJournal(parentFD, base)
	if readErr != nil || nameErr != nil || !replacementIdentity.same(afterRead) || !replacementIdentity.same(namedAfterRead) {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: installed replacement changed during readback; preserve and inspect backup %s", filepath.Join(parentPath, backupName))
	}
	if invalidAfter, retainedAfter := strictJournalBytes(installedBytes); invalidAfter != 0 || retainedAfter != retained {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement did not pass strict verification; preserve and inspect backup %s", filepath.Join(parentPath, backupName))
	}
	if err := verifyRepairParent(filepath.Join(parentPath, base), parentFD); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement was installed but parent path changed; backup name %s was created under the formerly locked parent", backupName)
	}
	journalRepairBeforeObservation()
	if err := verifyRepairTransition(parentFD, parentPath, base, source, backup, replacement, beforeStat, backupIdentity, replacementIdentity, raw, valid, backupName, manifestName, manifestIdentity, manifestBytes); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement installed; provenance uncertain; preserve backup %s and manifest %s: %w", filepath.Join(parentPath, backupName), filepath.Join(parentPath, manifestName), err)
	}
	observationName := base + ".repair-observation-v1-" + strings.TrimPrefix(backupName, base+".invalid-backup-")
	observationBytes, err := json.Marshal(repairTransitionObservation{Kind: "pre_publication_transition_observation", Version: 1, ManifestName: manifestName, ManifestSHA256: repairDigest(manifestBytes)})
	if err != nil {
		return JournalRepairReceipt{}, err
	}
	if err := publishRepairEvidence(parentFD, observationName, observationBytes, nil); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: replacement installed; provenance observation publication uncertain; preserve backup %s, manifest %s and any observation %s: %w", filepath.Join(parentPath, backupName), filepath.Join(parentPath, manifestName), filepath.Join(parentPath, observationName), err)
	}
	if err := verifyRepairTransition(parentFD, parentPath, base, source, backup, replacement, beforeStat, backupIdentity, replacementIdentity, raw, valid, backupName, manifestName, manifestIdentity, manifestBytes); err != nil {
		return JournalRepairReceipt{}, fmt.Errorf("maat decision journal: observation published but transition changed; provenance uncertain; preserve backup %s, manifest %s and observation %s: %w", backupName, manifestName, observationName, err)
	}
	digest := sha256.Sum256(raw)
	return JournalRepairReceipt{
		BackupPath: filepath.Join(parentPath, backupName), ManifestPath: filepath.Join(parentPath, manifestName), ObservationPath: filepath.Join(parentPath, observationName), OriginalDigest: fmt.Sprintf("sha256:%x", digest), RemovedCount: invalid, RetainedCount: retained,
	}, nil
}

func openJournalParent(path string) (int, string, string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return -1, "", "", fmt.Errorf("maat decision journal: path must be absolute")
	}
	parent, base := filepath.Dir(clean), filepath.Base(clean)
	if base == "." || base == string(filepath.Separator) || strings.TrimSpace(base) == "" {
		return -1, "", "", fmt.Errorf("maat decision journal: invalid leaf")
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", "", fmt.Errorf("maat decision journal: open retained parent: %w", err)
	}
	return fd, parent, base, nil
}

func createJournalLeaf(parentFD int, prefix string) (int, string, error) {
	for attempt := 0; attempt < 32; attempt++ {
		var random [12]byte
		if _, err := rand.Read(random[:]); err != nil {
			return -1, "", err
		}
		name := prefix + hex.EncodeToString(random[:])
		fd, err := unix.Openat(parentFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err == unix.EEXIST {
			continue
		}
		if err != nil {
			return -1, "", err
		}
		identity, statErr := fstatJournal(fd)
		if statErr != nil || !isPrivateRegular(identity) {
			_ = unix.Close(fd)
			_ = unix.Unlinkat(parentFD, name, 0)
			if statErr != nil {
				return -1, "", statErr
			}
			return -1, "", fmt.Errorf("created object identity is invalid")
		}
		return fd, name, nil
	}
	return -1, "", fmt.Errorf("could not allocate create-only journal leaf")
}

func fstatJournal(fd int) (journalObjectIdentity, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return journalObjectIdentity{}, fmt.Errorf("maat decision journal: stat retained object: %w", err)
	}
	return journalIdentity(&stat), nil
}

func fstatatJournal(parentFD int, name string) (journalObjectIdentity, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(parentFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return journalObjectIdentity{}, err
	}
	return journalIdentity(&stat), nil
}

func writeAllFile(file *os.File, data []byte) error {
	for len(data) > 0 {
		n, err := file.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func partitionDecisionJournal(raw []byte) (valid []byte, invalid, retained int) {
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var decision Decision
		if err := json.Unmarshal([]byte(trimmed), &decision); err != nil || validateDecision(decision) != nil {
			invalid++
			continue
		}
		valid = append(valid, line...)
		valid = append(valid, '\n')
		retained++
	}
	return valid, invalid, retained
}

func strictJournalBytes(raw []byte) (invalid, retained int) {
	_, invalid, retained = partitionDecisionJournal(raw)
	return invalid, retained
}
