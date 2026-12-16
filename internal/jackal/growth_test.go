package jackal

import (
	"math"
	"testing"
	"time"
)

func TestCompareGrowth(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := AnalyzeResult{Path: "/workspace", Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 1024, FinishedAt: t0}
	after := base
	after.AllocatedBytes = 1024 + 2*(1<<30)
	after.FinishedAt = t0.Add(48 * time.Hour)
	after.VolumeAvailableKnown = true
	after.VolumeAvailableBytes = 1234
	got, err := CompareGrowth(&base, &after, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeltaBytes != 2*(1<<30) || got.BytesPerDay != 1<<30 || !got.Alert || got.VolumeAvailableBytes != 1234 || !got.VolumeAvailableKnown || len(got.AlertKey) != 64 {
		t.Fatalf("unexpected report: %+v", got)
	}
	again, err := CompareGrowth(&base, &after, 1<<30)
	if err != nil || again.AlertKey != got.AlertKey {
		t.Fatalf("unstable key: %+v %v", again, err)
	}
	after.FinishedAt = after.FinishedAt.Add(24 * time.Hour)
	again, err = CompareGrowth(&base, &after, 1<<30)
	if err != nil || again.AlertKey == got.AlertKey || again.Alert {
		t.Fatalf("wrong daily key or rate: %+v %v", again, err)
	}
}

func TestCompareGrowthRejectsUnreliableObservations(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := AnalyzeResult{Path: "/x", Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 42, FinishedAt: t0}
	valid := base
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
		{"short interval", func(v *AnalyzeResult) { v.FinishedAt = t0.Add(time.Minute) }},
		{"rate overflow", func(v *AnalyzeResult) { v.FinishedAt = t0.Add(time.Hour); v.AllocatedBytes = math.MaxInt64 }},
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
	a := AnalyzeResult{Path: "/x", Complete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 100, FinishedAt: t0}
	b := a
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes = 20
	r, err := CompareGrowth(&a, &b, 1)
	if err != nil || r.Alert || r.DeltaBytes != -80 || r.BytesPerDay != -80 {
		t.Fatalf("unexpected shrink result: %+v %v", r, err)
	}
}
