//go:build windows

package routerstore

import (
	"context"
	"errors"
)

type legacyCaptureGuard struct{}

func (*legacyCaptureGuard) Close() error { return nil }
func (*legacyCaptureGuard) Check() error { return errors.New("legacy capture: unsupported on Windows") }

func lockLegacyCapture(context.Context, string) (*legacyCaptureGuard, error) {
	return nil, errors.New("legacy capture: cross-process lock unsupported on Windows")
}
