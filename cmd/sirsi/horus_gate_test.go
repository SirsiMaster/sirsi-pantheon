package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

func TestSuperviseGateEmitsOnlyOnChange(t *testing.T) {
	g := &superviseGate{}
	now := time.Now()
	var out bytes.Buffer
	block := "  • lane  UNROUTABLE pending=1 leases=0\n      inbox: a [proposal] t (2d)\n"

	_ = g.emit(&out, block, block, now)
	first := out.Len()
	if first == 0 {
		t.Fatal("first pass must print in full")
	}
	_ = g.emit(&out, block, block, now.Add(30*time.Second))
	if out.Len() != first {
		t.Fatalf("unchanged block printed: %q", out.String())
	}
	changed := block + "      inbox: b [task] u\n"
	_ = g.emit(&out, changed, changed, now.Add(time.Minute))
	if !strings.HasSuffix(out.String(), "inbox: b [task] u\n") {
		t.Fatalf("changed block not printed: %q", out.String())
	}
}

func TestSuperviseImportIssueIsVisibleAndDeduplicated(t *testing.T) {
	report := &router.SuperviseReport{LegacyImport: &router.SupervisorLegacyImport{FilesSeen: 2, ErrorCount: 1}}
	block := renderSuperviseAgents(report, false)
	if !strings.Contains(block, "Legacy import reported 1 issue(s)") || !strings.Contains(block, "may be incomplete") {
		t.Fatalf("missing warning: %q", block)
	}
	g := &superviseGate{}
	var out bytes.Buffer
	now := time.Now()
	if err := g.emit(&out, block, block, now); err != nil {
		t.Fatal(err)
	}
	first := out.Len()
	if err := g.emit(&out, block, block, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if out.Len() != first {
		t.Fatal("unchanged warning was repeated")
	}
	report.LegacyImport.ErrorCount = 0
	if strings.Contains(renderSuperviseAgents(report, false), "Legacy import reported") {
		t.Fatal("warning persisted after a clean pass")
	}
}

func TestSuperviseGateIgnoresAges(t *testing.T) {
	mk := func(age float64) *router.SuperviseReport {
		return &router.SuperviseReport{Agents: []router.AgentSurfaceStatus{{
			AgentID: "x", PendingCount: 1, OldestPendingAgeSeconds: age,
			PendingItems: []router.PendingItem{{ID: "a", Type: "proposal", Title: "t", AgeSeconds: age}},
		}}}
	}
	g := &superviseGate{}
	now := time.Now()
	var out bytes.Buffer
	r1, r2 := mk(120), mk(180)
	emit := func(r *router.SuperviseReport, at time.Time) {
		_ = g.emit(&out, renderSuperviseAgents(r, false), renderSuperviseAgents(r, true), at)
	}
	emit(r1, now)
	first := out.Len()
	if !strings.Contains(out.String(), "(2m)") {
		t.Fatalf("printed block must include ages: %q", out.String())
	}
	emit(r2, now.Add(time.Minute))
	if out.Len() != first {
		t.Fatalf("age-only change re-printed: %q", out.String())
	}
}
