package osiris

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Use real git output: porcelain's leading space is significant and a mock
// that returns an untrimmed string cannot exercise the command boundary.
func TestAssessRealGitStatusColumns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stage    bool
		editMore bool
		staged   int
		modified int
	}{
		{name: "unstaged", modified: 1},
		{name: "staged", stage: true, staged: 1},
		{name: "staged and unstaged", stage: true, editMore: true, staged: 1, modified: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := tempRepo(t)
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			path := filepath.Join(dir, "tracked.txt")
			if err := os.WriteFile(path, []byte("baseline\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git("add", "tracked.txt")
			git("commit", "-qm", "baseline")
			if err := os.WriteFile(path, []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.stage {
				git("add", "tracked.txt")
			}
			if tc.editMore {
				if err := os.WriteFile(path, []byte("changed again\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Assess(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got.UncommittedFiles != 1 || got.StagedFiles != tc.staged || got.ModifiedFiles != tc.modified {
				t.Fatalf("got total=%d staged=%d modified=%d; want 1, %d, %d", got.UncommittedFiles, got.StagedFiles, got.ModifiedFiles, tc.staged, tc.modified)
			}
		})
	}
}
