//go:build darwin || linux

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
	"golang.org/x/sys/unix"
)

const menubarMarker = "menubar-quarantine"

func checkMenubarQuarantineMarker(lock *liveness.MenubarLifecycleLock) error {
	var st unix.Stat_t
	if err := unix.Fstatat(lock.DirFD(), menubarMarker, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("inspect quarantine marker: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("quarantine marker is not a regular file")
	}
	return nil
}

// Publish a complete inode with linkat's create-only semantics. An existing
// regular marker is accepted without modifying it, including a hardlink.
func publishMenubarQuarantineMarker(lock *liveness.MenubarLifecycleLock, content []byte) error {
	return publishMenubarQuarantineMarkerWithSync(lock, content, unix.Fsync)
}

func publishMenubarQuarantineMarkerWithSync(lock *liveness.MenubarLifecycleLock, content []byte, syncDir func(int) error) error {
	if err := lock.Validate(); err != nil {
		return err
	}
	if err := checkMenubarQuarantineMarker(lock); err == nil {
		if err := syncDir(lock.DirFD()); err != nil {
			return fmt.Errorf("quarantine marker durability unknown: %w", err)
		}
		return lock.Validate()
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".menubar-quarantine-" + hex.EncodeToString(nonce[:]) + ".tmp"
	fd, err := unix.Openat(lock.DirFD(), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	needsCleanup := true
	defer func() {
		if needsCleanup {
			_ = unix.Unlinkat(lock.DirFD(), tmp, 0)
		}
	}()
	f := os.NewFile(uintptr(fd), tmp)
	if n, err := f.Write(content); err != nil || n != len(content) {
		_ = f.Close()
		if err != nil {
			return err
		}
		return io.ErrShortWrite
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := lock.Validate(); err != nil {
		return err
	}
	if err := unix.Linkat(lock.DirFD(), tmp, lock.DirFD(), menubarMarker, 0); err != nil {
		if !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("quarantine marker publication outcome unknown: %w", err)
		}
		if err := checkMenubarQuarantineMarker(lock); err != nil {
			return fmt.Errorf("quarantine marker appeared with an unsafe type: %w", err)
		}
	}
	if err := unix.Unlinkat(lock.DirFD(), tmp, 0); err != nil {
		return fmt.Errorf("quarantine marker publication outcome unknown: %w", err)
	}
	needsCleanup = false
	if err := syncDir(lock.DirFD()); err != nil {
		return fmt.Errorf("quarantine marker durability unknown: %w", err)
	}
	if err := lock.Validate(); err != nil {
		return fmt.Errorf("quarantine marker publication outcome unknown: %w", err)
	}
	return nil
}

func removeMenubarQuarantineMarker(lock *liveness.MenubarLifecycleLock) error {
	return removeMenubarQuarantineMarkerWithSync(lock, unix.Fsync)
}

func removeMenubarQuarantineMarkerWithSync(lock *liveness.MenubarLifecycleLock, syncDir func(int) error) error {
	if err := lock.Validate(); err != nil {
		return err
	}
	if err := unix.Unlinkat(lock.DirFD(), menubarMarker, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	if err := syncDir(lock.DirFD()); err != nil {
		return fmt.Errorf("quarantine marker removal durability unknown: %w", err)
	}
	if err := lock.Validate(); err != nil {
		return fmt.Errorf("quarantine marker removal outcome unknown: %w", err)
	}
	return nil
}
