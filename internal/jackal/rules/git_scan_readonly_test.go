package rules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestStaleBranchScanPreservesLocalRemoteTracking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_COUNT", "0")
	template := filepath.Join(home, "empty-template")
	if err := os.Mkdir(template, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", template)
	repo := filepath.Join(home, "repo")
	origin := filepath.Join(home, "origin.git")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(gitTestEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TEMPLATE_DIR="+template)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture failed: %v: %s", err, out)
		}
	}
	run("init", "--bare", origin)
	run("init", "-b", "main", repo)
	run("-C", repo, "config", "core.hooksPath", os.DevNull)
	run("-C", repo, "commit", "--allow-empty", "-m", "initial")
	run("-C", repo, "remote", "add", "origin", origin)
	run("-C", repo, "push", "-u", "origin", "main")
	run("-C", repo, "checkout", "-b", "feature/fixture")
	run("-C", repo, "commit", "--allow-empty", "-m", "misleading: gone]")
	run("-C", repo, "push", "-u", "origin", "feature/fixture")
	run("-C", repo, "checkout", "main")
	// The only remote touched is this disposable local bare repository.
	run("--git-dir", origin, "update-ref", "-d", "refs/heads/feature/fixture")
	run("-C", repo, "show-ref", "--verify", "refs/remotes/origin/feature/fixture")
	if findings := analyzeStaleBranches(context.Background(), repo); len(findings) != 0 {
		t.Fatalf("commit subject or remote state misread as local missing ref: %+v", findings)
	}
	// A read-only scan must not prune the retained local tracking ref.
	run("-C", repo, "show-ref", "--verify", "refs/remotes/origin/feature/fixture")
	// A missing local tracking ref is a warning, not proof of remote deletion.
	run("-C", repo, "update-ref", "-d", "refs/remotes/origin/feature/fixture")
	findings := analyzeStaleBranches(context.Background(), repo)
	if len(findings) != 1 || findings[0].Severity != jackal.SeverityWarning || !strings.Contains(findings[0].Description, "remote not checked") || !strings.HasSuffix(findings[0].Path, "/feature/fixture") {
		t.Fatalf("unexpected local-only observation: %+v", findings)
	}
	// Older scans may have persisted a safe classification; direct cleaning
	// must refuse it even outside Trash mode and preserve the branch.
	findings[0].Severity = jackal.SeveritySafe
	result, err := NewStaleBranchesRule().Clean(context.Background(), findings, jackal.CleanOptions{Confirm: true})
	if err != nil || result.Cleaned != 0 || result.Skipped != 1 || len(result.Errors) != 1 {
		t.Fatalf("unverified stale branch was accepted: %+v, %v", result, err)
	}
	run("-C", repo, "show-ref", "--verify", "refs/heads/feature/fixture")
	run("-C", repo, "checkout", "feature/fixture")
	if current := analyzeStaleBranches(context.Background(), repo); len(current) != 0 {
		t.Fatalf("current branch should remain excluded: %+v", current)
	}
}
