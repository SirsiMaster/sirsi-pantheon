//go:build windows

package dispatch

import "os"

// A Windows ownership/ACL contract has not yet been qualified.
func privateLegacyBatchEntry(os.FileInfo, bool, bool) bool { return false }
