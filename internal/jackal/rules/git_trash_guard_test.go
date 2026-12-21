package rules

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestGitCustomCleanupRefusesTrashRequest(t *testing.T) {
	called := 0
	rule := &gitRepoRule{name: "fixture", cleanFn: func(context.Context, jackal.Finding, bool) (int64, error) {
		called++
		return 0, nil
	}}
	findings := []jackal.Finding{{Path: "fixture-one"}, {Path: "fixture-two"}}
	for _, dryRun := range []bool{false, true} {
		result, err := rule.Clean(context.Background(), findings, jackal.CleanOptions{UseTrash: true, DryRun: dryRun, Confirm: true})
		if err != nil || called != 0 || result.Cleaned != 0 || result.Skipped != 2 || len(result.Errors) != 2 {
			t.Fatalf("trash=%t: called=%d result=%+v error=%v", dryRun, called, result, err)
		}
	}
	result, err := rule.Clean(context.Background(), findings, jackal.CleanOptions{UseTrash: false, DryRun: true, Confirm: true})
	if err != nil || called != 2 || result.Cleaned != 2 {
		t.Fatalf("explicit non-trash path changed: called=%d result=%+v error=%v", called, result, err)
	}
}

func TestGitCleanupRequiresConfirmationForApply(t *testing.T) {
	called := 0
	rule := &gitRepoRule{name: "fixture", cleanFn: func(context.Context, jackal.Finding, bool) (int64, error) {
		called++
		return 0, nil
	}}
	finding := []jackal.Finding{{Path: "fixture"}}
	if _, err := rule.Clean(context.Background(), finding, jackal.CleanOptions{}); err == nil || called != 0 {
		t.Errorf("unconfirmed custom apply: called=%d error=%v", called, err)
	}
	if _, err := rule.Clean(context.Background(), finding, jackal.CleanOptions{DryRun: true}); err != nil || called != 1 {
		t.Errorf("unconfirmed dry-run: called=%d error=%v", called, err)
	}
	if _, err := rule.Clean(context.Background(), finding, jackal.CleanOptions{Confirm: true}); err != nil || called != 2 {
		t.Errorf("confirmed custom apply: called=%d error=%v", called, err)
	}
	path := filepath.Join(t.TempDir(), "fixture.txt")
	if err := os.WriteFile(path, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileRule := &gitRepoRule{name: "fixture-file"}
	if _, err := fileRule.Clean(context.Background(), []jackal.Finding{{Path: path}}, jackal.CleanOptions{}); err == nil || !strings.Contains(err.Error(), "requires either --dry-run or --confirm") {
		t.Errorf("unconfirmed file apply returned wrong error: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "preserve" {
		t.Errorf("unconfirmed file changed: %q, %v", b, err)
	}
}
