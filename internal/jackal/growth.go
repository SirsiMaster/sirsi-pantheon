package jackal

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"time"
)

// GrowthReport compares observed allocated blocks, not guaranteed reclaimable
// space. AlertKey identifies a root and UTC day for downstream deduplication;
// producing a key is not itself notification delivery or durable deduplication.
type GrowthReport struct {
	Path                                          string
	BeforeAt, AfterAt                             time.Time
	BeforeAllocatedBytes, AfterAllocatedBytes     int64
	DeltaBytes, BytesPerDay, ThresholdBytesPerDay int64
	Alert                                         bool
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
	if before.Path == "" || before.Path != after.Path {
		return nil, fmt.Errorf("growth: snapshots must identify the same root path")
	}
	if !before.Complete || !after.Complete || !before.AllocationAvailable || !after.AllocationAvailable || !before.DeviceBoundaryChecked || !after.DeviceBoundaryChecked {
		return nil, fmt.Errorf("growth: snapshots must be complete and have allocation and filesystem-boundary data")
	}
	if before.AllocatedBytes < 0 || after.AllocatedBytes < 0 || before.FinishedAt.IsZero() || after.FinishedAt.IsZero() || !after.FinishedAt.After(before.FinishedAt) {
		return nil, fmt.Errorf("growth: invalid sizes or observation times")
	}
	elapsed := after.FinishedAt.Sub(before.FinishedAt)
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
	digest := sha256.Sum256([]byte(before.Path + "\x00" + day))
	return &GrowthReport{
		Path: before.Path, BeforeAt: before.FinishedAt, AfterAt: after.FinishedAt,
		BeforeAllocatedBytes: before.AllocatedBytes, AfterAllocatedBytes: after.AllocatedBytes,
		DeltaBytes: delta, BytesPerDay: rate.Int64(), ThresholdBytesPerDay: threshold,
		Alert: rate.Int64() >= threshold, AlertKey: hex.EncodeToString(digest[:]),
		VolumeAvailableBytes: after.VolumeAvailableBytes, VolumeAvailableKnown: after.VolumeAvailableKnown,
	}, nil
}
