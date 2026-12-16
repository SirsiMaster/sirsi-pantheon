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
	DecisionBytes   []byte               `json:"decision_bytes,omitempty"`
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
	_, err := j.intentAttempt(attempt, &decision, allowCreate)
	return err
}

func (j *pinnedReleaseJournal) intentAttempt(attempt ReleaseReviewAttempt, decision *Decision, allowCreate bool) (result []byte, retErr error) {
	return j.intentAttemptChecked(attempt, decision, allowCreate, nil)
}

// inspectRepairedAttempt reads the original v2 intent under the journal lock.
// The caller must validate the repair transition before returning from verify;
// this inspection does not itself create a durable reconciliation or permit
// ordinary replay against the replacement journal.
func (j *pinnedReleaseJournal) inspectRepairedAttempt(attempt ReleaseReviewAttempt, verify func(releaseIntent) error) ([]byte, error) {
	if verify == nil {
		return nil, fmt.Errorf("release review: missing repair transition verification")
	}
	return j.intentAttemptChecked(attempt, nil, false, verify)
}

func (j *pinnedReleaseJournal) intentAttemptChecked(attempt ReleaseReviewAttempt, decision *Decision, allowCreate bool, verifyRepair func(releaseIntent) error) (result []byte, retErr error) {
	err := func() error {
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
		binding := releaseIntent{JournalPathHash: hex.EncodeToString(pathHash[:]), ParentDevice: j.parentDev, ParentInode: j.parentIno, JournalDevice: j.leaf.dev, JournalInode: j.leaf.ino, Attempt: attempt}
		var decisionBytes, raw []byte
		if decision != nil {
			decisionBytes, err = json.Marshal(decision)
			if err != nil {
				return err
			}
			if decision.releaseRawJSON != "" {
				decisionBytes = []byte(decision.releaseRawJSON)
			}
			if len(decisionBytes) >= 256*1024-1 {
				return fmt.Errorf("release review: decision exceeds intent limit")
			}
			hash := sha256.Sum256(decisionBytes)
			binding.DecisionHash = hex.EncodeToString(hash[:])
		}
		if allowCreate {
			binding.Schema = 2
			binding.DecisionBytes = decisionBytes
			raw, err = json.Marshal(binding)
			if err != nil {
				return err
			}
			raw = append(raw, '\n')
		}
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
			const maxIntentBytes = 384 * 1024
			if identity.size < 0 || identity.size > maxIntentBytes {
				_ = file.Close()
				return fmt.Errorf("release review: invalid attempt binding size")
			}
			got, readErr := io.ReadAll(io.LimitReader(file, maxIntentBytes+1))
			var stored releaseIntent
			if readErr != nil || json.Unmarshal(got, &stored) != nil {
				_ = file.Close()
				return fmt.Errorf("release review: invalid attempt binding")
			}
			if stored.Schema != 1 && stored.Schema != 2 {
				_ = file.Close()
				return fmt.Errorf("release review: unsupported attempt binding")
			}
			if verifyRepair != nil && stored.Schema != 2 {
				_ = file.Close()
				return fmt.Errorf("release review: repair inspection requires a v2 intent")
			}
			if stored.Schema == 2 {
				if len(stored.DecisionBytes) == 0 || len(stored.DecisionBytes) >= 256*1024-1 {
					_ = file.Close()
					return fmt.Errorf("release review: invalid retained decision size")
				}
				hash := sha256.Sum256(stored.DecisionBytes)
				if stored.DecisionHash != hex.EncodeToString(hash[:]) {
					_ = file.Close()
					return fmt.Errorf("release review: retained decision hash mismatch")
				}
				if decision == nil {
					decisionBytes = stored.DecisionBytes
					binding.DecisionHash = stored.DecisionHash
				}
				binding.Schema = 2
				binding.DecisionBytes = decisionBytes
			} else {
				if decision == nil {
					_ = file.Close()
					return fmt.Errorf("release review: legacy intent has no retained decision bytes")
				}
				binding.Schema = 1
			}
			if verifyRepair != nil {
				// Preserve all other bindings and the canonical encoding. Only the
				// old leaf identity may differ, and the verifier must prove the
				// transition from that exact identity to the current leaf.
				binding.JournalDevice = stored.JournalDevice
				binding.JournalInode = stored.JournalInode
			}
			expected, marshalErr := json.Marshal(binding)
			expected = append(expected, '\n')
			if marshalErr != nil || !bytes.Equal(got, expected) {
				_ = file.Close()
				return fmt.Errorf("release review: attempt binding conflicts with current journal; reconcile before retry")
			}
			if verifyRepair != nil {
				if err := verifyRepair(stored); err != nil {
					_ = file.Close()
					return fmt.Errorf("release review: repair transition refused: %w", err)
				}
			}
			result = append([]byte(nil), decisionBytes...)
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
	}()
	return result, err
}
