package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestDiskGrowthCLI(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	before := jackal.AnalyzeResult{Path: "/fixture", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 100, FinishedAt: t0}
	after := before
	after.AllocatedBytes += 1 << 30
	after.StartedAt = t0.Add(24*time.Hour - time.Minute)
	after.FinishedAt = t0.Add(24 * time.Hour)
	write := func(name string, v jackal.AnalyzeResult) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, a := write("before.json", before), write("after.json", after)
	stdout, stderr, err := runSirsi(t, 30*time.Second, "disk-growth", "--before", b, "--after", a, "--json")
	if err != nil {
		t.Fatalf("comparison failed: %v %s", err, stderr)
	}
	var got jackal.GrowthReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if !got.ThresholdExceeded || got.BytesPerDay != 1<<30 || len(got.AlertKey) != 64 {
		t.Fatalf("unexpected report: %+v", got)
	}
	after.Complete = false
	a = write("after.json", after)
	if _, _, err := runSirsi(t, 30*time.Second, "disk-growth", "--before", b, "--after", a, "--json"); err == nil {
		t.Fatal("incomplete snapshot accepted")
	}
}
