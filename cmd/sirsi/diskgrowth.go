package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/spf13/cobra"
)

const maxGrowthSnapshotBytes = 32 << 20

func readGrowthSnapshot(path string) (*jackal.AnalyzeResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("growth: open snapshot: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("growth: stat snapshot: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("growth: snapshot must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGrowthSnapshotBytes+1))
	if err != nil {
		return nil, fmt.Errorf("growth: read snapshot: %w", err)
	}
	if len(data) > maxGrowthSnapshotBytes {
		return nil, fmt.Errorf("growth: snapshot exceeds size limit")
	}
	var result jackal.AnalyzeResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("growth: invalid snapshot: %w", err)
	}
	return &result, nil
}

var diskGrowthCmd = &cobra.Command{
	Use: "disk-growth", Short: "Compare two complete disk analysis snapshots",
	Long: `Compare allocated-byte observations from two saved sirsi analyze --json reports.
This is report-only: it does not scan, delete, schedule, or send notifications.
The daily alert key helps consumers deduplicate; it does not itself deliver an alert.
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
		before, err := readGrowthSnapshot(beforePath)
		if err != nil {
			return err
		}
		after, err := readGrowthSnapshot(afterPath)
		if err != nil {
			return err
		}
		report, err := jackal.CompareGrowth(before, after, threshold)
		if err != nil {
			return err
		}
		if JsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Root: %s\nObserved allocated change: %d bytes\nRate: %d bytes/day (threshold %d)\nAlert: %t\nDaily key: %s\n", report.Path, report.DeltaBytes, report.BytesPerDay, report.ThresholdBytesPerDay, report.Alert, report.AlertKey)
		return err
	},
}

func init() {
	diskGrowthCmd.Flags().String("before", "", "earlier sirsi analyze --json report")
	diskGrowthCmd.Flags().String("after", "", "later sirsi analyze --json report")
	diskGrowthCmd.Flags().Int64("threshold", 1<<30, "growth threshold in bytes/day")
	rootCmd.AddCommand(diskGrowthCmd)
}
