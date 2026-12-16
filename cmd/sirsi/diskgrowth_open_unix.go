//go:build darwin || linux

package main

import (
	"os"
	"syscall"
)

// Nonblocking open prevents a substituted FIFO from hanging the comparison.
// O_NOFOLLOW refuses a symlink as the final snapshot path component.
func openGrowthSnapshot(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}
