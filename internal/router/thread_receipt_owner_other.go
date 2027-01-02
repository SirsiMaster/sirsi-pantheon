//go:build !darwin && !linux

package router

import "os"

// Fail closed until the platform has an owner check.
func receiptOwnedByCurrentUser(os.FileInfo) bool { return false }
