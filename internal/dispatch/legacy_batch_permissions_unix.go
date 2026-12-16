//go:build !windows

package dispatch

import (
	"os"
	"syscall"
)

func privateLegacyBatchEntry(info os.FileInfo, directory, private bool) bool {
	if info == nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return false
	}
	if private && info.Mode().Perm()&0077 != 0 {
		return false
	}
	if directory && !info.IsDir() {
		return false
	}
	if !directory && !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
