//go:build windows

package router

import "fmt"

// lockConsumerAdmission is a no-op stub: this repo is Mac-first (ADR-032) and
// the wake loop is not built for Windows. Admission is NOT serialized here; add
// LockFileEx if Windows support becomes a priority.
func lockConsumerAdmission(path string) (unlock func(), err error) {
	return func() {}, nil
}

// Windows has no supported serialized cleanup until LockFileEx is implemented.
func lockExistingConsumerAdmission(string) (func(), error) {
	return nil, fmt.Errorf("consumer admission lock unsupported")
}
