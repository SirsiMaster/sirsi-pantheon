//go:build darwin

package verdict

import (
	"time"

	"golang.org/x/sys/unix"
)

func statMtime(s unix.Stat_t) time.Time { return time.Unix(s.Mtim.Sec, s.Mtim.Nsec) }
func sameMetadata(a, b unix.Stat_t) bool {
	return a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim && a.Nlink == b.Nlink
}
