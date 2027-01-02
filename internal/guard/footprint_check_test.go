package guard

import (
	"errors"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
)

// The 16 GB target machine must be exercisable from a 48 GB dev box, so the
// thresholds are fractions of RAM rather than absolute bytes. This pins that a
// footprint which is unremarkable on a workstation is CRITICAL on the machine
// Sirsi actually targets.
func TestFootprintThresholdsScaleWithMachine(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		name     string
		ram      int64
		worst    int64
		wantCrit bool
		wantWarn bool
	}{
		{"6 GB on a 48 GB workstation is fine", 48 * gib, 6 * gib, false, false},
		// The scaling point: identical footprint, opposite verdicts.
		{"6 GB on a 16 GB laptop WARNS (38%)", 16 * gib, 6 * gib, false, true},
		{"9 GB on a 16 GB laptop is CRITICAL (56%)", 16 * gib, 9 * gib, true, false},
		{"the real 2026-07-27 broker: 40.5 GB of 48 GB", 48 * gib, 40 * gib, true, false},
		{"a third of the machine warns", 48 * gib, 17 * gib, false, true},
	}
	for _, c := range cases {
		frac := float64(c.worst) / float64(c.ram)
		gotCrit := frac >= footprintCriticalFraction
		gotWarn := !gotCrit && frac >= footprintWarnFraction
		if gotCrit != c.wantCrit || gotWarn != c.wantWarn {
			t.Errorf("%s: frac=%.2f crit=%v warn=%v, want crit=%v warn=%v",
				c.name, frac, gotCrit, gotWarn, c.wantCrit, c.wantWarn)
		}
	}
}

// memSize is the single chokepoint that keeps RSS from being read directly.
// Reading .RSS is how the gemma broker stayed invisible through three OOMs, so
// the fallback must only engage when footprint is genuinely unavailable.
func TestMemSizePrefersFootprint(t *testing.T) {
	const gib = int64(1) << 30
	// The real divergence measured on the broker: 4.71 GB resident, 29.4 GB footprint.
	if got := memSize(ProcessInfo{RSS: 4 * gib, Footprint: 29 * gib}); got != 29*gib {
		t.Errorf("memSize used RSS over footprint: got %d GB", got/gib)
	}
	// Non-darwin / dead pid: footprint unavailable, RSS is all there is.
	if got := memSize(ProcessInfo{RSS: 4 * gib, Footprint: 0}); got != 4*gib {
		t.Errorf("memSize did not fall back to RSS: got %d", got)
	}
}

func TestProcessFootprintMeasuredAndUnavailable(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		name       string
		ram        string
		procs      []ProcessInfo
		err        error
		severity   DiagnosticSeverity
		unverified bool
		message    string
		health     HealthStatus
	}{
		{"current high", "17179869184", []ProcessInfo{{PID: 1, Name: "live", Footprint: 9 * gib, PeakFootprint: 9 * gib}}, nil, SeverityCritical, false, "currently holds", HealthRed},
		{"old peak only", "17179869184", []ProcessInfo{{PID: 1, Name: "old", Footprint: 2 * gib, PeakFootprint: 9 * gib}}, nil, SeverityWarn, false, "lifetime peak", HealthAmber},
		{"current beats higher past peak", "17179869184", []ProcessInfo{{PID: 1, Name: "old", Footprint: gib, PeakFootprint: 12 * gib}, {PID: 2, Name: "live", Footprint: 9 * gib, PeakFootprint: 9 * gib}}, nil, SeverityCritical, false, "live (pid 2) currently holds", HealthRed},
		{"small current", "17179869184", []ProcessInfo{{PID: 1, Name: "small", Footprint: gib, PeakFootprint: 2 * gib}}, nil, SeverityOK, false, "largest measured current", HealthGreen},
		{"current warning", "17179869184", []ProcessInfo{{PID: 1, Name: "live", Footprint: 6 * gib, PeakFootprint: 6 * gib}}, nil, SeverityWarn, false, "currently holds", HealthAmber},
		{"peak without current", "17179869184", []ProcessInfo{{PID: 1, Name: "old", PeakFootprint: 9 * gib}}, nil, SeverityWarn, true, "lifetime peak", HealthAmber},
		{"small peak without current", "17179869184", []ProcessInfo{{PID: 1, Name: "old", PeakFootprint: gib}}, nil, SeverityWarn, true, "current process footprints unavailable", HealthAmber},
		{"RAM unavailable", "-1", nil, nil, SeverityWarn, true, "RAM size unavailable", HealthAmber},
		{"census failed", "17179869184", nil, errors.New("fixture failure"), SeverityWarn, true, "process list unavailable", HealthAmber},
		{"empty census", "17179869184", nil, nil, SeverityWarn, true, "process list unavailable", HealthAmber},
		{"footprints unavailable", "17179869184", []ProcessInfo{{PID: 1, Name: "unknown"}}, nil, SeverityWarn, true, "footprint unavailable", HealthAmber},
		{"partial census", "17179869184", []ProcessInfo{{PID: 1, Name: "small", Footprint: gib}, {PID: 2, Name: "unknown"}}, nil, SeverityWarn, true, "largest measured current", HealthAmber},
		{"current high despite missing", "17179869184", []ProcessInfo{{PID: 1, Name: "live", Footprint: 9 * gib}, {PID: 2, Name: "unknown"}}, nil, SeverityCritical, false, "currently holds", HealthRed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &platform.Mock{CommandResults: map[string]string{"sysctl -n hw.memsize": tc.ram}}
			var report DoctorReport
			checkProcessFootprintWith(p, &report, func(platform.Platform) ([]ProcessInfo, error) { return tc.procs, tc.err })
			if len(report.Findings) != 1 {
				t.Fatalf("findings = %#v", report.Findings)
			}
			f := report.Findings[0]
			if f.Severity != tc.severity || f.Unverified != tc.unverified || !strings.Contains(f.Message, tc.message) {
				t.Fatalf("finding = %#v", f)
			}
			if strings.Contains(strings.ToLower(f.Message+f.Detail), "jetsam") {
				t.Fatalf("unsupported claim: %#v", f)
			}
			if got := classifyHealth(report.Findings); got != tc.health {
				t.Fatalf("health = %s, want %s", got, tc.health)
			}
			if f.Unverified && (remediationCommand(f) != "" || resolutionRoute(f) != ResolutionMaatReview) {
				t.Fatalf("unverified remediation: %#v", f)
			}
		})
	}
}
