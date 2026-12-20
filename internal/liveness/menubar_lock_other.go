//go:build !darwin && !linux

package liveness

import (
	"context"
	"errors"
)

// Unsupported hosts must not silently substitute a process-local lock.
func WithMenubarLifecycleLock(context.Context, string, func() error) error {
	return errors.New("menubar lifecycle locking is unavailable on this platform")
}

// MenubarLifecycleLock cannot be constructed on unsupported platforms.
type MenubarLifecycleLock struct{}

func (*MenubarLifecycleLock) DirFD() int { return -1 }
func (*MenubarLifecycleLock) Validate() error {
	return errors.New("menubar lifecycle locking is unavailable on this platform")
}
func WithMenubarLifecycleLockDir(context.Context, string, func(*MenubarLifecycleLock) error) error {
	return errors.New("menubar lifecycle locking is unavailable on this platform")
}
