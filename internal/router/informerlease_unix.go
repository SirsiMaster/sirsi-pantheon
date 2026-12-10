//go:build unix

package router

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func openInformerStatus(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

var errInformerStatusLockBusy = errors.New("informer status lock is held")

func isInformerStatusLockContended(err error) bool { return errors.Is(err, errInformerStatusLockBusy) }

// Status mutations from cooperating processes share one retained inode.
// Contention is reported promptly so callers can retry without blocking work.
func acquireInformerStatusLock(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "router-informer-status.lock")
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("informer status lock is not a regular file")
	}
	if err == nil {
		var current os.FileInfo
		current, err = os.Lstat(path)
		if err == nil && !os.SameFile(info, current) {
			err = fmt.Errorf("informer status lock changed during acquisition")
		}
	}
	if err == nil {
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			err = fmt.Errorf("%w: %v", errInformerStatusLockBusy, err)
		}
		if err == nil {
			current, statErr := os.Lstat(path)
			if statErr != nil || !os.SameFile(info, current) {
				_ = syscall.Flock(fd, syscall.LOCK_UN)
				if statErr != nil {
					err = statErr
				} else {
					err = fmt.Errorf("informer status lock changed while locking")
				}
			}
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("informer status lock unavailable: %w", err)
	}
	return func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = f.Close() }, nil
}

// acquireInformerLease serializes all informer processes using this user's status file.
// The file is retained so contenders always lock the same inode.
func acquireInformerLease() (func(), error) {
	dir, err := informerSirsiDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "router-informer.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("informer lease unavailable: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// Lane ownership is separate from the subscription witness: a lane keeps
// dispatching on its periodic backstop after a subscription closes.
func acquireInformerLane(agentID string) (func(), error) {
	dir, err := informerSirsiDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(agentID))
	path := filepath.Join(dir, fmt.Sprintf("router-informer-lane-%x.lock", sum))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// A held per-lane lock is a cooperative subscription witness.
func informerSubscriptionPath(dir, agentID, runID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(agentID), agentID, runID)))
	return filepath.Join(dir, fmt.Sprintf("router-informer-sub-%x.lock", sum))
}
func acquireInformerSubscription(agentID, runID string) (func(), error) {
	if runID == "" {
		return nil, errors.New("empty informer subscription run identity")
	}
	dir, err := informerSirsiDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(informerSubscriptionPath(dir, agentID, runID), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
func informerSubscriptionActive(dir, agentID, runID string) (bool, error) {
	if runID == "" {
		return false, errors.New("empty informer subscription run identity")
	}
	f, err := os.Open(informerSubscriptionPath(dir, agentID, runID))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	// Readers must not exclude one another: their own contention would look
	// indistinguishable from a subscription holding the exclusive lock.
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}
