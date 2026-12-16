package guard

import "testing"

func TestUnverifiedFindingNeverAuthorizesRepair(t *testing.T) {
	finding := DiagnosticFinding{Check: "binary-drift", Severity: SeverityWarn, Unverified: true, Fix: "sirsi self-update"}
	if route := ResolutionFor(finding); route != ResolutionMaatReview {
		t.Fatalf("unverified finding with stale fix resolved to %q", route)
	}
	if cmd := RemediationFor(finding); cmd != "" {
		t.Fatalf("unverified finding offered remediation %q", cmd)
	}
	if kind := remediationKind(finding); kind != "" {
		t.Fatalf("unverified finding carried repair kind %q", kind)
	}
}
