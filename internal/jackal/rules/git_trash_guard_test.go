package rules

import (
	"context"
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
