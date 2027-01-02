package thoth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewSyncMatchesNativeProjectionWithoutWriting(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".thoth")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.yaml"), []byte("authored\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "internal", "one"), 0700); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewSync(SyncOptions{RepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "memory.yaml" {
		t.Fatalf("preview modified fixture: %v %v", entries, err)
	}
	if !strings.Contains(preview, "module_count: 1\n") {
		t.Fatalf("preview: %q", preview)
	}
	if err := syncWithRecorder(SyncOptions{RepoRoot: root}, func(string, string, string, map[string]string) {}); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(dir, "stats.generated.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	stripTimestamp := func(s string) string {
		var lines []string
		for _, line := range strings.Split(s, "\n") {
			if !strings.HasPrefix(line, "# Last updated:") {
				lines = append(lines, line)
			}
		}
		return strings.Join(lines, "\n")
	}
	if stripTimestamp(preview) != stripTimestamp(string(written)) {
		t.Fatalf("preview differs from written projection")
	}
}

func TestPreviewSyncRejectsUninitializedProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := PreviewSync(SyncOptions{RepoRoot: root}); err == nil {
		t.Fatal("missing memory must fail")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preview changed uninitialized project: %v %v", entries, err)
	}
}
