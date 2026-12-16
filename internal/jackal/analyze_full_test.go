package jackal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAnalyzeIncludesHiddenEntriesWithoutCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 23; i++ {
		name := fmt.Sprintf(".hidden-%02d", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 23 || got.TotalSize != 23 {
		t.Fatalf("got %d entries and %d bytes; want all 23 hidden entries and bytes", len(got.Entries), got.TotalSize)
	}
}

func TestAnalyzeReportsDepthLimit(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "top", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top", "direct"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top", "nested", "omitted"), []byte("no"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := AnalyzeCtx(context.Background(), root, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount == 0 || got.TotalSize != 2 {
		t.Fatalf("limited scan = complete %v, issues %d, logical %d; want incomplete with 2 bytes", got.Complete, got.IssueCount, got.TotalSize)
	}
}

func TestAnalyzeDoesNotFollowDirectorySymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "large"), make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete || len(got.Entries) != 1 || got.TotalSize >= 8192 {
		t.Fatalf("unexpected traversal through symlink: %+v", got)
	}
}

// This context deterministically cancels after traversal has begun.
type cancelDuringAnalysis struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelDuringAnalysis) Err() error {
	c.checks++
	if c.checks > 3 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestAnalyzeMarksCanceledTraversalIncomplete(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 6; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%d", i)), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelDuringAnalysis{Context: base, cancel: cancel}
	got, err := AnalyzeCtx(ctx, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount == 0 || got.TotalSize >= 6 {
		t.Fatalf("canceled scan must report partial result: %+v", got)
	}
}

func TestAnalyzeReportsUnreadableDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("current user can read mode-000 directory")
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount == 0 || len(got.Issues) == 0 {
		t.Fatalf("unreadable directory must be reported: %+v", got)
	}
}

func TestAnalyzeKeepsIssueCountBeyondDetailLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxAnalyzeIssues+5; i++ {
		dir := filepath.Join(root, fmt.Sprintf("private-%02d", i))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	}
	if _, err := os.ReadDir(filepath.Join(root, "private-00")); err == nil {
		t.Skip("current user can read mode-000 directory")
	}
	got, err := AnalyzeCtx(context.Background(), root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount != maxAnalyzeIssues+5 || len(got.Issues) != maxAnalyzeIssues {
		t.Fatalf("issues count=%d details=%d complete=%v", got.IssueCount, len(got.Issues), got.Complete)
	}
}
