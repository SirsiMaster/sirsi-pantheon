//go:build !darwin

package jackal

import "os"

// Preserve existing behavior on other platforms until atomic metadata handling is qualified.
func saveScan(path string, data []byte) error { return os.WriteFile(path, data, 0644) }
