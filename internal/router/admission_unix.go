//go:build unix

package router

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockConsumerAdmission blocks until it holds an exclusive flock(2) on path,
// creating the file (and its parent dir) if needed. Blocking, not LOCK_NB: a
// second admission caller should WAIT for the first and then adopt what it
// dispatched, never bail out. The returned func releases the lock and closes
// the fd; call it exactly once.
func lockConsumerAdmission(path string) (unlock func(), err error) {
	if mkErr := os.MkdirAll(filepath.Dir(path), 0o755); mkErr != nil {
		return nil, fmt.Errorf("create admission lock dir: %w", mkErr)
	}
	return flockAdmission(path, os.O_CREATE)
}

// lockExistingConsumerAdmission is lockConsumerAdmission that never creates
// anything: a missing lock file (or directory) is fs.ErrNotExist, meaning there is
// nothing to arbitrate. The exit cleanup uses it so it can never recreate a file
// in a router root that is being removed.
func lockExistingConsumerAdmission(path string) (unlock func(), err error) {
	return flockAdmission(path, 0)
}

func flockAdmission(path string, createFlag int) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|createFlag, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open admission lock %s: %w", path, err)
	}
	if flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); flockErr != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock admission lock %s: %w", path, flockErr)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
