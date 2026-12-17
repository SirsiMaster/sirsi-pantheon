//go:build !windows

package maat

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func diskGrowthJournalSupported() bool { return true }
func syncGrowthDirectory(fd int) error { return unix.Fsync(fd) }

// Directory preparation checks sync calls on each child and parent. Crash
// durability depends on filesystem semantics; retries sync existing ancestors.
func ensureGrowthJournalParentWith(path string, syncDir func(int) error) error {
	return ensureGrowthJournalParentBound(path, syncDir, nil)
}

func prepareGrowthJournalParent(path string) (growthParentBinding, error) {
	var binding growthParentBinding
	err := ensureGrowthJournalParentBound(path, unix.Fsync, func(fd int) error {
		if err := verifyRepairParent(path, fd); err != nil {
			return err
		}
		identity, err := fstatJournal(fd)
		if err != nil {
			return err
		}
		canonical, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(path)))
		if err != nil {
			return err
		}
		if err := verifyRepairParent(path, fd); err != nil {
			return err
		}
		binding = growthParentBinding{device: identity.dev, inode: identity.ino, canonical: canonical}
		return nil
	})
	return binding, err
}

func ensureGrowthJournalParentBound(path string, syncDir func(int) error, capture func(int) error) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("maat disk growth: journal path must be absolute")
	}
	target := filepath.Dir(filepath.Clean(path))
	current := target
	var missing []string
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("maat disk growth: parent is not a directory")
			}
			break
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("maat disk growth: inspect parent: %w", err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("maat disk growth: no existing parent")
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open(current, flags, 0)
	if err != nil {
		return fmt.Errorf("maat disk growth: open ancestor: %w", err)
	}
	defer func() {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}()
	checkDir := func(fd int) error {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || uint32(st.Uid) != uint32(os.Geteuid()) || st.Mode&0o022 != 0 {
			return fmt.Errorf("maat disk growth: directory must be owned and not group/world writable")
		}
		return nil
	}
	if err := checkDir(fd); err != nil {
		return err
	}
	if err := syncDir(fd); err != nil {
		return fmt.Errorf("maat disk growth: sync existing ancestor: %w", err)
	}
	grand, err := unix.Open(filepath.Dir(current), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("maat disk growth: open ancestor parent: %w", err)
	}
	syncErr := syncDir(grand)
	closeErr := unix.Close(grand)
	if syncErr != nil {
		return fmt.Errorf("maat disk growth: sync ancestor parent: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("maat disk growth: close ancestor parent: %w", closeErr)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		name := missing[i]
		if err := unix.Mkdirat(fd, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("maat disk growth: create journal directory: %w", err)
		}
		child, err := unix.Openat(fd, name, flags, 0)
		if err != nil {
			return fmt.Errorf("maat disk growth: open journal directory: %w", err)
		}
		if err := checkDir(child); err != nil {
			_ = unix.Close(child)
			return err
		}
		if err := syncDir(child); err != nil {
			_ = unix.Close(child)
			return fmt.Errorf("maat disk growth: sync journal directory: %w", err)
		}
		if err := syncDir(fd); err != nil {
			_ = unix.Close(child)
			return fmt.Errorf("maat disk growth: sync directory parent: %w", err)
		}
		closeErr := unix.Close(fd)
		fd = -1
		if closeErr != nil {
			_ = unix.Close(child)
			return fmt.Errorf("maat disk growth: close directory: %w", closeErr)
		}
		fd = child
	}
	if capture != nil {
		return capture(fd)
	}
	return nil
}

func appendGrowthRecord(f *os.File, raw []byte) error {
	n, err := f.Write(raw)
	if err != nil {
		return fmt.Errorf("append advisory: %w", err)
	}
	if n != len(raw) {
		return fmt.Errorf("append advisory: %w", io.ErrShortWrite)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync advisory: %w", err)
	}
	return nil
}

func scanGrowthJournal(f *os.File, size int64, evidence string) (Decision, int, error) {
	if size < 0 || size > maxAppendOnceJournalBytes {
		return Decision{}, 0, fmt.Errorf("maat disk growth: journal exceeds size bound")
	}
	if size > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], size-1); err != nil {
			return Decision{}, 0, err
		}
		if last[0] != '\n' {
			return Decision{}, 0, fmt.Errorf("maat disk growth: unterminated journal requires reconciliation")
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Decision{}, 0, err
	}
	scanner := bufio.NewScanner(io.LimitReader(f, maxAppendOnceJournalBytes+1))
	scanner.Buffer(make([]byte, 4096), 256*1024)
	var retained Decision
	count := 0
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var d Decision
		if err := json.Unmarshal([]byte(text), &d); err != nil {
			return Decision{}, 0, fmt.Errorf("maat disk growth: malformed history at line %d", line)
		}
		if err := validateDecision(d); err != nil {
			return Decision{}, 0, fmt.Errorf("maat disk growth: invalid history at line %d", line)
		}
		if d.Evidence == evidence {
			count++
			retained = d
		}
	}
	if err := scanner.Err(); err != nil {
		return Decision{}, 0, fmt.Errorf("maat disk growth: unreadable history: %w", err)
	}
	return retained, count, nil
}

