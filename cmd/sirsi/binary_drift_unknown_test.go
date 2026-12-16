package main

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/selfupdate"
	verinfo "github.com/SirsiMaster/sirsi-pantheon/internal/version"
)

func TestIncompleteBinaryInventoryCannotClearOrTriggerRepair(t *testing.T) {
	unknown := selfupdate.Sibling{Info: verinfo.Info{Binary: "sirsi", Path: "/fixture/sirsi"}, Err: "signal: killed"}
	stale := selfupdate.Sibling{Info: verinfo.Info{Binary: "sirsi-menubar", Path: "/fixture/sirsi-menubar", Version: "0.9"}}
	for _, siblings := range [][]selfupdate.Sibling{{unknown}, {unknown, stale}} {
		report := selfupdate.BuildReport(verinfo.Info{Version: "1.0"}, siblings, "")
		finding := pantheonBinaryDriftFinding(report)
		if finding.Severity < guard.SeverityWarn || finding.Fix != "" || guard.RemediationFor(finding) != "" || guard.ResolutionFor(finding) != guard.ResolutionMaatReview {
			t.Fatalf("incomplete inventory projected an unsafe or healthy finding: %+v", finding)
		}
		if maatBinaryDriftFindingClear(finding) || maatBinaryDriftFindingActive(finding, nil) {
			t.Fatalf("incomplete inventory was treated as cleared or repairable: %+v", finding)
		}
		if cmd, _ := remediationForFinding(finding); cmd != "" {
			t.Fatalf("incomplete inventory suggested an updater: %q", cmd)
		}
	}
}

func TestIncompleteBinaryInventoryJSONRetainsNoRepair(t *testing.T) {
	sibling := selfupdate.Sibling{Info: verinfo.Info{Binary: "sirsi", Path: "/fixture/sirsi"}, Err: "probe unavailable"}
	finding := pantheonBinaryDriftFinding(selfupdate.BuildReport(verinfo.Info{Version: "1.0"}, []selfupdate.Sibling{sibling}, ""))
	raw, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	var decoded guard.DiagnosticFinding
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Unverified || decoded.Resolution != guard.ResolutionMaatReview || guard.RemediationFor(decoded) != "" {
		t.Fatalf("JSON lost unverified safety semantics: %s", raw)
	}
}

func TestUnavailableBinaryInventoryIsNotRepairable(t *testing.T) {
	finding := pantheonBinaryDriftFinding(nil)
	if !finding.Unverified || guard.ResolutionFor(finding) != guard.ResolutionMaatReview || guard.RemediationFor(finding) != "" {
		t.Fatalf("unavailable inventory was marked repairable: %+v", finding)
	}
}

func TestFailedBinaryInventoryDoesNotUsePartialHealthyReport(t *testing.T) {
	finding := pantheonBinaryDriftFindingResult(&selfupdate.DriftReport{Healthy: true}, errors.New("fixture scan failure"))
	if !finding.Unverified || finding.Severity < guard.SeverityWarn || guard.ResolutionFor(finding) != guard.ResolutionMaatReview {
		t.Fatalf("failed scan used partial healthy report: %+v", finding)
	}
}

func TestConfirmedBinaryDriftRemainsRepairable(t *testing.T) {
	stale := selfupdate.Sibling{Info: verinfo.Info{Binary: "sirsi-menubar", Path: "/fixture/sirsi-menubar", Version: "0.9"}}
	finding := pantheonBinaryDriftFinding(selfupdate.BuildReport(verinfo.Info{Version: "1.0"}, []selfupdate.Sibling{stale}, ""))
	if finding.Severity < guard.SeverityWarn || finding.Fix == "" || guard.ResolutionFor(finding) != guard.ResolutionRepair {
		t.Fatalf("confirmed drift lost repair path: %+v", finding)
	}
	if cmd, _ := remediationForFinding(finding); cmd == "" {
		t.Fatal("confirmed drift lost its suggested updater")
	}
}
