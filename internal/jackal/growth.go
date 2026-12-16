package jackal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

var growthRootID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// GrowthReport compares observed allocated blocks, not guaranteed reclaimable
// space. AlertKey is a deduplication hint, not an alert or durable receipt.
// ReportOnly describes the comparison, not whether a caller separately records
// an advisory. ThresholdExceeded means the rate meets or exceeds the threshold.
type GrowthReport struct {
	Schema                                        string
	RootIdentity                                  string
	BeforeStartedAt, AfterStartedAt               time.Time
	ReportOnly                                    bool
	Comparability                                 string
	MaxDepth                                      int
	ExcludedPaths, ExcludedMatches                []string
	Path                                          string
	BeforeAt, AfterAt                             time.Time
	BeforeAllocatedBytes, AfterAllocatedBytes     int64
	DeltaBytes, BytesPerDay, ThresholdBytesPerDay int64
	ThresholdExceeded                             bool
	AlertKey                                      string
	VolumeAvailableBytes                          int64
	VolumeAvailableKnown                          bool
}

// CompareGrowth rejects incomplete or incomparable snapshots rather than
// presenting partial observations as a reliable growth rate.
func CompareGrowth(before, after *AnalyzeResult, threshold int64) (*GrowthReport, error) {
	if before == nil || after == nil || threshold <= 0 {
		return nil, fmt.Errorf("growth: two snapshots and a positive threshold are required")
	}
	if before.Path == "" || before.Path != after.Path || before.SnapshotVersion != 1 || after.SnapshotVersion != 1 || !growthRootID.MatchString(before.RootIdentity) || before.RootIdentity != after.RootIdentity {
		return nil, fmt.Errorf("growth: snapshots must identify the same versioned machine and root")
	}
	if before.MaxDepth != after.MaxDepth || !sameGrowthScope(before.ExcludedPaths, after.ExcludedPaths) || !sameGrowthScope(before.ExcludedMatches, after.ExcludedMatches) {
		return nil, fmt.Errorf("growth: snapshot scan scopes differ")
	}
	if !validGrowthSnapshot(before) || !validGrowthSnapshot(after) {
		return nil, fmt.Errorf("growth: snapshots must be complete and have allocation and filesystem-boundary data")
	}
	if before.AllocatedBytes < 0 || after.AllocatedBytes < 0 || before.StartedAt.IsZero() || after.StartedAt.IsZero() || before.FinishedAt.IsZero() || after.FinishedAt.IsZero() || before.FinishedAt.Before(before.StartedAt) || after.FinishedAt.Before(after.StartedAt) || after.StartedAt.Before(before.FinishedAt) || !after.FinishedAt.After(before.FinishedAt) {
		return nil, fmt.Errorf("growth: invalid sizes or observation times")
	}
	elapsed := after.FinishedAt.Sub(before.FinishedAt)
	if !before.FinishedAt.Add(elapsed).Equal(after.FinishedAt) {
		return nil, fmt.Errorf("growth: observation interval is out of range")
	}
	if elapsed < time.Hour {
		return nil, fmt.Errorf("growth: observations must be at least one hour apart")
	}
	delta := after.AllocatedBytes - before.AllocatedBytes
	rate := new(big.Int).Mul(big.NewInt(delta), big.NewInt(int64(24*time.Hour)))
	rate.Quo(rate, big.NewInt(int64(elapsed)))
	if !rate.IsInt64() {
		return nil, fmt.Errorf("growth: daily rate is out of range")
	}
	day := after.FinishedAt.UTC().Format("2006-01-02")
	paths, matches := append([]string{}, before.ExcludedPaths...), append([]string{}, before.ExcludedMatches...)
	slices.Sort(paths)
	slices.Sort(matches)
	keyMaterial, err := json.Marshal(struct {
		Root, Day      string
		Depth          int
		Paths, Matches []string
		Threshold      int64
	}{before.RootIdentity, day, before.MaxDepth, paths, matches, threshold})
	if err != nil {
		return nil, fmt.Errorf("growth: encode alert key: %w", err)
	}
	digest := sha256.Sum256(keyMaterial)
	return &GrowthReport{
		Schema: "sirsi.disk-growth.report.v1", RootIdentity: before.RootIdentity, BeforeStartedAt: before.StartedAt, AfterStartedAt: after.StartedAt,
		ReportOnly: true, Comparability: "fingerprint is a hint; snapshots are not authenticated",
		Path: before.Path, BeforeAt: before.FinishedAt, AfterAt: after.FinishedAt,
		BeforeAllocatedBytes: before.AllocatedBytes, AfterAllocatedBytes: after.AllocatedBytes,
		DeltaBytes: delta, BytesPerDay: rate.Int64(), ThresholdBytesPerDay: threshold,
		MaxDepth: before.MaxDepth, ExcludedPaths: slices.Clone(before.ExcludedPaths), ExcludedMatches: slices.Clone(before.ExcludedMatches),
		ThresholdExceeded: rate.Int64() >= threshold, AlertKey: hex.EncodeToString(digest[:]),
		VolumeAvailableBytes: after.VolumeAvailableBytes, VolumeAvailableKnown: after.VolumeAvailableKnown,
	}, nil
}

