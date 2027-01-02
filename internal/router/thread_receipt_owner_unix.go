//go:build darwin || linux

package router

import (
	"os"
	"syscall"
)

func receiptOwnedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid())
}
