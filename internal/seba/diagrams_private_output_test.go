package seba

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRenderDiagramsHTMLPrivateOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink fixture")
	}
	diagrams := []*DiagramResult{{Type: DiagramHierarchy, Title: "inert", Mermaid: "graph TD\n A-->B"}}
	t.Run("new-and-existing", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "diagrams.html")
		for _, existing := range []bool{false, true} {
			if existing {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := RenderDiagramsHTML(diagrams, path); err != nil {
				t.Fatal(err)
			}
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Mode().Perm(); got != 0o600 {
				t.Fatalf("existing=%t mode=%#o, want 0600", existing, got)
			}
		}
	})
	t.Run("symlink-target-preserved", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "other.txt")
		path := filepath.Join(dir, "diagrams.html")
		if err := os.WriteFile(target, []byte("retain"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if err := RenderDiagramsHTML(diagrams, path); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "retain" {
			t.Fatalf("symlink target changed: bytes=%d error=%v", len(got), err)
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Fatalf("output mode=%v error=%v", st, err)
		}
	})
	t.Run("failed-replacement-keeps-target-and-no-temp", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "diagrams.html")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := RenderDiagramsHTML(diagrams, target); err == nil {
			t.Fatal("expected directory replacement failure")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "diagrams.html" || !entries[0].IsDir() {
			t.Fatalf("target or temp files changed: %v", entries)
		}
	})

}
