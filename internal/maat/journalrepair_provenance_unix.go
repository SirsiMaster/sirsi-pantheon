//go:build !windows

package maat

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The manifest and observation describe a transition checked before the
// observation was published. A published observation can survive an error or
// crash and does not attest to API success or post-publication checks. A
// consumer must independently revalidate every binding and current state;
// neither record alone authorizes reconciliation of an older attempt.
type repairObject struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	UID    uint32 `json:"uid"`
	Mode   uint32 `json:"mode"`
	Links  uint64 `json:"links"`
	Size   int64  `json:"size"`
}
type repairArtifact struct {
	Name     string       `json:"name,omitempty"`
	Identity repairObject `json:"identity"`
	SHA256   string       `json:"sha256"`
}
type repairTransitionManifest struct {
	Version       int            `json:"version"`
	ParentPath    string         `json:"parent_path"`
	JournalName   string         `json:"journal_name"`
	Parent        repairObject   `json:"parent"`
	Source        repairArtifact `json:"source"`
	Backup        repairArtifact `json:"backup"`
	Replacement   repairArtifact `json:"replacement"`
	RemovedCount  int            `json:"removed_count"`
	RetainedCount int            `json:"retained_count"`
}
type repairTransitionObservation struct {
	Kind           string `json:"kind"`
	Version        int    `json:"version"`
	ManifestName   string `json:"manifest_name"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

func repairIdentity(i journalObjectIdentity) repairObject {
	return repairObject{i.dev, i.ino, i.uid, i.mode, i.nlink, i.size}
}
func repairDigest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

var journalRepairBeforeObservation = func() {}

// Fault injection remains local to isolated package tests.
var journalRepairEvidenceHook = func(string, string) error { return nil }

// Publish only fully written and synced bytes at the create-only final name.
// A failed publication retains its staging file and any linked final name.
func publishRepairEvidence(parent int, name string, data []byte, published *journalObjectIdentity) error {
	fd, staging, err := createJournalLeaf(parent, name+".staged-")
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), staging)
	defer f.Close()
	if err = writeAllFile(f, data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	identity, err := fstatJournal(fd)
	if err != nil || !isOwnedRegular(identity) || !isPrivateRegular(identity) {
		return fmt.Errorf("invalid evidence identity: %v", err)
	}
	if err = verifyNamedRepairBytes(parent, staging, identity, data); err != nil {
		return err
	}
	if err = journalRepairEvidenceHook(name, "before-link"); err != nil {
		return err
	}
	if err = unix.Linkat(parent, staging, parent, name, 0); err != nil {
		return fmt.Errorf("create-only evidence link: %w", err)
	}
	if err = journalRepairEvidenceHook(name, "after-link"); err != nil {
		return err
	}
	if err = unix.Unlinkat(parent, staging, 0); err != nil {
		return err
	}
	if err = unix.Fsync(parent); err != nil {
		return err
	}
	if err = journalRepairEvidenceHook(name, "after-sync"); err != nil {
		return err
	}
	if err = verifyNamedRepairBytes(parent, name, identity, data); err != nil {
		return err
	}
	if published != nil {
		*published = identity
	}
	return nil
}

func verifyNamedRepairBytes(parent int, name string, expected journalObjectIdentity, data []byte) error {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	before, e1 := fstatJournal(fd)
	b, e2 := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
	after, e3 := fstatJournal(fd)
	named, e4 := fstatatJournal(parent, name)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || !expected.same(before) || !expected.same(after) || !expected.same(named) || !bytes.Equal(b, data) {
		return fmt.Errorf("evidence %s identity or bytes changed", name)
	}
	return nil
}

func verifyRepairTransition(parent int, parentPath, base string, source, backup, replacement *os.File, original, backupID, replacementID journalObjectIdentity, raw, valid []byte, backupName, manifestName string, manifestID journalObjectIdentity, manifest []byte) error {
	if err := verifyRepairParent(filepath.Join(parentPath, base), parent); err != nil {
		return err
	}
	// The original name was replaced; its retained descriptor must still refer to
	// the same unlinked source and contain the original bytes.
	now, err := fstatJournal(int(source.Fd()))
	if err != nil || now.dev != original.dev || now.ino != original.ino || now.uid != original.uid || now.mode != original.mode || now.size != original.size || now.nlink != 0 {
		return fmt.Errorf("source descriptor changed")
	}
	if _, err = source.Seek(0, io.SeekStart); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(source, int64(len(raw))+1))
	if err != nil || !bytes.Equal(b, raw) {
		return fmt.Errorf("source bytes changed")
	}
	for _, v := range []struct {
		f    *os.File
		name string
		id   journalObjectIdentity
		data []byte
	}{{backup, backupName, backupID, raw}, {replacement, base, replacementID, valid}} {
		retained, e := fstatJournal(int(v.f.Fd()))
		if e != nil || !v.id.same(retained) {
			return fmt.Errorf("retained %s changed", v.name)
		}
		if e = verifyNamedRepairBytes(parent, v.name, v.id, v.data); e != nil {
			return e
		}
	}
	fd, err := unix.Openat(parent, manifestName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	id, err := fstatJournal(fd)
	if err != nil || !manifestID.same(id) || !isOwnedRegular(id) || !isPrivateRegular(id) {
		return fmt.Errorf("manifest identity invalid")
	}
	return verifyNamedRepairBytes(parent, manifestName, id, manifest)
}
