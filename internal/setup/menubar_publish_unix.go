//go:build darwin || linux

package setup

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// publishFreshMenubarPlist anchors staging and publication to one opened
// directory and never replaces an existing entry. O_NOFOLLOW protects its final
// parent; it does not fence replacement or symlinks in other path components.
func publishFreshMenubarPlist(path string, content []byte) error {
	return publishFreshMenubarPlistWithSync(path, content, unix.Fsync)
}

func publishFreshMenubarPlistWithSync(path string, content []byte, syncDir func(int) error) error {
	return publishFreshMenubarPlistWithCapture(path, content, syncDir, nil)
}

func publishFreshMenubarPlistWithIdentity(path string, content []byte) (*os.File, error) {
	var identity *os.File
	err := publishFreshMenubarPlistWithCapture(path, content, unix.Fsync, func(file *os.File) { identity = file })
	return identity, err
}

func publishFreshMenubarPlistWithCapture(path string, content []byte, syncDir func(int) error, capture func(*os.File)) error {
	return publishFreshMenubarPlistWithOps(path, content, syncDir, capture, unix.FcntlInt)
}

func publishFreshMenubarPlistWithOps(path string, content []byte, syncDir func(int) error, capture func(*os.File), duplicate func(uintptr, int, int) (int, error)) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) == "." || filepath.Base(path) == "/" {
		return errors.New("invalid menubar agent path")
	}
	dir, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open menubar agent directory: %w", err)
	}
	defer func() { _ = unix.Close(dir) }()
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return fmt.Errorf("name menubar staging file: %w", err)
	}
	name := ".pantheon-menubar-" + hex.EncodeToString(entropy[:]) + ".tmp"
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("create menubar staging file: %w", err)
	}
	needsCleanup := true
	defer func() {
		if needsCleanup {
			_ = unix.Unlinkat(dir, name, 0)
		}
	}()
	f := os.NewFile(uintptr(fd), name)
	if err := f.Chmod(0644); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	var identity *os.File
	defer func() {
		if identity != nil {
			_ = identity.Close()
		}
	}()
	if capture != nil {
		pinned, err := duplicate(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("pin menubar agent identity: %w", err)
		}
		identity = os.NewFile(uintptr(pinned), name)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := menubarPublicationDirectoryMatches(dir, filepath.Dir(path)); err != nil {
		return err
	}
	if err := unix.Linkat(dir, name, dir, filepath.Base(path), 0); err != nil {
		return fmt.Errorf("publish menubar agent: %w", err)
	}
	if err := unix.Unlinkat(dir, name, 0); err != nil {
		return fmt.Errorf("menubar agent publication outcome unknown: %w", err)
	}
	needsCleanup = false
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("menubar agent publication durability unknown: %w", err)
	}
	if err := menubarPublicationDirectoryMatches(dir, filepath.Dir(path)); err != nil {
		return fmt.Errorf("menubar agent publication outcome unknown: %w", err)
	}
	if capture != nil {
		capture(identity)
		identity = nil // ownership passes to the caller
	}
	return nil
}

// verifyPublishedMenubarPlist checks the current leaf without following a
// symlink and compares both its inode and content with the publication. It
// detects drift at this instant; launchctl later opens a pathname independently.
func verifyPublishedMenubarPlist(path string, identity *os.File, expected []byte) error {
	return verifyPublishedMenubarPlistWithOpen(path, identity, expected, unix.Open)
}

func verifyPublishedMenubarPlistWithOpen(path string, identity *os.File, expected []byte, openPath func(string, int, uint32) (int, error)) error {
	if identity == nil {
		return errors.New("menubar agent publication identity unavailable")
	}
	pinned, err := identity.Stat()
	if err != nil || !pinned.Mode().IsRegular() {
		return errors.New("menubar agent publication identity unavailable")
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || !os.SameFile(pinned, before) {
		return errors.New("menubar agent path changed after publication")
	}
	fd, err := openPath(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open published menubar agent: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(pinned, opened) {
		return errors.New("menubar agent identity changed after publication")
	}
	actual, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
	if err != nil || !bytes.Equal(actual, expected) {
		return errors.New("menubar agent content changed after publication")
	}
	current, err := os.Lstat(path)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(pinned, current) {
		return errors.New("menubar agent path changed after publication")
	}
	return nil
}

// This detects directory drift at the check, not replacement after the check.
func menubarPublicationDirectoryMatches(dir int, path string) error {
	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return fmt.Errorf("inspect opened menubar agent directory: %w", err)
	}
	if err := unix.Lstat(path, &current); err != nil || current.Mode&unix.S_IFMT != unix.S_IFDIR || opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New("menubar agent directory changed during publication")
	}
	return nil
}
