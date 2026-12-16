package rules

import (
	"os"
	"path/filepath"
	"testing"
)

// An incomplete Git observation must never make an old checkout appear safe.
func TestActiveDevRepoRequiresCompleteGitObservation(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$3" in
  log) if [ "$GIT_FIXTURE_FAILURE" = timestamp ]; then echo invalid; else echo 1; fi ;;
  status) if [ "$GIT_FIXTURE_FAILURE" = status ]; then exit 1; fi ;;
  rev-list) if [ "$GIT_FIXTURE_FAILURE" = upstream ]; then exit 1; fi; echo 0 ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		failure string
		active  bool
	}{{"", false}, {"status", true}, {"upstream", true}, {"timestamp", true}} {
		t.Run(tc.failure, func(t *testing.T) {
			t.Setenv("GIT_FIXTURE_FAILURE", tc.failure)
			if got := isActiveDevRepo(repo); got != tc.active {
				t.Fatalf("failure %q: active=%v, want %v", tc.failure, got, tc.active)
			}
		})
	}
}
