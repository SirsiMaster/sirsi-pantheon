//go:build !darwin && !linux

package vault

import (
	"errors"
	"os"
)

func isMissingCodePath(err error) bool { return os.IsNotExist(err) }

func openCodeSource(string, os.FileInfo) (*os.File, error) {
	return nil, errors.New("safe code-source opening is unsupported on this platform")
}
