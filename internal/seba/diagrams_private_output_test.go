package seba

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSebaHTMLPrivateOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and link fixture; Windows ACLs are not qualified")
	}
	diagrams := []*DiagramResult{{Type: DiagramHierarchy, Title: "inert", Mermaid: "graph TD\n A-->B"}}
	renderers := map[string]func(string) error{
		"diagram": func(path string) error { return RenderDiagramsHTML(diagrams, path) },
		"graph": func(path string) error {
			g := NewGraph()
			g.inscribe = func(string, string, string, map[string]string) {}
			return g.RenderHTML(path)
		},
	}
	for name, render := range renderers {
		t.Run(name, func(t *testing.T) {
			t.Run("new-and-existing", func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "diagrams.html")
				for _, existing := range []bool{false, true} {
					if existing {
						if err := os.Chmod(path, 0o644); err != nil {
							t.Fatal(err)
						}
					}
					if err := render(path); err != nil {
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
			for _, link := range []string{"symlink", "hardlink"} {
				t.Run(link+"-target-preserved", func(t *testing.T) {
					dir := t.TempDir()
					target := filepath.Join(dir, "other.txt")
					path := filepath.Join(dir, "diagrams.html")
					if err := os.WriteFile(target, []byte("retain"), 0o600); err != nil {
						t.Fatal(err)
					}
					var err error
					if link == "symlink" {
						err = os.Symlink(target, path)
					} else {
						err = os.Link(target, path)
					}
					if err != nil {
						t.Fatal(err)
					}
					if err := render(path); err != nil {
						t.Fatal(err)
					}
					got, err := os.ReadFile(target)
					if err != nil || string(got) != "retain" {
						t.Fatalf("target changed: bytes=%d error=%v", len(got), err)
					}
					st, err := os.Lstat(path)
					if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
						t.Fatalf("output mode=%v error=%v", st, err)
					}
				})
			}
			t.Run("failed-replacement-keeps-target-and-no-temp", func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "diagrams.html")
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := render(target); err == nil {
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
			t.Run("existing-directory-mode-preserved", func(t *testing.T) {
				dir := t.TempDir()
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := render(filepath.Join(dir, "output.html")); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(dir)
				if err != nil || info.Mode().Perm() != 0o755 {
					t.Fatalf("directory mode changed: %v %v", info, err)
				}
			})
		})
	}
}
