package guard

import (
	"fmt"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
)

// Footprint thresholds as a FRACTION OF PHYSICAL RAM, not absolute bytes.
//
// Relative thresholds identify a large single-process footprint across different
// machine sizes. They indicate potential risk, not a measured system-wide
// pressure state or a prediction of a kernel termination.
const (
	footprintWarnFraction     = 0.33 // one process holding a third of RAM
	footprintCriticalFraction = 0.50 // one process holding half of RAM
)

// checkProcessFootprint reports current footprint separately from lifetime peaks.
func checkProcessFootprint(p platform.Platform, report *DoctorReport) {
	checkProcessFootprintWith(p, report, getPhysicalProcessListWith)
}

// The census seam permits synthetic tests without probing host processes.
func checkProcessFootprintWith(p platform.Platform, report *DoctorReport, census func(platform.Platform) ([]ProcessInfo, error)) {
	finding := DiagnosticFinding{Check: "Process Footprint"}
	unknown := func(message string) {
		finding.Severity = SeverityWarn
		finding.Unverified = true
		finding.Message = message
		report.Findings = append(report.Findings, finding)
	}
	totalRAM := totalPhysicalRAM(p)
	if totalRAM <= 0 {
		unknown("physical RAM size unavailable — footprint check unverified")
		return
	}
	procs, err := census(p)
	if err != nil || len(procs) == 0 {
		unknown("process list unavailable or empty — footprint check unverified")
		return
	}
	var live, peak ProcessInfo
	missing := 0
	for _, pr := range procs {
		if pr.Footprint <= 0 {
			missing++
		} else if pr.Footprint > live.Footprint {
			live = pr
		}
		if pr.PeakFootprint > peak.PeakFootprint {
			peak = pr
		}
	}
	if live.Footprint == 0 && peak.PeakFootprint == 0 {
		unknown("physical footprint unavailable — footprint check unverified")
		return
	}
	liveFraction := float64(live.Footprint) / float64(totalRAM)
	peakFraction := float64(peak.PeakFootprint) / float64(totalRAM)
	switch {
	case liveFraction >= footprintCriticalFraction:
		finding.Severity = SeverityCritical
		finding.Message = fmt.Sprintf("%s (pid %d) currently holds %.1f GB of %.0f GB RAM (%.0f%%) — high single-process footprint; memory pressure may affect the system",
			processDisplayName(p, live), live.PID, fpGB(live.Footprint), fpGB(totalRAM), liveFraction*100)
	case liveFraction >= footprintWarnFraction:
		finding.Severity = SeverityWarn
		finding.Message = fmt.Sprintf("%s (pid %d) currently holds %.1f GB of %.0f GB RAM (%.0f%%) — elevated single-process footprint",
			processDisplayName(p, live), live.PID, fpGB(live.Footprint), fpGB(totalRAM), liveFraction*100)
	case peakFraction >= footprintWarnFraction:
		finding.Severity = SeverityWarn
		finding.Historical = true
		finding.Message = fmt.Sprintf("%s (pid %d) had a lifetime peak of %.1f GB of %.0f GB RAM (%.0f%%) — a past spike, not current pressure",
			processDisplayName(p, peak), peak.PID, fpGB(peak.PeakFootprint), fpGB(totalRAM), peakFraction*100)
	case live.Footprint == 0:
		finding.Severity = SeverityWarn
		finding.Unverified = true
		finding.Message = "current process footprints unavailable — current risk unverified"
	default:
		finding.Severity = SeverityOK
		finding.Message = fmt.Sprintf("largest measured current footprint: %s %.1f GB of %.0f GB RAM (%.0f%%)",
			processDisplayName(p, live), fpGB(live.Footprint), fpGB(totalRAM), liveFraction*100)
	}
	if live.Footprint > 0 {
		finding.Detail = fmt.Sprintf("largest measured current: %s %.1f GB", processDisplayName(p, live), fpGB(live.Footprint))
	}
	if peak.PeakFootprint > 0 {
		if finding.Detail != "" {
			finding.Detail += " · "
		}
		finding.Detail += fmt.Sprintf("largest lifetime peak: %s %.1f GB", processDisplayName(p, peak), fpGB(peak.PeakFootprint))
	}
	if missing > 0 {
		finding.Detail += fmt.Sprintf(" · current footprint unavailable for %d of %d processes", missing, len(procs))
		if finding.Severity != SeverityCritical {
			finding.Message += " — incomplete process coverage; current risk unverified"
			finding.Severity = SeverityWarn
			finding.Unverified = true
		}
	}
	report.Findings = append(report.Findings, finding)
}

func fpGB(b int64) float64 { return float64(b) / (1 << 30) }

// totalPhysicalRAM returns installed RAM in bytes, or 0 when unknown. Goes
// through the platform seam so the check is testable with a fake machine size —
// the 16 GB target must be exercisable from a 48 GB dev box.
func totalPhysicalRAM(p platform.Platform) int64 {
	out, err := p.Command("sysctl", "-n", "hw.memsize")
	if err != nil {
		return 0
	}
	var n int64
	if _, serr := fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n); serr != nil {
		return 0
	}
	return n
}
