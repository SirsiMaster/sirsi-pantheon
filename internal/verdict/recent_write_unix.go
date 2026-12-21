//go:build darwin || linux

package verdict

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// This is an advisory observation, not a filesystem snapshot or a safety proof.
// The deadline is cooperative: a blocked filesystem syscall cannot be interrupted.
const scanMaxEntries = 100000
const scanMaxFDs = 64

type scanHooks struct {
	now       func() time.Time
	afterStat func(string)
	readDir   func(*os.File, int) ([]os.DirEntry, error)
	statAt    func(int, string, *unix.Stat_t, int) error
	openAt    func(int, string, int, uint32) (int, error)
}

type recentScanner struct {
	hooks                            scanHooks
	deadline                         time.Time
	maxEntries, maxFDs, entries, fds int
	newest                           time.Time
}

func newestWrite(path string) (time.Time, error) {
	return scanRecent(path, scanMaxEntries, scanMaxFDs, probeTimeout, scanHooks{})
}
func scanRecent(path string, maxEntries, maxFDs int, timeout time.Duration, hooks scanHooks) (time.Time, error) {
	if hooks.now == nil {
		hooks.now = time.Now
	}
	if hooks.readDir == nil {
		hooks.readDir = func(f *os.File, n int) ([]os.DirEntry, error) { return f.ReadDir(n) }
	}
	if hooks.statAt == nil {
		hooks.statAt = unix.Fstatat
	}
	if hooks.openAt == nil {
		hooks.openAt = unix.Openat
	}
	s := &recentScanner{hooks: hooks, deadline: hooks.now().Add(timeout), maxEntries: maxEntries, maxFDs: maxFDs}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return time.Time{}, fmt.Errorf("scan path must be clean and absolute")
	}
	if maxFDs < 1 {
		return time.Time{}, fmt.Errorf("descriptor limit")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return time.Time{}, fmt.Errorf("open root: %w", err)
	}
	s.fds++
	defer unix.Close(fd)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if path == "/" {
		parts = nil
	}
	var walkPath func(int, int) error
	walkPath = func(parent, i int) error {
		if i == len(parts) {
			return s.directory(parent, "/", true)
		}
		if err := s.checkTime(); err != nil {
			return err
		}
		var before unix.Stat_t
		if err := s.hooks.statAt(parent, parts[i], &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("stat %s: %w", parts[i], err)
		}
		if before.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("symlink: %s", parts[i])
		}
		if i == len(parts)-1 {
			return s.entry(parent, parts[i], before)
		}
		if before.Mode&unix.S_IFMT != unix.S_IFDIR {
			return fmt.Errorf("ancestor is not directory: %s", parts[i])
		}
		// Ancestors are traversed, not enumerated: unrelated sibling writes can
		// change their timestamps. Identity and access metadata are checked at
		// open and restat; restored intermediate changes remain unobservable.
		child, err := s.openDir(parent, parts[i], before, false)
		if err != nil {
			return err
		}
		defer s.closeDir(child)
		if err := walkPath(int(child.Fd()), i+1); err != nil {
			return err
		}
		var after unix.Stat_t
		if err := s.hooks.statAt(parent, parts[i], &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("restat ancestor: %w", err)
		}
		if !sameAncestor(before, after) {
			return fmt.Errorf("ancestor changed: %s", parts[i])
		}
		return nil
	}
	if err := walkPath(fd, 0); err != nil {
		return time.Time{}, err
	}
	if err := s.checkTime(); err != nil {
		return time.Time{}, err
	}
	return s.newest, nil
}
func (s *recentScanner) checkTime() error {
	if !s.hooks.now().Before(s.deadline) {
		return fmt.Errorf("recent-write scan timed out")
	}
	return nil
}
func sameIdentity(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode&unix.S_IFMT == b.Mode&unix.S_IFMT
}
func sameAncestor(a, b unix.Stat_t) bool {
	return sameIdentity(a, b) && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid
}
func (s *recentScanner) openDir(parent int, name string, expected unix.Stat_t, checkMetadata bool) (*os.File, error) {
	if s.fds >= s.maxFDs {
		return nil, fmt.Errorf("recent-write descriptor limit")
	}
	fd, err := s.hooks.openAt(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	f := os.NewFile(uintptr(fd), name)
	s.fds++
	var actual unix.Stat_t
	if err = unix.Fstat(fd, &actual); err != nil {
		s.closeDir(f)
		return nil, fmt.Errorf("fstat %s: %w", name, err)
	}
	if !sameAncestor(expected, actual) || (checkMetadata && !sameMetadata(expected, actual)) {
		s.closeDir(f)
		return nil, fmt.Errorf("directory changed: %s", name)
	}
	return f, nil
}
func (s *recentScanner) closeDir(f *os.File) { _ = f.Close(); s.fds-- }
func (s *recentScanner) entry(parent int, name string, before unix.Stat_t) error {
	if err := s.checkTime(); err != nil {
		return err
	}
	if s.entries >= s.maxEntries {
		return fmt.Errorf("recent-write entry limit")
	}
	s.entries++
	if before.Mode&unix.S_IFMT == unix.S_IFLNK {
		return fmt.Errorf("symlink in recent-write scan: %s", name)
	}
	mt := statMtime(before)
	if mt.After(s.newest) {
		s.newest = mt
	}
	if s.hooks.afterStat != nil {
		s.hooks.afterStat(name)
	}
	if before.Mode&unix.S_IFMT == unix.S_IFDIR {
		f, err := s.openDir(parent, name, before, true)
		if err != nil {
			return err
		}
		err = s.directory(int(f.Fd()), name, false)
		closeErr := f.Close()
		s.fds--
		if err != nil {
			return err
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", name, closeErr)
		}
	}
	var after unix.Stat_t
	if err := s.hooks.statAt(parent, name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("restat %s: %w", name, err)
	}
	if !sameIdentity(before, after) || !sameMetadata(before, after) {
		return fmt.Errorf("entry changed: %s", name)
	}
	return nil
}
func (s *recentScanner) directory(fd int, name string, count bool) error {
	var before unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return fmt.Errorf("fstat %s: %w", name, err)
	}
	if count {
		if s.entries >= s.maxEntries {
			return fmt.Errorf("recent-write entry limit")
		}
		s.entries++
		s.newest = statMtime(before)
	}
	// Duplicate so closing the enumeration stream never closes the owning descriptor.
	if s.fds >= s.maxFDs {
		return fmt.Errorf("recent-write descriptor limit")
	}
	dup, err := unix.Dup(fd)
	if err != nil {
		return fmt.Errorf("dup %s: %w", name, err)
	}
	s.fds++
	f := os.NewFile(uintptr(dup), name)
	var result error
	for {
		if result = s.checkTime(); result != nil {
			break
		}
		entries, readErr := s.hooks.readDir(f, 128)
		if readErr != nil && readErr != io.EOF {
			result = fmt.Errorf("read %s: %w", name, readErr)
			break
		}
		for _, e := range entries {
			var st unix.Stat_t
			if result = s.hooks.statAt(fd, e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); result != nil {
				result = fmt.Errorf("stat %s: %w", e.Name(), result)
				break
			}
			if result = s.entry(fd, e.Name(), st); result != nil {
				break
			}
		}
		if result != nil || readErr == io.EOF {
			break
		}
		if len(entries) == 0 {
			result = fmt.Errorf("read %s: no progress", name)
			break
		}
	}
	closeErr := f.Close()
	s.fds--
	if result != nil {
		return result
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", name, closeErr)
	}
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil {
		return fmt.Errorf("fstat %s: %w", name, err)
	}
	if !sameIdentity(before, after) || !sameMetadata(before, after) {
		return fmt.Errorf("directory changed during scan: %s", name)
	}
	return s.checkTime()
}
