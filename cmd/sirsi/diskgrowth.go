package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/spf13/cobra"
)

const maxGrowthSnapshotBytes = 32 << 20

func readGrowthSnapshot(path string) (*jackal.AnalyzeResult, error) {
	result, _, err := readGrowthSnapshotBound(path)
	return result, err
}

func readGrowthSnapshotBound(path string) (*jackal.AnalyzeResult, string, error) {
	f, err := openGrowthSnapshot(path)
	if err != nil {
		return nil, "", fmt.Errorf("growth: open snapshot: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, "", fmt.Errorf("growth: stat snapshot: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("growth: snapshot must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGrowthSnapshotBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("growth: read snapshot: %w", err)
	}
	if len(data) > maxGrowthSnapshotBytes {
		return nil, "", fmt.Errorf("growth: snapshot exceeds size limit")
	}
	if err := validateGrowthJSON(data); err != nil {
		return nil, "", err
	}
	var result jackal.AnalyzeResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, "", fmt.Errorf("growth: invalid snapshot: %w", err)
	}
	sum := sha256.Sum256(data)
	return &result, hex.EncodeToString(sum[:]), nil
}

// Version 1 requires exactly the canonical top-level field names. Rejecting
// aliases avoids encoding/json case-folding collisions. Nested entries are not
// used by the growth comparison.
func validateGrowthJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return fmt.Errorf("growth: snapshot must be an object")
	}
	required := []string{"SnapshotVersion", "RootIdentity", "Path", "MaxDepth", "Complete", "ScopeComplete", "AllocationAvailable", "DeviceBoundaryChecked", "AllocatedBytes", "IssueCount", "Issues", "TerminationReason", "StartedAt", "FinishedAt", "ExcludedPaths", "ExcludedMatches", "ExcludedCount", "VolumeAvailableKnown", "VolumeAvailableBytes", "TotalSize", "Entries", "ScanTime"}
	allowed := make(map[string]bool, len(required))
	for _, key := range required {
		allowed[key] = true
	}
	seen := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err = dec.Token()
		if err != nil {
			return fmt.Errorf("growth: invalid snapshot key")
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("growth: invalid snapshot key")
		}
		if !allowed[key] {
			return fmt.Errorf("growth: unknown or noncanonical snapshot field")
		}
		if _, exists := seen[key]; exists {
			return fmt.Errorf("growth: duplicate snapshot field")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("growth: invalid snapshot value")
		}
		seen[key] = raw
	}
	if tok, err = dec.Token(); err != nil || tok != json.Delim('}') {
		return fmt.Errorf("growth: invalid snapshot object")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("growth: trailing snapshot data")
	}

	for _, key := range required {
		raw, ok := seen[key]
		if !ok || (string(raw) == "null" && key != "Issues" && key != "ExcludedPaths" && key != "ExcludedMatches" && key != "Entries") {
			return fmt.Errorf("growth: missing snapshot field %s", key)
		}
	}
	return nil
}

var diskGrowthCmd = &cobra.Command{
	Use: "disk-growth", Short: "Compare two complete disk analysis snapshots",
	Long: `Compare allocated-byte observations from two saved sirsi analyze --json reports.
This command does not scan, delete, schedule, or send notifications.
With --record-alert, a met threshold can create a deduplicated local Ma’at
casebook advisory. Without that flag it is report-only.
Snapshots must be complete and refer to the same root. Filesystem changes, hard links,
copy-on-write sharing and snapshots can make estimates differ from reclaimable space.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		beforePath, err := cmd.Flags().GetString("before")
		if err != nil {
			return err
		}
		afterPath, err := cmd.Flags().GetString("after")
		if err != nil {
			return err
		}
		threshold, err := cmd.Flags().GetInt64("threshold")
		if err != nil {
			return err
		}
		if beforePath == "" || afterPath == "" {
			return fmt.Errorf("growth: --before and --after are required")
		}
		record, err := cmd.Flags().GetBool("record-alert")
		if err != nil {
			return err
		}
		before, beforeHash, err := readGrowthSnapshotBound(beforePath)
		if err != nil {
			return err
		}
		after, afterHash, err := readGrowthSnapshotBound(afterPath)
		if err != nil {
			return err
		}
		report, err := jackal.CompareGrowth(before, after, threshold)
		if err != nil {
			return err
		}
		var recording *growthRecording
		if record {
			recording = &growthRecording{Status: "not-triggered"}
			if report.ThresholdExceeded {
				journal, err := maat.NewDefaultDecisionJournal()
				if err != nil {
					return err
				}
				retained, created, err := journal.RecordDiskGrowthAlertOnce(report, beforeHash, afterHash)
				if err != nil {
					return err
				}
				recording.Status = "already-recorded"
				if created {
					recording.Status = "recorded"
				}
				recording.Evidence, recording.Advisory = retained.Evidence, retained.DiskGrowthAlert
			}
		}
		return writeGrowthOutput(cmd.OutOrStdout(), JsonOutput, report, recording)
	},
}

func writeGrowthOutput(w io.Writer, asJSON bool, report *jackal.GrowthReport, recording *growthRecording) error {
	var err error
	if asJSON {
		err = json.NewEncoder(w).Encode(struct {
			*jackal.GrowthReport
			Recording *growthRecording `json:"recording,omitempty"`
		}{report, recording})
	} else {
		_, err = fmt.Fprintf(w, "Root: %s\nObservations: %s to %s\nAllocated-block estimates, report only; not guaranteed reclaimable.\nObserved allocated change: %d bytes\nRate: %d bytes/day (threshold %d)\nThreshold met: %t\nMax depth: %d; requested exclusions: %q; matched exclusions: %q\nDaily key: %s\n", report.Path, report.BeforeAt.Format(time.RFC3339), report.AfterAt.Format(time.RFC3339), report.DeltaBytes, report.BytesPerDay, report.ThresholdBytesPerDay, report.ThresholdExceeded, report.MaxDepth, report.ExcludedPaths, report.ExcludedMatches, report.AlertKey)
		if err == nil && recording != nil {
			_, err = fmt.Fprintf(w, "Ma’at casebook: %s (daily record may describe an earlier observation)\n", recording.Status)
		}
	}
	if err != nil && recording != nil && recording.Status != "not-triggered" {
		return fmt.Errorf("growth: advisory may already be recorded; inspect the same Ma’at casebook before retry: %w", err)
	}
	return err
}

type growthRecording struct {
	Status   string                `json:"status"`
	Evidence string                `json:"evidence,omitempty"`
	Advisory *maat.DiskGrowthAlert `json:"advisory,omitempty"`
}

func init() {
	diskGrowthCmd.Flags().Bool("record-alert", false, "retain one threshold advisory per day in the local Ma’at casebook")
	diskGrowthCmd.Flags().String("before", "", "earlier sirsi analyze --json report")
	diskGrowthCmd.Flags().String("after", "", "later sirsi analyze --json report")
	diskGrowthCmd.Flags().Int64("threshold", 1<<30, "growth threshold in bytes/day")
	rootCmd.AddCommand(diskGrowthCmd)
}
