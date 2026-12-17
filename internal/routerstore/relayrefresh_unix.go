//go:build unix

package routerstore

import (
	"os"
	"syscall"
)

// relayImageStat follows symlinks (os.Executable may return one). regular is a
// regular file with an exec bit; trusted adds: owned by root or this uid and
// not group/other writable, so a refresh never runs someone else's bytes.
func relayImageStat(path string) (img relayImage, regular, trusted bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return relayImage{}, false, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return relayImage{}, false, false
	}
	m := fi.Mode()
	img = relayImage{dev: uint64(st.Dev), ino: uint64(st.Ino), size: fi.Size(), mtime: fi.ModTime().UnixNano()} //nolint:unconvert // Dev is int32 on darwin
	regular = m.IsRegular() && m.Perm()&0o111 != 0
	trusted = regular && (st.Uid == 0 || int(st.Uid) == os.Geteuid()) && m.Perm()&0o022 == 0
	return img, regular, trusted
}
