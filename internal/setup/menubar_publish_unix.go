//go:build darwin || linux

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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
