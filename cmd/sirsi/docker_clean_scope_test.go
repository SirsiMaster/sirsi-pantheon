package main

import (
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestSelectCleanTargetsExcludesLegacyDockerFindings(t *testing.T) {
	findings := []jackal.Finding{
		{RuleName: "docker_dangling_images", Severity: jackal.SeveritySafe},
		{RuleName: "safe_cache", Severity: jackal.SeveritySafe},
	}
	for _, includeCaution := range []bool{false, true} {
		got := selectCleanTargets(findings, includeCaution)
		if len(got) != 1 || got[0].RuleName != "safe_cache" {
			t.Fatalf("targets = %+v", got)
		}
	}
}
