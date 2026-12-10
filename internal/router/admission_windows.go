//go:build windows

package router

import "os"

func openDispatchLedger(path string) (*os.File, error) { return os.Open(path) }

// lockConsumerAdmission is a no-op stub: this repo is Mac-first (ADR-032) and
// the wake loop is not built for Windows. Admission is NOT serialized here; add
// LockFileEx if Windows support becomes a priority.
func lockConsumerAdmission(path string) (unlock func(), err error) {
	return func() {}, nil
}

func lockExistingConsumerAdmission(path string) (func(), error) { return func() {}, nil }
