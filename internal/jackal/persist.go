package jackal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// PersistedScan is a ScanResult with metadata for disk storage.
type PersistedScan struct {
	Coverage   string                       `json:"coverage"`
	Incomplete []string                     `json:"incomplete_stages,omitempty"`
	Timestamp  time.Time                    `json:"timestamp"`
	DurationMs int64                        `json:"duration_ms"`
	TotalSize  int64                        `json:"total_size"`
	RulesRan   int                          `json:"rules_ran"`
	RulesHit   int                          `json:"rules_with_findings"`
	Findings   []PersistedFinding           `json:"findings"`
	ByCategory map[Category]CategorySummary `json:"by_category"`
}

// PersistedFinding is a Finding serializable to JSON.
type PersistedFinding struct {
	RuleName     string   `json:"rule"`
	Category     Category `json:"category"`
	Description  string   `json:"description"`
	Path         string   `json:"path"`
	SizeBytes    int64    `json:"size_bytes"`
	SizeHuman    string   `json:"size_human"`
	FileCount    int      `json:"file_count,omitempty"`
	Severity     Severity `json:"severity"`
	LastModified string   `json:"last_modified,omitempty"`
	IsDir        bool     `json:"is_dir,omitempty"`
	Advisory     string   `json:"advisory"`
	Remediation  string   `json:"remediation"`
	CanFix       bool     `json:"can_fix"`
	Breaking     bool     `json:"breaking,omitempty"`
}

// FindingsDir returns the directory where scan results are persisted.
func FindingsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pantheon", "findings")
}

// LatestScanPath returns the path to the latest scan results file.
func LatestScanPath() string {
	return filepath.Join(FindingsDir(), "latest-scan.json")
}

// Persist writes a ScanResult to disk as the latest scan.
func Persist(result *ScanResult, duration time.Duration) error {
	dir := FindingsDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create findings dir: %w", err)
	}

	ps := PersistedScan{
		Timestamp:  time.Now(),
		DurationMs: duration.Milliseconds(),
		TotalSize:  result.TotalSize,
		RulesRan:   result.RulesRan,
		RulesHit:   result.RulesWithFindings,
		ByCategory: result.ByCategory,
	}
	// Callers that do not run the full orchestration cannot attest full coverage.
	ps.Coverage = "unverified"
	if result.FullScan {
		ps.Coverage = "no_reported_errors"
	}
	if len(result.Errors) > 0 {
		ps.Coverage = "partial"
		for _, ruleErr := range result.Errors {
			ps.Incomplete = append(ps.Incomplete, ruleErr.RuleName)
		}
	}

	for _, f := range result.Findings {
		pf := PersistedFinding{
			RuleName:    f.RuleName,
			Category:    f.Category,
			Description: f.Description,
			Path:        f.Path,
			SizeBytes:   f.SizeBytes,
			SizeHuman:   FormatSize(f.SizeBytes),
			FileCount:   f.FileCount,
			Severity:    f.Severity,
			IsDir:       f.IsDir,
			Advisory:    f.Advisory,
			Remediation: f.Remediation,
			CanFix:      f.CanFix,
			Breaking:    f.Breaking,
		}
		if !f.LastModified.IsZero() {
			pf.LastModified = f.LastModified.Format(time.RFC3339)
		}
		ps.Findings = append(ps.Findings, pf)
	}

	if ps.Findings == nil {
		ps.Findings = []PersistedFinding{}
	}

	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal findings: %w", err)
	}

	return saveScan(LatestScanPath(), data)
}

// writeScanAtomically keeps the previous scan intact until the new file is complete.
func writeScanAtomically(path string, data []byte, write func(*os.File, []byte) error) error {
	return writeScanAtomicallyWithCleanup(path, data, write, cleanupScanStage)
}

func writeScanAtomicallyWithCleanup(path string, data []byte, write func(*os.File, []byte) error, cleanup func(string, string) error) (resultErr error) {
	published := false
	// Do not silently replace a link with a regular file. Atomic replacement
	// requires a writable parent directory and operates on the named file.
	var existingMode os.FileMode
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return fmt.Errorf("scan target is not a regular file: %s", path)
		}
		existingMode = info.Mode().Perm()
	case !os.IsNotExist(err):
		return fmt.Errorf("inspect scan target: %w", err)
	}

	// Keep the staged bytes in a private directory until ready to publish.
	// The initial file mode still respects the caller's umask.
	stage, err := os.MkdirTemp(filepath.Dir(path), ".latest-scan-*")
	if err != nil {
		return fmt.Errorf("create scan staging directory: %w", err)
	}
	name := filepath.Join(stage, "scan")
	defer func() {
		if cleanupErr := cleanup(name, stage); cleanupErr != nil {
			if published {
				cleanupErr = fmt.Errorf("scan was saved, but staging cleanup failed: %w", cleanupErr)
			}
			resultErr = errors.Join(resultErr, cleanupErr)
		}
	}()
	var f *os.File
	if info == nil {
		f, err = os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	} else {
		f, err = createReplacementScan(path, name, info)
	}
	if err != nil {
		return fmt.Errorf("create temporary scan: %w", err)
	}
	if err := write(f, data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write scan: %w", err)
	}
	if info != nil {
		if err := f.Chmod(existingMode); err != nil {
			_ = f.Close()
			return fmt.Errorf("preserve scan permissions: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync scan: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close scan: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("replace scan: %w", err)
	}
	published = true
	return nil
}

// LoadLatest reads the most recent persisted scan from disk.
func LoadLatest() (*PersistedScan, error) {
	data, err := os.ReadFile(LatestScanPath())
	if err != nil {
		return nil, err
	}
	var ps PersistedScan
	if err := json.Unmarshal(data, &ps); err != nil {
		return nil, fmt.Errorf("parse findings: %w", err)
	}
	return &ps, nil
}
