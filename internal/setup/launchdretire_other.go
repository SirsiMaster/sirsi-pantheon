//go:build !darwin

package setup

import (
	"context"
	"errors"
)

// NativeServiceRetirer has no launchd to talk to on this platform.
func NativeServiceRetirer(string) (ServiceRetirer, error) {
	return ServiceRetirer{}, errors.New("retire service requires native macOS")
}

func (ServiceRetirer) Run(context.Context, string, string, string, bool) (RetireReport, error) {
	return RetireReport{}, errors.New("retire service requires native macOS")
}
