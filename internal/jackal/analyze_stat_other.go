//go:build !darwin && !linux

package jackal

import "os"

type analyzeFileID struct{ device, inode uint64 }
type analyzeMetadata struct {
	id        analyzeFileID
	links     uint64
	allocated int64
}

func analyzeFileMetadata(os.FileInfo) (analyzeMetadata, bool) { return analyzeMetadata{}, false }

func analyzeVolumeAvailable(string) (int64, bool) { return 0, false }
