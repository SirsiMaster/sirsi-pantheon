package maat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

type growthParentBinding struct {
	device, inode uint64
	canonical     string
}

var diskGrowthHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DiskGrowthAlert is a local, redacted advisory. The hashes bind supplied
// bytes but do not authenticate them, and this record grants no cleanup action.
type DiskGrowthAlert struct {
	Schema               string    `json:"schema"`
	AlertKey             string    `json:"alert_key"`
	BeforeSHA256         string    `json:"before_sha256"`
	AfterSHA256          string    `json:"after_sha256"`
	ReportSHA256         string    `json:"report_sha256"`
	BeforeAt             time.Time `json:"before_at"`
	AfterAt              time.Time `json:"after_at"`
	BeforeAllocatedBytes int64     `json:"before_allocated_bytes"`
	AfterAllocatedBytes  int64     `json:"after_allocated_bytes"`
	BytesPerDay          int64     `json:"bytes_per_day"`
	ThresholdBytesPerDay int64     `json:"threshold_bytes_per_day"`
	MaxDepth             int       `json:"max_depth"`
	ExcludedCount        int       `json:"excluded_count"`
}

func diskGrowthWhy(a *DiskGrowthAlert) string {
	return fmt.Sprintf("Observed allocated growth %d bytes/day met or exceeded the %d bytes/day threshold. This is an estimate, not a cleanup authorization.", a.BytesPerDay, a.ThresholdBytesPerDay)
}

func (a *DiskGrowthAlert) validate(d Decision) error {
	if a == nil || a.Schema != "sirsi.maat.disk-growth-alert.v1" || !diskGrowthHash.MatchString(a.AlertKey) || !diskGrowthHash.MatchString(a.BeforeSHA256) || !diskGrowthHash.MatchString(a.AfterSHA256) || !diskGrowthHash.MatchString(a.ReportSHA256) {
		return fmt.Errorf("maat disk growth: invalid evidence binding")
	}
	if a.BeforeAt.IsZero() || a.AfterAt.IsZero() || !a.AfterAt.After(a.BeforeAt) || a.BeforeAllocatedBytes < 0 || a.AfterAllocatedBytes < 0 || a.ThresholdBytesPerDay <= 0 || a.MaxDepth < 0 || a.ExcludedCount < 0 {
		return fmt.Errorf("maat disk growth: invalid observation")
	}
	elapsed := a.AfterAt.Sub(a.BeforeAt)
	if elapsed < time.Hour || !a.BeforeAt.Add(elapsed).Equal(a.AfterAt) {
		return fmt.Errorf("maat disk growth: invalid interval")
	}
	rate := new(big.Int).Mul(big.NewInt(a.AfterAllocatedBytes-a.BeforeAllocatedBytes), big.NewInt(int64(24*time.Hour)))
	rate.Quo(rate, big.NewInt(int64(elapsed)))
	when, err := time.Parse(time.RFC3339Nano, d.Time)
	if !rate.IsInt64() || rate.Int64() != a.BytesPerDay || a.BytesPerDay < a.ThresholdBytesPerDay || err != nil || !when.Equal(a.AfterAt) || d.Evidence != "disk-growth:sha256="+a.AlertKey || d.Host != "local" || d.Requester != "jackal" || d.Resource != "disk-growth" || d.Assessed != "allocated disk growth" || d.Determination != "review" || d.Why != diskGrowthWhy(a) || d.Affected != "" || d.OriginEvidence != "" || d.ResolutionFor != "" {
		return fmt.Errorf("maat disk growth: decision differs from its observation")
	}
	return nil
}

// RecordDiskGrowthAlertOnce records one advisory per root/scope/threshold/UTC
// day under the journal mutation lock. A repeat returns the first retained
// record, not a claim that the later observation was recorded. Errors after an
// append can be an unknown outcome; reconcile the same journal before retry.
func (j *FileDecisionJournal) RecordDiskGrowthAlertOnce(report *jackal.GrowthReport, beforeHash, afterHash string) (Decision, bool, error) {
	return j.recordDiskGrowthAlertOnce(report, beforeHash, afterHash, prepareGrowthJournalParent, appendGrowthRecord, func(f *os.File) error { return f.Sync() }, syncGrowthDirectory, func(f *os.File) error { return f.Close() })
}

func (j *FileDecisionJournal) recordDiskGrowthAlertOnce(report *jackal.GrowthReport, beforeHash, afterHash string, prepare func(string) (growthParentBinding, error), appendRecord func(*os.File, []byte) error, syncExisting func(*os.File) error, syncParent func(int) error, closeJournal func(*os.File) error) (Decision, bool, error) {
	if !diskGrowthJournalSupported() {
		return Decision{}, false, fmt.Errorf("maat disk growth: durable journal locking unavailable on this platform")
	}
	if j == nil || strings.TrimSpace(j.Path) == "" {
		return Decision{}, false, fmt.Errorf("maat disk growth: empty journal path")
	}
	if err := jackal.ValidateGrowthReport(report); err != nil {
		return Decision{}, false, err
	}
	if !report.ThresholdExceeded {
		return Decision{}, false, fmt.Errorf("maat disk growth: threshold was not met")
	}
	rawReport, err := json.Marshal(report)
	if err != nil {
		return Decision{}, false, err
	}
	if len(rawReport) > 64<<10 {
		return Decision{}, false, fmt.Errorf("maat disk growth: report exceeds size limit")
	}
	sum := sha256.Sum256(rawReport)
	a := &DiskGrowthAlert{Schema: "sirsi.maat.disk-growth-alert.v1", AlertKey: report.AlertKey, BeforeSHA256: beforeHash, AfterSHA256: afterHash, ReportSHA256: hex.EncodeToString(sum[:]), BeforeAt: report.BeforeAt, AfterAt: report.AfterAt, BeforeAllocatedBytes: report.BeforeAllocatedBytes, AfterAllocatedBytes: report.AfterAllocatedBytes, BytesPerDay: report.BytesPerDay, ThresholdBytesPerDay: report.ThresholdBytesPerDay, MaxDepth: report.MaxDepth, ExcludedCount: len(report.ExcludedMatches)}
	d := Decision{Time: report.AfterAt.UTC().Format(time.RFC3339Nano), Host: "local", Kind: "disk growth threshold", Requester: "jackal", Resource: "disk-growth", Assessed: "allocated disk growth", Determination: "review", Why: diskGrowthWhy(a), Evidence: "disk-growth:sha256=" + report.AlertKey, DiskGrowthAlert: a}
	if err := normalizeDecision(&d); err != nil {
		return Decision{}, false, err
	}
	parent, err := prepare(j.Path)
	if err != nil {
		return Decision{}, false, err
	}
	retained, created, err := recordGrowthJournal(j.Path, parent, d, appendRecord, syncExisting, syncParent, closeJournal)
	if err != nil {
		return Decision{}, false, fmt.Errorf("maat disk growth: result may be unknown; reconcile the same journal before retry: %w", err)
	}
	return retained, created, nil
}
