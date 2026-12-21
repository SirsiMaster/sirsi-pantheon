package seba

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileHotspotsHandlesRealGitPaths(t *testing.T) {
	dir := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	run("init", "-q")
	paths := []string{"evil\"quote#1.go", "back\\slash.go", "unicode-𓆄.go", "line\nbreak.go", "entity#quot;&<x>.go", "a-long-filename-with-common-prefix-one.go", "a-long-filename-with-common-prefix-two.go"}
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "--all")
	run("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	d, err := generateFileHotspots(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"evil#quot;quote#35;1.go", "back\\slash.go", "unicode-𓆄.go", "line#10;break.go", "entity#35;quot;#amp;#lt;x#gt;.go", paths[5], paths[6]} {
		if !strings.Contains(d.Mermaid, `"`+want+`"`) {
			t.Fatalf("missing label %q in %s", want, d.Mermaid)
		}
	}
}
