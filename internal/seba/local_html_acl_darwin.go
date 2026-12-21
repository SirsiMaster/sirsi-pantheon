//go:build darwin

package seba

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// The parent and its ancestors must be trusted against replacement by others.
func clearLocalHTMLDirACL(path string) error {
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() {
		return fmt.Errorf("staging directory identity invalid")
	}
	if err := removeMacACL(path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("restrict staging directory: %w", err)
	}
	after, err := os.Lstat(path)
	if err != nil || !after.IsDir() || !os.SameFile(before, after) {
		return fmt.Errorf("staging directory identity changed")
	}
	return nil
}

// The staging directory has already been secured and the file is still empty.
func clearLocalHTMLACL(f *os.File) error {
	before, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat temporary file: %w", err)
	}
	pathInfo, err := os.Lstat(f.Name())
	if err != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(before, pathInfo) {
		return fmt.Errorf("temporary file identity changed")
	}
	if err := removeMacACL(f.Name()); err != nil {
		return err
	}
	pathInfo, err = os.Lstat(f.Name())
	if err != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(before, pathInfo) {
		return fmt.Errorf("temporary file identity changed")
	}
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("restrict temporary file mode: %w", err)
	}
	return nil
}

func removeMacACL(path string) error {
	// macOS chmod -N treats -- as a filename. Use an absolute operand.
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve ACL path: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "/bin/chmod", "-N", absolutePath).Run(); err != nil {
		return fmt.Errorf("remove inherited ACL: %w", err)
	}
	return nil
}
