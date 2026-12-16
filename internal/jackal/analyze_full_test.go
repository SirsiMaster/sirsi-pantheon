package jackal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	cancel   context.CancelFunc
	checks   int
	cancelAt int
}

func (c *cancelDuringAnalysis) Err() error {
	c.checks++
	if c.checks > c.cancelAt {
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
	ctx := &cancelDuringAnalysis{Context: base, cancel: cancel, cancelAt: 3}
	got, err := AnalyzeCtx(ctx, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount == 0 || got.TotalSize >= 6 {
		t.Fatalf("canceled scan must report partial result: %+v", got)
	}
}

func TestAnalyzeRetainsEntriesFromPartialRootRead(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "visible"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	partial := func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		return entries, os.ErrPermission
	}
	got, err := analyzeCtx(context.Background(), root, 0, partial)
	if err != nil {
		t.Fatalf("partial root read must preserve results: %v", err)
	}
	if got.Complete || got.IssueCount != 1 || len(got.Entries) != 1 || got.TotalSize != 4 {
		t.Fatalf("root partial result not retained: %+v", got)
	}
}

func TestAnalyzeReportsCancellationAfterEarlierIssue(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "a-private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "z-empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(private, 0700) })
	if _, err := os.ReadDir(private); err == nil {
		t.Skip("current user can read mode-000 directory")
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelDuringAnalysis{Context: base, cancel: cancel, cancelAt: 6}
	got, err := AnalyzeCtx(ctx, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount < 2 {
		t.Fatalf("expected permission and cancellation issues: %+v", got)
	}
	for _, issue := range got.Issues {
		if strings.Contains(issue.Reason, context.Canceled.Error()) {
			return
		}
	}
	t.Fatalf("cancellation missing from issues: %+v", got.Issues)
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

func TestAnalyzeRetainsCancellationBeyondIssueDetailLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxAnalyzeIssues; i++ {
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
	if err := os.Mkdir(filepath.Join(root, "z-empty"), 0700); err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Initial check, three per unreadable directory, then two for z-empty.
	ctx := &cancelDuringAnalysis{Context: base, cancel: cancel, cancelAt: 1 + 3*maxAnalyzeIssues + 2}
	got, err := AnalyzeCtx(ctx, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || got.IssueCount != maxAnalyzeIssues+1 || len(got.Issues) != maxAnalyzeIssues || got.TerminationReason != context.Canceled.Error() {
		t.Fatalf("termination must survive the issue cap: complete=%v issues=%d details=%d reason=%q", got.Complete, got.IssueCount, len(got.Issues), got.TerminationReason)
	}
}
