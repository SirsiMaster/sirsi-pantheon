//go:build unix

package router

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A slow peer must not pin a dispatcher indefinitely. Wait long enough
// for ordinary simultaneous arrivals to adopt the first caller's marker.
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
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK {
			_ = f.Close()
			return nil, fmt.Errorf("admission lock unavailable %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("%w: timed out acquiring %s: %w", errSlotsBusy, path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// Release by close only. The inherited fd keeps the lock across a parent
// crash until the child records its PID and closes fd 3 before exec.
func holdPending(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK {
			return errSlotsBusy
		}
		return fmt.Errorf("lock pending consumer: %w", err)
	}
	return nil
}
