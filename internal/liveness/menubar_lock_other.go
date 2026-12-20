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
