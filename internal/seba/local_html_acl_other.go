//go:build !darwin

package seba

import "os"

// Non-Darwin ACL behavior is not qualified by the macOS guarantee.
func clearLocalHTMLDirACL(_ string) error { return nil }
func clearLocalHTMLACL(_ *os.File) error  { return nil }
