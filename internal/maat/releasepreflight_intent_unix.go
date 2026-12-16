//go:build !windows

package maat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// releaseIntent pins an attempt to the journal object before any append. Its
// separate directory survives replacement of the journal's immediate parent.
// Its account-home anchor and access controls, including ACLs, must remain
// retained and trusted. This is a cooperative-writer boundary, not protection
// against an actor able to replace or remove the intent store itself.
type releaseIntent struct {
	Schema          int                  `json:"schema"`
	JournalPathHash string               `json:"journal_path_hash"`
	ParentDevice    uint64               `json:"parent_device"`
	ParentInode     uint64               `json:"parent_inode"`
	JournalDevice   uint64               `json:"journal_device"`
	JournalInode    uint64               `json:"journal_inode"`
	DecisionHash    string               `json:"decision_hash"`
	Attempt         ReleaseReviewAttempt `json:"attempt"`
}

// The operating-system account database, not a mutable HOME environment
// value, supplies the default namespace for attempt identities.
func defaultReleaseIntentAnchor() (string, error) {
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	return releaseIntentAnchorFromAccount(account, err)
}

func releaseIntentAnchorFromAccount(account *user.User, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if account == nil {
		return "", fmt.Errorf("release review: account lookup returned no account")
	}
	if !filepath.IsAbs(account.HomeDir) {
		return "", fmt.Errorf("release review: account home is not absolute")
	}
	return filepath.Join(account.HomeDir, ".sirsi"), nil
}

func (j *pinnedReleaseJournal) bindAttempt(attempt ReleaseReviewAttempt, decision Decision, allowCreate bool) error {
	if err := j.verify(); err != nil {
		return err
	}
	if !filepath.IsAbs(j.intentAnchor) || filepath.Clean(j.intentAnchor) != j.intentAnchor {
		return fmt.Errorf("release review: invalid intent anchor")
	}
	if err := os.MkdirAll(j.intentAnchor, 0700); err != nil {
		return err
	}
	anchorPath, err := filepath.EvalSymlinks(j.intentAnchor)
	if err != nil {
		return err
	}
	if err := syncReleaseDirectoryChain(anchorPath, syncReleaseDirectory); err != nil {
		return err
	}
	anchorFD, err := openAbsoluteDirectory(anchorPath)
	if err != nil {
		return err
	}
	defer unix.Close(anchorFD)
	var anchorStat unix.Stat_t
	if err := unix.Fstat(anchorFD, &anchorStat); err != nil {
		return err
	}
	if anchorStat.Uid != uint32(os.Geteuid()) || anchorStat.Mode&0022 != 0 {
		return fmt.Errorf("release review: intent anchor is not owned and protected against other writers")
	}
	const dirName = ".sirsi-release-review-intents"
	if err := unix.Mkdirat(anchorFD, dirName, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	dirFD, err := unix.Openat(anchorFD, dirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dirFD)
	var dirStat unix.Stat_t
	if err := unix.Fstat(dirFD, &dirStat); err != nil {
		return err
	}
	if dirStat.Uid != uint32(os.Geteuid()) || dirStat.Mode&0077 != 0 {
		return fmt.Errorf("release review: intent directory is not private and owned")
	}
	// Sync both directory entries even if another creator raced us.
	if err := unix.Fsync(dirFD); err != nil {
		return err
	}
	if err := unix.Fsync(anchorFD); err != nil {
		return err
	}
	pathHash := sha256.Sum256([]byte(j.path))
	decisionBytes, err := json.Marshal(decision)
	if err != nil {
		return err
	}
	if decision.releaseRawJSON != "" {
		decisionBytes = []byte(decision.releaseRawJSON)
	}
	decisionHash := sha256.Sum256(decisionBytes)
	binding := releaseIntent{Schema: 1, JournalPathHash: hex.EncodeToString(pathHash[:]), ParentDevice: j.parentDev, ParentInode: j.parentIno, JournalDevice: j.leaf.dev, JournalInode: j.leaf.ino, DecisionHash: hex.EncodeToString(decisionHash[:]), Attempt: attempt}
	raw, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	name := attempt.AttemptID + ".json"
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	var fd int
	created := false
	if allowCreate {
		fd, err = unix.Openat(dirFD, name, flags|unix.O_CREAT|unix.O_EXCL, 0600)
		created = err == nil
		if errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("release review: attempt was previously prepared; reconcile before retry")
		}
	} else {
		fd, err = unix.Openat(dirFD, name, flags, 0)
	}
	if err != nil {
		return fmt.Errorf("release review: open attempt binding: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	identity, err := fstatJournal(fd)
	if err != nil || !isOwnedRegular(identity) || !isPrivateRegular(identity) {
		_ = file.Close()
		return fmt.Errorf("release review: invalid attempt binding file")
	}
	if created {
		n, writeErr := file.Write(raw)
		if writeErr == nil && n != len(raw) {
			writeErr = io.ErrShortWrite
		}
		if writeErr == nil {
			writeErr = file.Sync()
		}
		if writeErr != nil {
			_ = file.Close()
			return fmt.Errorf("release review: attempt binding incomplete; reconcile before retry: %w", writeErr)
		}
	} else {
		if identity.size < 0 || identity.size > 4096 {
			_ = file.Close()
			return fmt.Errorf("release review: invalid attempt binding size")
		}
		got, readErr := io.ReadAll(io.LimitReader(file, 4097))
		if readErr != nil || !bytes.Equal(got, raw) {
			_ = file.Close()
			return fmt.Errorf("release review: attempt binding conflicts with current journal; reconcile before retry")
		}
	}
	// Another creator could have written the same binding without reaching its
	// sync yet. Do not rely on that creator for this caller's durability.
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	named, err := fstatatJournal(dirFD, name)
	actual, statErr := fstatJournal(fd)
	if err != nil || statErr != nil || !actual.same(named) {
		_ = file.Close()
		return fmt.Errorf("release review: attempt binding identity changed")
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := unix.Fsync(dirFD); err != nil {
		return err
	}
	return j.verify()
}
