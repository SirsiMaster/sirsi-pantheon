package jackal

import (
	"strings"
	"testing"
)

func TestStaleBranchAdvisoryDoesNotRecommendDeletion(t *testing.T) {
	result := &ScanResult{Findings: []Finding{{RuleName: "git_stale_branches", Severity: SeveritySafe}}}
	EnrichAdvisory(result)
	f := result.Findings[0]
	if f.CanFix || strings.Contains(f.Remediation, "branch -D") || !strings.Contains(f.Advisory, "not checked") {
		t.Fatalf("unverified branch was presented as safely removable: %+v", f)
	}
}
