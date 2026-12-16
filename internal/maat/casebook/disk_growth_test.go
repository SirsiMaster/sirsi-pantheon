//go:build !windows

package casebook

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

func TestDiskGrowthAdvisoryProjectsWithoutPrivatePaths(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := jackal.AnalyzeResult{Path: "/private/secret-root", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 10}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes = 110
	report, err := jackal.CompareGrowth(&a, &b, 1)
	if err != nil {
		t.Fatal(err)
	}
	j := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	d, created, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil || !created {
		t.Fatalf("record: %v %v", created, err)
	}
	view := BuildPage([]maat.Decision{d}, nil, nil)
	if len(view.Cases) != 1 || view.Cases[0].DiskGrowthAlert == nil || view.Cases[0].Status != StatusOpen || view.Cases[0].Priority != PriorityNormal {
		t.Fatalf("unexpected projection: %+v", view)
	}
	if action := view.Cases[0].NextAction; action != nil && action.ActionID != "" {
		t.Fatalf("unexpected executable action: %+v", action)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-root") {
		t.Fatal("private path leaked")
	}
}