// withBoundGrowthJournalLock verifies the prepared parent before creating a
// lock. The retained descriptor keeps a later path swap from redirecting that
// lock into a replacement directory. Checks are repeated after lock acquisition.
func withBoundGrowthJournalLock(path string, prepared growthParentBinding, fn func(int, string) error) error {
	parentFD, _, base, err := openJournalParent(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parentFD) }()
	check := func() error {
		if err := verifyRepairParent(path, parentFD); err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Fstat(parentFD, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || uint32(st.Uid) != uint32(os.Geteuid()) || st.Mode&0o022 != 0 {
			return fmt.Errorf("journal parent must be owned and not group/world writable")
		}
		canonical, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(path)))
		if err != nil {
			return err
		}
		if uint64(st.Dev) != prepared.device || st.Ino != prepared.inode || canonical != prepared.canonical {
			return fmt.Errorf("journal parent changed after preparation")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	lockFD, err := openJournalMutationLockAt(parentFD, "."+base+".lock", unix.Openat)
	if err != nil {
		return fmt.Errorf("open journal lock: %w", err)
	}
	defer func() { _ = unix.Close(lockFD) }()
	lockIdentity, err := fstatJournal(lockFD)
	if err != nil {
		return err
	}
	if !isPrivateRegular(lockIdentity) || lockIdentity.uid != uint32(os.Geteuid()) {
		return fmt.Errorf("journal lock is not an owned private singly-linked regular file")
	}
	if err := flockWithin(lockFD, journalLockWait); err != nil {
		return fmt.Errorf("journal is busy: %w", err)
	}
	defer func() { _ = unix.Flock(lockFD, unix.LOCK_UN) }()
	if err := check(); err != nil {
		return err
	}
	return fn(parentFD, base)
}

