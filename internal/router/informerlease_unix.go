//go:build unix

package router

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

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
