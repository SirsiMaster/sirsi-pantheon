package rules

import (
	"os"
	"os/exec"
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

func TestActiveDevRepoSeesUntrackedFilesWhenConfigHidesThem(t *testing.T) {
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(gitTestEnv(), "GIT_AUTHOR_DATE=2001-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2001-01-01T00:00:00Z")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Fixture")
	run("config", "user.email", "fixture@example.invalid")
	run("commit", "--allow-empty", "-m", "fixture")
	run("config", "branch.main.remote", ".")
	run("config", "branch.main.merge", "refs/heads/main")
	run("config", "status.showUntrackedFiles", "no")
	if isActiveDevRepo(repo) {
		t.Fatal("old, clean, fully observed checkout should be inactive")
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("work"), 0644); err != nil {
		t.Fatal(err)
	}
	if !isActiveDevRepo(repo) {
		t.Fatal("untracked work must not be hidden by status.showUntrackedFiles=no")
	}
}
