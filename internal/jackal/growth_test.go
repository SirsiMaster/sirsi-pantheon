package jackal

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestCompareGrowth(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := AnalyzeResult{Path: "/workspace", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 1024, FinishedAt: t0}
	after := base
	after.AllocatedBytes = 1024 + 2*(1<<30)
	after.StartedAt = t0.Add(48*time.Hour - time.Minute)
	after.FinishedAt = t0.Add(48 * time.Hour)
	after.VolumeAvailableKnown = true
	after.VolumeAvailableBytes = 1234
	got, err := CompareGrowth(&base, &after, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeltaBytes != 2*(1<<30) || got.BytesPerDay != 1<<30 || !got.ThresholdExceeded || got.VolumeAvailableBytes != 1234 || !got.VolumeAvailableKnown || len(got.AlertKey) != 64 {
		t.Fatalf("unexpected report: %+v", got)
	}
	again, err := CompareGrowth(&base, &after, 1<<30)
	if err != nil || again.AlertKey != got.AlertKey {
		t.Fatalf("unstable key: %+v %v", again, err)
	}
	after.FinishedAt = after.FinishedAt.Add(24 * time.Hour)
	again, err = CompareGrowth(&base, &after, 1<<30)
	if err != nil || again.AlertKey == got.AlertKey || again.ThresholdExceeded {
		t.Fatalf("wrong daily key or rate: %+v %v", again, err)
	}
}

func TestCompareGrowthRejectsUnreliableObservations(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 42, FinishedAt: t0}
	valid := base
	valid.StartedAt = t0.Add(24*time.Hour - time.Minute)
	valid.FinishedAt = t0.Add(24 * time.Hour)
	tests := []struct {
		name string
		edit func(*AnalyzeResult)
	}{
		{"different path", func(v *AnalyzeResult) { v.Path = "/other" }},
		{"incomplete", func(v *AnalyzeResult) { v.Complete = false }},
		{"no allocation", func(v *AnalyzeResult) { v.AllocationAvailable = false }},
		{"no boundary", func(v *AnalyzeResult) { v.DeviceBoundaryChecked = false }},
		{"negative bytes", func(v *AnalyzeResult) { v.AllocatedBytes = -1 }},
		{"same time", func(v *AnalyzeResult) { v.FinishedAt = t0 }},
		{"short interval", func(v *AnalyzeResult) { v.StartedAt = t0; v.FinishedAt = t0.Add(time.Minute) }},
		{"rate overflow", func(v *AnalyzeResult) {
			v.StartedAt = t0
			v.FinishedAt = t0.Add(time.Hour)
			v.AllocatedBytes = math.MaxInt64
		}},
		{"different identity", func(v *AnalyzeResult) { v.RootIdentity = strings.Repeat("b", 64) }},
		{"missing identity", func(v *AnalyzeResult) { v.RootIdentity = "" }},
		{"contradictory issues", func(v *AnalyzeResult) { v.IssueCount = 1 }},
		{"overlap", func(v *AnalyzeResult) { v.StartedAt = t0.Add(-time.Minute) }},
		{"saturated interval", func(v *AnalyzeResult) {
			v.StartedAt = t0.AddDate(400, 0, 0)
			v.FinishedAt = v.StartedAt.Add(time.Minute)
		}},
		{"different depth", func(v *AnalyzeResult) { v.MaxDepth = 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := valid
			tt.edit(&a)
			if _, err := CompareGrowth(&base, &a, 1); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
		})
	}
	if _, err := CompareGrowth(nil, &valid, 1); err == nil {
		t.Fatal("nil snapshot accepted")
	}
	if _, err := CompareGrowth(&base, &valid, 0); err == nil {
		t.Fatal("zero threshold accepted")
	}
}

func TestCompareGrowthReportsShrinkage(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 100, FinishedAt: t0}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes = 20
	r, err := CompareGrowth(&a, &b, 1)
	if err != nil || r.ThresholdExceeded || r.DeltaBytes != -80 || r.BytesPerDay != -80 {
		t.Fatalf("unexpected shrink result: %+v %v", r, err)
	}
}

func TestCompareGrowthExclusionScope(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, ExcludedPaths: []string{"private"}, ExcludedMatches: []string{"private"}, ExcludedCount: 1}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	if _, err := CompareGrowth(&a, &b, 1); err != nil {
		t.Fatalf("same scoped snapshots rejected: %v", err)
	}
	b.ExcludedMatches = []string{"other"}
	if _, err := CompareGrowth(&a, &b, 1); err == nil {
		t.Fatal("different scope accepted")
	}
}

func TestCompareGrowthRejectsMalformedScope(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, Complete: true}
	cases := []struct {
		name string
		edit func(*AnalyzeResult)
	}{
		{"unmatched", func(s *AnalyzeResult) { s.ExcludedPaths = []string{"private"} }},
		{"unrequested match", func(s *AnalyzeResult) {
			s.ExcludedPaths = []string{"private"}
			s.ExcludedMatches = []string{"other"}
			s.ExcludedCount = 1
			s.Complete = false
		}},
		{"duplicate request", func(s *AnalyzeResult) {
			s.ExcludedPaths = []string{"private", "private"}
			s.ExcludedMatches = []string{"private"}
			s.ExcludedCount = 1
			s.Complete = false
		}},
		{"duplicate match", func(s *AnalyzeResult) {
			s.ExcludedPaths = []string{"private"}
			s.ExcludedMatches = []string{"private", "private"}
			s.ExcludedCount = 2
			s.Complete = false
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			tc.edit(&a)
			b := a
			b.StartedAt = t0.Add(24*time.Hour - time.Minute)
			b.FinishedAt = t0.Add(24 * time.Hour)
			if _, err := CompareGrowth(&a, &b, 1); err == nil {
				t.Fatal("malformed scope accepted")
			}
		})
	}
}

func TestCompareGrowthNilAndEmptyScopeShareKey(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	first, err := CompareGrowth(&a, &b, 1)
	if err != nil {
		t.Fatal(err)
	}
	a.ExcludedPaths = []string{}
	a.ExcludedMatches = []string{}
	second, err := CompareGrowth(&a, &b, 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.AlertKey != second.AlertKey {
		t.Fatal("equivalent empty scopes have different keys")
	}
}

func TestValidateGrowthReportRejectsTampering(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := AnalyzeResult{Path: "/x", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 10}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes = 20
	report, err := CompareGrowth(&a, &b, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateGrowthReport(report); err != nil {
		t.Fatal(err)
	}
	changed := *report
	changed.BytesPerDay++
	if err := ValidateGrowthReport(&changed); err == nil {
		t.Fatal("modified rate accepted")
	}
	changed = *report
	changed.AlertKey = strings.Repeat("b", 64)
	if err := ValidateGrowthReport(&changed); err == nil {
		t.Fatal("modified key accepted")
	}
}
