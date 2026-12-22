//go:build !darwin

package platform

// moveIntoTrash is unavailable off macOS.
func moveIntoTrash(_, _ string) error { return errTrashUnsupported }
