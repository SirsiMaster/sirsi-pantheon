//go:build darwin || linux

package jackal

import (
	"math"
	"os"
	"syscall"
)

type analyzeFileID struct{ device, inode uint64 }
type analyzeMetadata struct {
	id        analyzeFileID
	links     uint64
	allocated int64
}

func analyzeFileMetadata(info os.FileInfo) (analyzeMetadata, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Blocks < 0 || st.Blocks > math.MaxInt64/512 {
		return analyzeMetadata{}, false
	}
	return analyzeMetadata{
		id:    analyzeFileID{device: uint64(st.Dev), inode: uint64(st.Ino)},
		links: uint64(st.Nlink), allocated: st.Blocks * 512,
	}, true
}

func analyzeVolumeAvailable(path string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil || st.Bsize <= 0 {
		return 0, false
	}
	blockSize := uint64(st.Bsize)
	available := uint64(st.Bavail)
	if available > uint64(math.MaxInt64)/blockSize {
		return 0, false
	}
	return int64(available * blockSize), true
}
