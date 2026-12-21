package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise the command in an isolated working directory: generating local
// diagrams must not rewrite a project's publishable documentation.
func TestSebaDiagramHTMLDoesNotWritePublicDocs(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "docs", "seba.html")
	if err := os.WriteFile(public, []byte("retained public document"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(testBinary, "seba", "diagram", "--type", "hierarchy", "--html")
	child.Dir = dir
	child.Env = sirsiTestEnv(dir, filepath.Join(dir, "router.db"))
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("diagram child: %v\n%s", err, out)
	}
	got, err := os.ReadFile(public)
	if err != nil || string(got) != "retained public document" {
		t.Fatalf("public document changed: bytes=%d read_error=%v", len(got), err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".pantheon", "diagrams.html")); err != nil {
		t.Fatalf("local diagram missing: %v", err)
	}
}