// recordGrowthJournal retains the parent and journal descriptors through scan,
// append, readback and sync. Its lock coordinates the normal journal writers;
// it is not a defense against a malicious same-user process modifying the inode.
func recordGrowthJournal(path string, prepared growthParentBinding, desired Decision, appendRecord func(*os.File, []byte) error, syncExisting func(*os.File) error, syncParent func(int) error, closeJournal func(*os.File) error) (Decision, bool, error) {
	var retained Decision
	created := false
	err := withBoundGrowthJournalLock(path, prepared, func(parentFD int, base string) error {
		var parent unix.Stat_t
		if err := unix.Fstat(parentFD, &parent); err != nil {
			return fmt.Errorf("inspect journal parent: %w", err)
		}
		if parent.Mode&unix.S_IFMT != unix.S_IFDIR || uint32(parent.Uid) != uint32(os.Geteuid()) || parent.Mode&0o022 != 0 {
			return fmt.Errorf("journal parent must be owned and not group/world writable")
		}
		canonical, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(path)))
		if err != nil {
			return fmt.Errorf("resolve journal parent: %w", err)
		}
		if uint64(parent.Dev) != prepared.device || parent.Ino != prepared.inode || canonical != prepared.canonical {
			return fmt.Errorf("journal parent changed after preparation")
		}

		checkParent := func() error { return verifyRepairParent(path, parentFD) }
		if err := checkParent(); err != nil {
			return err
		}
		flags := unix.O_RDWR | unix.O_APPEND | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
		fd, err := unix.Openat(parentFD, base, flags, 0)
		if errors.Is(err, unix.ENOENT) {
			fd, err = unix.Openat(parentFD, base, flags|unix.O_CREAT|unix.O_EXCL, 0o600)
		}
		if err != nil {
			return fmt.Errorf("open journal: %w", err)
		}
		f := os.NewFile(uintptr(fd), base)
		closed := false
		defer func() {
			if !closed {
				_ = f.Close()
			}
		}()
		initial, err := fstatJournal(fd)
		if err != nil {
			return err
		}
		if !isPrivateRegular(initial) || initial.uid != uint32(os.Geteuid()) {
			return fmt.Errorf("journal must be an owned private singly-linked regular file")
		}
		checkIdentity := func(want journalObjectIdentity) error {
			if err := checkParent(); err != nil {
				return err
			}
			byFD, err := fstatJournal(fd)
			if err != nil {
				return err
			}
			byName, err := fstatatJournal(parentFD, base)
			if err != nil {
				return err
			}
			if !want.same(byFD) || !want.same(byName) {
				return fmt.Errorf("journal identity or size changed")
			}
			return nil
		}
		if err := checkIdentity(initial); err != nil {
			return err
		}
		existing, count, err := scanGrowthJournal(f, initial.size, desired.Evidence)
		if err != nil {
			return err
		}
		if err := checkIdentity(initial); err != nil {
			return err
		}
		if count > 1 {
			return fmt.Errorf("duplicate daily evidence")
		}
		if count == 1 {
			if existing.Kind != desired.Kind || existing.DiskGrowthAlert == nil {
				return fmt.Errorf("daily evidence belongs to another record")
			}
			if err := syncExisting(f); err != nil {
				return fmt.Errorf("sync retained journal: %w", err)
			}
			if err := checkIdentity(initial); err != nil {
				return err
			}
			retained = existing
		} else {
			raw, err := json.Marshal(desired)
			if err != nil {
				return err
			}
			raw = append(raw, '\n')
			if initial.size+int64(len(raw)) > maxAppendOnceJournalBytes {
				return fmt.Errorf("journal size bound would be exceeded")
			}
			if err := appendRecord(f, raw); err != nil {
				return err
			}
			after, err := fstatJournal(fd)
			if err != nil {
				return err
			}
			if after.size != initial.size+int64(len(raw)) || after.dev != initial.dev || after.ino != initial.ino || !isPrivateRegular(after) || after.uid != initial.uid {
				return fmt.Errorf("journal changed during append")
			}
			if err := checkIdentity(after); err != nil {
				return err
			}
			actual, n, err := scanGrowthJournal(f, after.size, desired.Evidence)
			if err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("advisory readback count differs")
			}
			wantJSON, err := json.Marshal(desired)
			if err != nil {
				return err
			}
			gotJSON, err := json.Marshal(actual)
			if err != nil {
				return err
			}
			if !bytes.Equal(wantJSON, gotJSON) {
				return fmt.Errorf("advisory readback differs")
			}
			if err := checkIdentity(after); err != nil {
				return err
			}
			retained = actual
			created = true
		}
		if err := checkParent(); err != nil {
			return err
		}
		if err := syncParent(parentFD); err != nil {
			return fmt.Errorf("sync journal parent: %w", err)
		}
		closeErr := closeJournal(f)
		closed = true
		if closeErr != nil {
			return fmt.Errorf("close journal: %w", closeErr)
		}
		return nil
	})
	if err != nil {
		return Decision{}, false, err
	}
	return retained, created, nil
}
