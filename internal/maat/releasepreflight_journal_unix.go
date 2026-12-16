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

// pinnedReleaseJournal uses the same cooperative writer lock as the ordinary
// journal, while retaining both parent and leaf descriptors for the operation.
// Cooperative writers must not replace the lock pathname; a same-user actor
// replacing it can split the lock and is outside this boundary.
type pinnedReleaseJournal struct {
	file         *os.File
	parentFD     int
	path, base   string
	intentAnchor string
	parentDev    uint64
	parentIno    uint64
	leaf         journalObjectIdentity
}

func withPinnedReleaseJournal(path, intentAnchor string, fn func(*pinnedReleaseJournal) error) error {
	return withPinnedReleaseJournalMode(path, intentAnchor, true, fn)
}

func withPinnedReleaseJournalMode(path, intentAnchor string, create bool, fn func(*pinnedReleaseJournal) error) error {
	parent := filepath.Dir(path)
	if create {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return err
		}
	}
	canonicalParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("release review: resolve journal parent: %w", err)
	}
	parent = canonicalParent
	path = filepath.Join(parent, filepath.Base(path))
	if err := syncReleaseDirectoryChain(parent, syncReleaseDirectory); err != nil {
		return err
	}
	return withJournalMutationLockAt(path, func(parentFD int, base string) error {
		flags := unix.O_RDWR | unix.O_APPEND | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		var fd int
		var err error
		if create {
			fd, err = unix.Openat(parentFD, base, flags|unix.O_CREAT|unix.O_EXCL, 0600)
			if errors.Is(err, unix.EEXIST) {
				fd, err = unix.Openat(parentFD, base, flags, 0)
			}
		} else {
			fd, err = unix.Openat(parentFD, base, flags, 0)
		}
		if err != nil {
			return fmt.Errorf("release review: open journal without following links: %w", err)
		}
		f := os.NewFile(uintptr(fd), base)
		closed := false
		defer func() {
			if !closed {
				_ = f.Close()
			}
		}()
		leaf, err := fstatJournal(fd)
		if err != nil {
			return err
		}
		if !isOwnedRegular(leaf) || !isPrivateRegular(leaf) {
			return fmt.Errorf("release review: journal is not an owned private single-link regular file")
		}
		var parentStat unix.Stat_t
		if err := unix.Fstat(parentFD, &parentStat); err != nil {
			return err
		}
		j := &pinnedReleaseJournal{file: f, parentFD: parentFD, path: path, base: base, intentAnchor: intentAnchor, parentDev: uint64(parentStat.Dev), parentIno: parentStat.Ino, leaf: leaf}
		if err := j.verify(); err != nil {
			return err
		}
		// The journal name must be durable before an attempt binding can refer
		// to it, including when another process created it immediately before us.
		if err := f.Sync(); err != nil {
			return err
		}
		if err := unix.Fsync(parentFD); err != nil {
			return err
		}
		if err := j.verify(); err != nil {
			return err
		}
		operationErr := fn(j)
		closeErr := f.Close()
		closed = true
		if operationErr != nil {
			return operationErr
		}
		return closeErr
	})
}

// Sync even existing ancestors: a concurrent creator may not have synced its
// directory entries yet. This does not claim durability against volume loss.
func syncReleaseDirectoryChain(parent string, syncDir func(string) error) error {
	for dir := parent; ; dir = filepath.Dir(dir) {
		if err := syncDir(dir); err != nil {
			return err
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func syncReleaseDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (j *pinnedReleaseJournal) verify() error {
	actual, err := fstatJournal(int(j.file.Fd()))
	if err != nil {
		return err
	}
	named, err := fstatatJournal(j.parentFD, j.base)
	if err != nil {
		return fmt.Errorf("release review: journal leaf changed: %w", err)
	}
	if actual.dev != j.leaf.dev || actual.ino != j.leaf.ino || actual.uid != j.leaf.uid || actual.mode != j.leaf.mode || actual.nlink != j.leaf.nlink || !actual.same(named) {
		return fmt.Errorf("release review: journal identity changed")
	}
	parent, _, base, err := openJournalParent(j.path)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	var st unix.Stat_t
	if err := unix.Fstat(parent, &st); err != nil {
		return err
	}
	if base != j.base || uint64(st.Dev) != j.parentDev || st.Ino != j.parentIno {
		return fmt.Errorf("release review: journal parent changed")
	}
	return nil
}

func (j *pinnedReleaseJournal) read() ([]Decision, int64, error) {
	if err := j.verify(); err != nil {
		return nil, 0, err
	}
	info, err := j.file.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := info.Size()
	if size < 0 || size > maxAppendOnceJournalBytes {
		return nil, 0, fmt.Errorf("release review: journal exceeds strict lookup limit")
	}
	if size > 0 {
		var b [1]byte
		if _, err := j.file.ReadAt(b[:], size-1); err != nil {
			return nil, 0, err
		}
		if b[0] != '\n' {
			return nil, 0, fmt.Errorf("release review: incomplete journal tail")
		}
	}
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	scanner := bufio.NewScanner(io.LimitReader(j.file, size))
	scanner.Buffer(make([]byte, 4096), 256*1024)
	// ScanLines strips a trailing carriage return. Keep every byte of the
	// stored line so a replay cannot silently canonicalize altered JSON.
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	var rows []Decision
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var d Decision
		if err := json.Unmarshal([]byte(text), &d); err != nil {
			return nil, 0, fmt.Errorf("release review: malformed history at line %d", line)
		}
		if err := validateDecision(d); err != nil {
			return nil, 0, fmt.Errorf("release review: invalid history at line %d", line)
		}
		d.releaseRawJSON = scanner.Text()
		rows = append(rows, d)
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}
	if err := j.verify(); err != nil {
		return nil, 0, err
	}
	after, err := j.file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if after.Size() != size {
		return nil, 0, fmt.Errorf("release review: journal changed while reading")
	}
	return rows, size, nil
}

func (j *pinnedReleaseJournal) append(encoded []byte) error {
	if err := j.verify(); err != nil {
		return err
	}
	n, err := j.file.Write(encoded)
	if err != nil {
		return err
	}
	if n != len(encoded) {
		return io.ErrShortWrite
	}
	return j.verify()
}

func (j *pinnedReleaseJournal) sync(syncFile func(*os.File) error) error {
	if err := j.verify(); err != nil {
		return err
	}
	if err := syncFile(j.file); err != nil {
		return err
	}
	if err := unix.Fsync(j.parentFD); err != nil {
		return err
	}
	return j.verify()
}
