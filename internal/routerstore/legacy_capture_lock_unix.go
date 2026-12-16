//go:build !windows

package routerstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// This stable lock is shared by local cooperating importers in a database
// directory. It is never unlinked. File writers, old binaries, other hosts,
// and replacement of an already-open database require separate coordination.
const legacyCaptureLockName = ".pantheon-legacy-import.lock"

type legacyCaptureGuard struct {
	file  *os.File
	dir   int
	valid func() bool
}

func (g *legacyCaptureGuard) Close() error {
	err := g.file.Close()
	if closeErr := unix.Close(g.dir); err == nil {
		err = closeErr
	}
	return err
}

func (g *legacyCaptureGuard) Check() error {
	if !g.valid() {
		return errors.New("legacy capture: coordination identity changed")
	}
	return nil
}

func lockLegacyCapture(ctx context.Context, dbPath string) (*legacyCaptureGuard, error) {
	if dbPath == "" || dbPath == ":memory:" {
		return nil, errors.New("legacy capture: filesystem database required")
	}
	resolved, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		return nil, fmt.Errorf("legacy capture: resolve database: %w", err)
	}
	var db unix.Stat_t
	if err := unix.Stat(resolved, &db); err != nil || db.Mode&unix.S_IFMT != unix.S_IFREG || db.Nlink != 1 || db.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("legacy capture: database identity or ownership invalid")
	}
	parent := filepath.Dir(resolved)
	dir, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("legacy capture: open database directory: %w", err)
	}
	owned := true
	defer func() {
		if owned {
			_ = unix.Close(dir)
		}
	}()
	var dirStat unix.Stat_t
	if err := unix.Fstat(dir, &dirStat); err != nil || dirStat.Uid != uint32(os.Geteuid()) || dirStat.Mode&0022 != 0 {
		return nil, errors.New("legacy capture: database directory ownership or permissions invalid")
	}
	fd, err := unix.Openat(dir, legacyCaptureLockName, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("legacy capture: open coordination lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), legacyCaptureLockName)
	valid := func() bool {
		var opened, named, currentDB, currentDir unix.Stat_t
		return unix.Fstat(fd, &opened) == nil && unix.Fstatat(dir, legacyCaptureLockName, &named, unix.AT_SYMLINK_NOFOLLOW) == nil &&
			opened.Mode&unix.S_IFMT == unix.S_IFREG && opened.Mode&0077 == 0 && opened.Nlink == 1 && opened.Uid == uint32(os.Geteuid()) &&
			opened.Dev == named.Dev && opened.Ino == named.Ino && unix.Stat(resolved, &currentDB) == nil &&
			currentDB.Dev == db.Dev && currentDB.Ino == db.Ino && currentDB.Nlink == 1 &&
			unix.Stat(parent, &currentDir) == nil && currentDir.Dev == dirStat.Dev && currentDir.Ino == dirStat.Ino
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		if !valid() {
			_ = f.Close()
			return nil, errors.New("legacy capture: coordination identity changed")
		}
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			if !valid() {
				_ = f.Close()
				return nil, errors.New("legacy capture: coordination identity changed")
			}
			owned = false
			return &legacyCaptureGuard{file: f, dir: dir, valid: valid}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("legacy capture: acquire lock: %w", err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
