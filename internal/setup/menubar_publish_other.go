//go:build !darwin && !linux

package setup

import (
	"errors"
	"os"
	"path/filepath"
)

// The LaunchAgent installer is macOS-only; retain the portable create-only
// helper for callers and tests on other platforms.
func publishFreshMenubarPlist(path string, content []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pantheon-menubar-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0644); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Link(tmp, path)
}

func publishFreshMenubarPlistWithIdentity(string, []byte) (*os.File, error) {
	return nil, errors.New("menubar agent identity is unavailable on this platform")
}

func verifyPublishedMenubarPlist(string, *os.File, []byte) error {
	return errors.New("menubar agent identity is unavailable on this platform")
}