func sameGrowthScope(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func validGrowthSnapshot(s *AnalyzeResult) bool {
	if !s.ScopeComplete || !s.AllocationAvailable || !s.DeviceBoundaryChecked || s.IssueCount != 0 || len(s.Issues) != 0 || s.TerminationReason != "" || s.ExcludedCount != len(s.ExcludedMatches) || s.MaxDepth < 0 {
		return false
	}
	if s.Complete != (s.ExcludedCount == 0) || (s.VolumeAvailableKnown && s.VolumeAvailableBytes < 0) {
		return false
	}
	requested := make(map[string]bool, len(s.ExcludedPaths))
	for _, path := range s.ExcludedPaths {
		if path == "" || !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." || requested[path] {
			return false
		}
		requested[path] = true
	}
	matched := make(map[string]bool, len(s.ExcludedMatches))
	for _, path := range s.ExcludedMatches {
		if !requested[path] || matched[path] {
			return false
		}
		matched[path] = true
	}
	for path := range requested {
		covered := false
		for parent := range matched {
			if path == parent || strings.HasPrefix(path, parent+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

// ValidateGrowthReport rechecks the arithmetic, scope and key in a retained
// report. It does not authenticate the user-supplied source snapshots.
func ValidateGrowthReport(report *GrowthReport) error {
	if report == nil || report.Schema != "sirsi.disk-growth.report.v1" {
		return fmt.Errorf("growth: unsupported report schema")
	}
	base := AnalyzeResult{Path: report.Path, SnapshotVersion: 1, RootIdentity: report.RootIdentity, MaxDepth: report.MaxDepth,
		Complete: len(report.ExcludedMatches) == 0, ScopeComplete: true, AllocationAvailable: true, DeviceBoundaryChecked: true,
		ExcludedPaths: slices.Clone(report.ExcludedPaths), ExcludedMatches: slices.Clone(report.ExcludedMatches), ExcludedCount: len(report.ExcludedMatches),
		StartedAt: report.BeforeStartedAt, FinishedAt: report.BeforeAt, AllocatedBytes: report.BeforeAllocatedBytes}
	after := base
	after.StartedAt, after.FinishedAt, after.AllocatedBytes = report.AfterStartedAt, report.AfterAt, report.AfterAllocatedBytes
	after.VolumeAvailableKnown, after.VolumeAvailableBytes = report.VolumeAvailableKnown, report.VolumeAvailableBytes
	expected, err := CompareGrowth(&base, &after, report.ThresholdBytesPerDay)
	if err != nil || !reflect.DeepEqual(expected, report) {
		return fmt.Errorf("growth: retained report does not match its observation fields")
	}
	return nil
}
