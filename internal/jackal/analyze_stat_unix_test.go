//go:build darwin || linux

package jackal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestAnalyzeCountsHardlinkedBlocksOnce(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "a")
	if err := os.WriteFile(first, make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, filepath.Join(root, "b")); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	info, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := analyzeFileMetadata(info)
	if !ok {
		t.Fatal("allocation metadata unavailable")
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	var entryBlocks int64
	for _, entry := range got.Entries {
		entryBlocks += entry.AllocatedBytes
	}
	if !got.Complete || !got.AllocationAvailable || got.TotalSize != 16384 || entryBlocks != meta.allocated {
		t.Fatalf("got complete=%v allocation=%v logical=%d entry allocation=%d; want true, true, 16384, %d", got.Complete, got.AllocationAvailable, got.TotalSize, entryBlocks, meta.allocated)
	}
}

func TestAnalyzeUsesAllocatedBlocksForSparseFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sparse")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 * 1024 * 1024); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := analyzeFileMetadata(info)
	if !ok {
		t.Fatal("allocation metadata unavailable")
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Size != 64*1024*1024 || got.Entries[0].AllocatedBytes != meta.allocated {
		t.Fatalf("sparse file logical/allocated mismatch: %+v", got.Entries)
	}
}

func TestAnalyzeReportsFilesystemAvailableSeparately(t *testing.T) {
	root := t.TempDir()
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.VolumeAvailableKnown || got.VolumeAvailableBytes < 0 {
		t.Fatalf("filesystem availability was not reported: %+v", got)
	}
	if _, ok := analyzeVolumeAvailable(filepath.Join(root, "missing")); ok {
		t.Fatal("missing path must not report filesystem availability")
	}
}
