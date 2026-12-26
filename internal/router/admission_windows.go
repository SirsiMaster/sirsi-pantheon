//go:build windows

package router

import "os"

func holdPending(*os.File) error { return errSlotsBusy }

// lockConsumerAdmission is a no-op stub: this repo is Mac-first (ADR-032) and
// the wake loop is not built for Windows. Admission is NOT serialized here; add
// LockFileEx if Windows support becomes a priority.
func lockConsumerAdmission(path string) (unlock func(), err error) {
	return func() {}, nil
}

// lockExistingConsumerAdmission mirrors the unix sibling (never creates); with no
// locking on Windows it is the same no-op.
func lockExistingConsumerAdmission(path string) (unlock func(), err error) {
	return func() {}, nil
}
