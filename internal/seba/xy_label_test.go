package seba

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// clearGitEnv strips every GIT_* variable for this test. The Ma'at pre-push
// hook runs `go test` with GIT_DIR set by git itself; leaked into git
// subprocesses it targets the REAL repo regardless of cmd.Dir.
func clearGitEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") {
			key, _, _ := strings.Cut(kv, "=")
			t.Setenv(key, "") // registers restore
			os.Unsetenv(key)
		}
	}
}

func TestFileHotspotsHandlesRealGitPaths(t *testing.T) {
	clearGitEnv(t)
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
	paths := []string{"unicode-𓆄.go", "a-long-filename-with-common-prefix-one.go", "a-long-filename-with-common-prefix-two.go", "a/config.go", "b/config.go"}
	if runtime.GOOS != "windows" {
		paths = append(paths, "evil\"quote#1.go", "back\\slash.go", "line\nbreak.go", "entity#quot;&<x>.go")
	}
	for _, name := range paths {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "--all")
	run("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	d, err := generateFileHotspots(dir)
	if err != nil {
		t.Fatal(err)
	}
	wants := []string{"unicode-𓆄.go", "a-long-filename-with-common-prefix-one.go", "a-long-filename-with-common-prefix-two.go", "a/config.go", "b/config.go"}
	if runtime.GOOS != "windows" {
		wants = append(wants, "evil#quot;quote#35;1.go", "back\\slash.go", "line#10;break.go", "entity#35;quot;#amp;#lt;x#gt;.go")
	}
	for _, want := range wants {
		if !strings.Contains(d.Mermaid, `"`+want+`"`) {
			t.Fatalf("missing label %q in %s", want, d.Mermaid)
		}
	}
}
