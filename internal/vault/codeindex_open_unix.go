//go:build darwin || linux

package vault

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func isMissingCodePath(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR)
}

// Do not follow a final-component symlink or block on a substituted FIFO.
// Bind the opened file to the entry observed by the walker before reading.
func openCodeSource(path string, observed os.FileInfo) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("open source descriptor")
	}
	actual, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !actual.Mode().IsRegular() || !os.SameFile(observed, actual) {
		_ = f.Close()
		return nil, fmt.Errorf("source changed during scan")
	}
	return f, nil
}
