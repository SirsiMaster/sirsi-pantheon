//go:build darwin

package main

import (
	"fmt"
	"os"
	"syscall"
)

func ghostIdentityOf(info os.FileInfo) (ghostIdentity, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return ghostIdentity{}, fmt.Errorf("ghost residual identity unavailable")
	}
	return ghostIdentity{Device: uint64(st.Dev), Inode: st.Ino, UID: st.Uid, Mode: uint32(st.Mode), Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), CtimeNS: st.Ctimespec.Nano()}, nil
}
