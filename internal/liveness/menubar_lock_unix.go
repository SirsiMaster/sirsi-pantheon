//go:build darwin || linux

package liveness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// WithMenubarLifecycleLock serializes cooperating menubar lifecycle operations
// for one user. It does not fence older binaries or unrelated processes.
func WithMenubarLifecycleLock(ctx context.Context, home string, operation func() error) error {
	if operation == nil {
		return errors.New("invalid menubar lock arguments")
	}
	return WithMenubarLifecycleLockDir(ctx, home, func(_ *MenubarLifecycleLock) error { return operation() })
}

// MenubarLifecycleLock is valid only during its callback. DirFD must not be closed.
type MenubarLifecycleLock struct {
	homeFD, dirFD, lockFD int
	homePath              string
	home, dir, lock       unix.Stat_t
}

func (l *MenubarLifecycleLock) DirFD() int { return l.dirFD }

// Validate detects replacement of the directory or lock entry, including changes
// to their ownership and permissions. It is not a fence against other writers.
func (l *MenubarLifecycleLock) Validate() error {
	var h, he, d, de, f, fe unix.Stat_t
	if unix.Fstat(l.homeFD, &h) != nil || h.Dev != l.home.Dev || h.Ino != l.home.Ino ||
		unix.Lstat(l.homePath, &he) != nil || he.Mode&unix.S_IFMT != unix.S_IFDIR || he.Dev != h.Dev || he.Ino != h.Ino {
		return errors.New("menubar home changed during lifecycle operation")
	}
	if unix.Fstat(l.dirFD, &d) != nil || d.Dev != l.dir.Dev || d.Ino != l.dir.Ino || d.Uid != uint32(os.Getuid()) || d.Mode&0o022 != 0 ||
		unix.Fstatat(l.homeFD, ".sirsi", &de, unix.AT_SYMLINK_NOFOLLOW) != nil || de.Dev != d.Dev || de.Ino != d.Ino || de.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("menubar lock directory changed or became unsafe")
	}
	if unix.Fstat(l.lockFD, &f) != nil || f.Dev != l.lock.Dev || f.Ino != l.lock.Ino || f.Mode&unix.S_IFMT != unix.S_IFREG || f.Uid != uint32(os.Getuid()) || f.Mode&0o077 != 0 || f.Nlink != 1 ||
		unix.Fstatat(l.dirFD, "menubar-lifecycle.lock", &fe, unix.AT_SYMLINK_NOFOLLOW) != nil || fe.Dev != f.Dev || fe.Ino != f.Ino || fe.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("menubar lifecycle lock changed or became unsafe")
	}
	return nil
}

func WithMenubarLifecycleLockDir(ctx context.Context, home string, operation func(*MenubarLifecycleLock) error) error {
	if ctx == nil || operation == nil || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return errors.New("invalid menubar lock arguments")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("menubar lifecycle lock: %w", err)
	}
	dir, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open menubar lock root: %w", err)
	}
	for _, part := range strings.Split(strings.TrimPrefix(home, "/"), "/") {
		if part == "" {
			continue
		}
		next, openErr := unix.Openat(dir, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(dir)
		if openErr != nil {
			return fmt.Errorf("open menubar home: %w", openErr)
		}
		dir = next
	}
	defer func() { _ = unix.Close(dir) }()
	if err := unix.Mkdirat(dir, ".sirsi", 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("create menubar lock directory: %w", err)
	}
	lockDir, err := unix.Openat(dir, ".sirsi", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open menubar lock directory: %w", err)
	}
	defer func() { _ = unix.Close(lockDir) }()
	var ds, dirEntry unix.Stat_t
	if err := unix.Fstat(lockDir, &ds); err != nil || ds.Uid != uint32(os.Getuid()) || ds.Mode&0o022 != 0 {
		return errors.New("menubar lock directory ownership or permissions are unsafe")
	}
	if err := unix.Fstatat(dir, ".sirsi", &dirEntry, unix.AT_SYMLINK_NOFOLLOW); err != nil || dirEntry.Dev != ds.Dev || dirEntry.Ino != ds.Ino || dirEntry.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("menubar lock directory changed during inspection")
	}
	const name = "menubar-lifecycle.lock"
	fd, err := unix.Openat(lockDir, name, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("open menubar lifecycle lock: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	var file, entry unix.Stat_t
	if err := unix.Fstat(fd, &file); err != nil || file.Mode&unix.S_IFMT != unix.S_IFREG || file.Uid != uint32(os.Getuid()) || file.Mode&0o077 != 0 || file.Nlink != 1 {
		return errors.New("menubar lifecycle lock identity or permissions are unsafe")
	}
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			return fmt.Errorf("acquire menubar lifecycle lock: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("menubar lifecycle lock: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer func() { _ = unix.Flock(fd, unix.LOCK_UN) }()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("menubar lifecycle lock: %w", err)
	}
	if err := unix.Fstatat(dir, ".sirsi", &dirEntry, unix.AT_SYMLINK_NOFOLLOW); err != nil || dirEntry.Dev != ds.Dev || dirEntry.Ino != ds.Ino || dirEntry.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("menubar lock directory changed during acquisition")
	}
	if err := unix.Fstatat(lockDir, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil || entry.Dev != file.Dev || entry.Ino != file.Ino || entry.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("menubar lifecycle lock changed during acquisition")
	}
	var homeStat unix.Stat_t
	if err := unix.Fstat(dir, &homeStat); err != nil {
		return fmt.Errorf("inspect menubar home: %w", err)
	}
	lock := &MenubarLifecycleLock{homeFD: dir, dirFD: lockDir, lockFD: fd, homePath: home, home: homeStat, dir: ds, lock: file}
	if err := lock.Validate(); err != nil {
		return err
	}
	return operation(lock)
}
