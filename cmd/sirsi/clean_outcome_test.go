package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestCleanApplyOutcomeReportsPartialFailure(t *testing.T) {
	result := &jackal.CleanResult{Cleaned: 1, Skipped: 1, BytesFreed: 1024,
		Errors: []error{errors.New("trash unavailable for \x1b[31mfixture")}}
	out, err := cleanApplyOutcome(result, time.Second)
	if err == nil || !strings.Contains(out.Summary, "incomplete") || len(out.Errors) != 1 {
		t.Fatalf("partial cleanup presented as success: %+v, %v", out, err)
	}
	if strings.Contains(out.Errors[0], "\x1b") || strings.Contains(out.Errors[0], "fixture") {
		t.Fatalf("untrusted error details leaked: %q", out.Errors[0])
	}
	encoded, marshalErr := json.Marshal(out)
	if marshalErr != nil || !strings.Contains(string(encoded), `"errors"`) || strings.Contains(string(encoded), "reclaimed") {
		t.Fatalf("incorrect structured partial result: %s, %v", encoded, marshalErr)
	}
}

func TestRunJudgeReturnsErrorForUnknownRule(t *testing.T) {
	const helper = "PANTHEON_CLEAN_OUTCOME_FIXTURE_HOME"
	if os.Getenv(helper) == "" || os.Getenv(helper) != os.Getenv("HOME") || len(os.Args) != 3 ||
		os.Args[1] != "-test.run=^TestRunJudgeReturnsErrorForUnknownRule$" || os.Args[2] != "-test.count=1" {
		home := t.TempDir()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRunJudgeReturnsErrorForUnknownRule$", "-test.count=1")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "HOME=") && !strings.HasPrefix(item, helper+"=") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		cmd.Env = append(cmd.Env, "HOME="+home, helper+"="+home)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated command fixture: %v: %s", err, output)
		}
		parts := strings.SplitN(string(output), "CLEAN_FIXTURE_PREVIEW_START\n", 2)
		if len(parts) != 2 || !strings.Contains(parts[1], "No findings eligible for Trash cleanup") || strings.Contains(parts[1], "would be cleaned") {
			t.Fatalf("preview did not exclude Git maintenance: %s", output)
		}
		return
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	oldDry, oldConfirm, oldYes, oldCaution, oldOnly := anubisDryRun, anubisConfirm, anubisYes, anubisIncludeCaution, anubisOnly
	t.Cleanup(func() {
		anubisDryRun, anubisConfirm, anubisYes, anubisIncludeCaution, anubisOnly = oldDry, oldConfirm, oldYes, oldCaution, oldOnly
	})
	anubisDryRun, anubisConfirm, anubisYes, anubisIncludeCaution, anubisOnly = false, true, true, false, nil
	// The unknown rule causes a real engine error without executing a cleanup.
	scan := &jackal.ScanResult{Findings: []jackal.Finding{{RuleName: "fixture_missing_rule",
		Path: filepath.Join(home, "fixture"), Severity: jackal.SeveritySafe, SizeBytes: 123}}}
	if err := jackal.Persist(scan, 0); err != nil {
		t.Fatal(err)
	}
	if err := runJudge(context.Background()); err == nil || !strings.Contains(err.Error(), "cleanup incomplete") {
		t.Fatalf("runJudge must return the engine failure: %v", err)
	}
	if err := jackal.Persist(&jackal.ScanResult{Findings: []jackal.Finding{{RuleName: "git_stale_branches",
		Path: filepath.Join(home, "fixture-git-ref"), Severity: jackal.SeveritySafe}}}, 0); err != nil {
		t.Fatal(err)
	}
	anubisDryRun, anubisConfirm, anubisYes = true, false, false
	fmt.Fprintln(os.Stderr, "CLEAN_FIXTURE_PREVIEW_START")
	if err := runJudge(context.Background()); err != nil {
		t.Fatalf("preview failed: %v", err)
	}
}

func TestSelectCleanTargetsExcludesNonTrashGitOperations(t *testing.T) {
	findings := []jackal.Finding{
		{RuleName: "git_stale_branches", Severity: jackal.SeveritySafe},
		{RuleName: "git_merged_branches", Severity: jackal.SeveritySafe},
		{RuleName: "git_large_objects", Severity: jackal.SeveritySafe},
		{RuleName: "git_orphaned_worktrees", Severity: jackal.SeveritySafe},
		{RuleName: "git_reflog_bloat", Severity: jackal.SeverityCaution},
		{RuleName: "oversized_repos", Severity: jackal.SeverityCaution},
		{RuleName: "git_untracked_artifacts", Severity: jackal.SeveritySafe},
	}
	got := selectCleanTargets(findings, true)
	if len(got) != 1 || got[0].RuleName != "git_untracked_artifacts" {
		t.Fatalf("unexpected Trash-eligible Git targets: %+v", got)
	}
}

func TestCleanApplyOutcomeDoesNotClaimDiskReclaimed(t *testing.T) {
	out, err := cleanApplyOutcome(&jackal.CleanResult{Cleaned: 1, BytesFreed: 1024}, 0)
	if err != nil || strings.Contains(strings.ToLower(out.Summary), "reclaim") || len(out.Errors) != 0 {
		t.Fatalf("unexpected successful outcome: %+v, %v", out, err)
	}
	if len(out.Evidence) < 2 || out.Evidence[1].Label != "Estimated target size" {
		t.Fatalf("size not qualified as an estimate: %+v", out.Evidence)
	}
}

func TestCleanApplyOutcomeBoundsErrorDetails(t *testing.T) {
	errs := make([]error, 7)
	for i := range errs {
		errs[i] = errors.New("fixture")
	}
	out, err := cleanApplyOutcome(&jackal.CleanResult{Errors: errs}, 0)
	if err == nil || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "7 cleanup errors") {
		t.Fatalf("unexpected bounded errors: %+v, %v", out.Errors, err)
	}
}
