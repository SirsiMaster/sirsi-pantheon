//go:build !darwin

package jackal

import (
	"fmt"
	"os"
)

// Other platforms do not yet have a qualified metadata-preserving replacement.
func createReplacementScan(_, _ string, _ os.FileInfo) (*os.File, error) {
	return nil, fmt.Errorf("scan replacement is not supported on this platform")
}

// Preserve existing behavior on other platforms until atomic metadata handling is qualified.
func saveScan(path string, data []byte) error { return os.WriteFile(path, data, 0644) }

func cleanupScanStage(name, dir string) error {
	if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
