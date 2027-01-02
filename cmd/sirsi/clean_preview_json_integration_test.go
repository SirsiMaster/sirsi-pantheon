package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

// These subprocesses execute only the dry-run command against per-case HOME
// directories and synthetic findings; they never invoke cleanup.
func TestCleanPreviewJSONContract(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		scan       *jackal.PersistedScan
		invalid    bool
		wantStatus string
		wantErr    bool
		wantCount  int
		wantPaths  []string
		rowMargin  int
		rawScan    string
	}{
		{name: "missing", args: []string{"anubis", "clean", "--dry-run", "--only", "/synthetic/a", "--json"}, wantStatus: "error", wantErr: true},
		{name: "malformed", args: []string{"anubis", "clean", "--dry-run", "--json"}, invalid: true, wantStatus: "error", wantErr: true},
		{name: "null-scan", args: []string{"anubis", "clean", "--dry-run", "--json"}, rawScan: "null", wantStatus: "error", wantErr: true},
		{name: "missing-findings", args: []string{"anubis", "clean", "--dry-run", "--json"}, rawScan: "{}", wantStatus: "error", wantErr: true},
		{name: "null-findings", args: []string{"anubis", "clean", "--dry-run", "--json"}, rawScan: `{"findings":null}`, wantStatus: "error", wantErr: true},
		{name: "empty", args: []string{"clean", "--dry-run", "--json"}, scan: &jackal.PersistedScan{Findings: []jackal.PersistedFinding{}}, wantStatus: "preview"},
		{name: "no-selected-match", args: []string{"anubis", "clean", "--dry-run", "--only", "/synthetic/missing", "--json"}, scan: previewFixture(), wantStatus: "preview"},
		{name: "selected-safe-only", args: []string{"anubis", "clean", "--dry-run", "--only", "/synthetic/a", "--only", "/synthetic/b", "--only", "/synthetic/warning", "--json"}, scan: previewFixture(), wantStatus: "preview", wantCount: 1, wantPaths: []string{"/synthetic/a"}},
		{name: "selected-including-caution", args: []string{"anubis", "clean", "--dry-run", "--include-caution", "--only", "/synthetic/a", "--only", "/synthetic/b", "--only", "/synthetic/warning", "--yes", "--json"}, scan: previewFixture(), wantStatus: "preview", wantCount: 2, wantPaths: []string{"/synthetic/a", "/synthetic/b"}},
		{name: "oversized-plan", args: []string{"anubis", "clean", "--dry-run", "--json"}, scan: largePreviewFixture(), wantStatus: "error", wantErr: true},
		{name: "oversized-target", args: []string{"anubis", "clean", "--dry-run", "--json"}, scan: largePreviewTargetFixture(), wantStatus: "error", wantErr: true},
		{name: "near-aggregate-limit", args: []string{"anubis", "clean", "--dry-run", "--json"}, scan: previewFixture(), rowMargin: 4096, wantStatus: "preview", wantCount: 1},
		{name: "envelope-exceeds-limit", args: []string{"anubis", "clean", "--dry-run", "--json"}, scan: previewFixture(), rowMargin: 8, wantStatus: "error", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			fixtureDir := filepath.Join(home, "synthetic")
			if err := os.MkdirAll(fixtureDir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a", "b", "warning"} {
				if err := os.WriteFile(filepath.Join(fixtureDir, name), []byte("keep-"+name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.scan != nil || tc.invalid || tc.rawScan != "" {
				dir := filepath.Join(home, ".config", "pantheon", "findings")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				data := []byte("{")
				if tc.rawScan != "" {
					data = []byte(tc.rawScan)
				}
				if tc.scan != nil {
					var err error
					scan := *tc.scan
					scan.Findings = append(make([]jackal.PersistedFinding, 0, len(tc.scan.Findings)), tc.scan.Findings...)
					for i := range scan.Findings {
						scan.Findings[i].Path = strings.Replace(scan.Findings[i].Path, "/synthetic", fixtureDir, 1)
					}
					if tc.rowMargin != 0 {
						scan.Findings = scan.Findings[:1]
						f := &scan.Findings[0]
						row, err := json.Marshal(struct {
							Path      string          `json:"path"`
							Rule      string          `json:"rule"`
							Severity  jackal.Severity `json:"severity"`
							SizeBytes int64           `json:"size_bytes"`
						}{f.Path, f.RuleName, f.Severity, f.SizeBytes})
						if err != nil {
							t.Fatal(err)
						}
						padding := (4 << 20) - tc.rowMargin - len(row) - 2
						if padding < 0 {
							t.Fatal("invalid fixture padding")
						}
						f.Path += strings.Repeat("x", padding)
					}
					data, err = json.Marshal(scan)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, "latest-scan.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := append([]string(nil), tc.args...)
			for i := range args {
				args[i] = strings.Replace(args[i], "/synthetic", fixtureDir, 1)
			}
			stdout, stderr, err := runSirsiWithEnv(t, 30*time.Second, []string{"HOME=" + home}, args...)
			if len(stdout)+len(stderr) > 4<<20 {
				t.Fatalf("aggregate output = %d bytes, exceeds 4 MiB", len(stdout)+len(stderr))
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("exit error=%v wantErr=%v stdout=%q stderr=%q", err, tc.wantErr, stdout, stderr)
			}
			var got struct {
				Command string   `json:"command"`
				Status  string   `json:"status"`
				Summary string   `json:"summary"`
				Errors  []string `json:"errors"`
				Targets []struct {
					Path      string `json:"path"`
					SizeBytes int64  `json:"size_bytes"`
				} `json:"targets"`
			}
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("invalid JSON: %v stdout=%q stderr=%q", err, stdout, stderr)
			}
			if strings.Contains(stderr, "\x1b[") || strings.Contains(stderr, "P A N T H E O N") {
				t.Fatalf("styled JSON stderr: %q", stderr)
			}
			if got.Command != "sirsi clean" || got.Status != tc.wantStatus || got.Summary == "" {
				t.Fatalf("wrong result: %+v", got)
			}
			if tc.wantErr && len(got.Errors) == 0 {
				t.Fatalf("failure missing error: %+v", got)
			}
			if !tc.wantErr && got.Targets == nil {
				t.Fatalf("preview must include an array of targets: %s", stdout)
			}
			if !tc.wantErr && len(got.Targets) != tc.wantCount {
				t.Fatalf("targets=%+v want %d", got.Targets, tc.wantCount)
			}
			for i, path := range tc.wantPaths {
				if got.Targets[i].Path != strings.Replace(path, "/synthetic", fixtureDir, 1) {
					t.Fatalf("targets=%+v", got.Targets)
				}
				wantSize := int64(11)
				if path == "/synthetic/b" {
					wantSize = 17
				}
				if got.Targets[i].SizeBytes != wantSize {
					t.Fatalf("target size = %d, want %d", got.Targets[i].SizeBytes, wantSize)
				}
			}
			for _, name := range []string{"a", "b", "warning"} {
				data, err := os.ReadFile(filepath.Join(fixtureDir, name))
				if err != nil || string(data) != "keep-"+name {
					t.Fatalf("preview changed %s: %q, %v", name, data, err)
				}
			}
		})
	}
}

// The pipe remains open and sends no answer. A refusal must not wait for input
// or reach the cleanup engine, and the synthetic target must remain unchanged.
func TestCleanJSONInteractiveConfirmationRefused(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "keep")
	if err := os.WriteFile(file, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".config", "pantheon", "findings")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(&jackal.PersistedScan{Findings: []jackal.PersistedFinding{{RuleName: "fixture", Path: file, Severity: jackal.SeveritySafe}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "latest-scan.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	cmd := exec.CommandContext(ctx, testBinary, "anubis", "clean", "--confirm", "--only", file, "--json")
	cmd.Dir = repoRoot
	cmd.Env = sirsiTestEnv(repoRoot, testStoreDB, "HOME="+home)
	cmd.Stdin = reader
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatal("JSON interactive confirmation waited for an answer")
	}
	if err == nil {
		t.Fatal("expected nonzero refusal")
	}
	var result struct {
		Status string   `json:"status"`
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Status != "error" || len(result.Errors) == 0 {
		t.Fatalf("unexpected result: %q %v", stdout.String(), err)
	}
	if strings.Contains(stderr.String(), "Proceed?") || strings.Contains(stderr.String(), "\x1b[") {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "unchanged" {
		t.Fatalf("fixture changed: %q %v", got, err)
	}
}

func TestCleanInvalidScanHumanError(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "pantheon", "findings")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "latest-scan.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runSirsiWithEnv(t, 30*time.Second, []string{"HOME=" + home}, "anubis", "clean", "--dry-run")
	if err == nil || !strings.Contains(stderr, "could not be read or parsed") || strings.Contains(stderr, "System is clean") {
		t.Fatalf("invalid scan should be reported as an error: err=%v stderr=%q", err, stderr)
	}
}

func TestCleanJSONConfirmedEmptyPlanDoesNotApply(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "pantheon", "findings")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "latest-scan.json"), []byte(`{"findings":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runSirsiWithEnv(t, 30*time.Second, []string{"HOME=" + home}, "anubis", "clean", "--confirm", "--yes", "--json")
	var result struct {
		Status string `json:"status"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &result) != nil || result.Status != "no_action" {
		t.Fatalf("empty confirmed plan: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func previewFixture() *jackal.PersistedScan {
	return &jackal.PersistedScan{Findings: []jackal.PersistedFinding{
		{RuleName: "fixture", Path: "/synthetic/a", Description: "safe", Severity: jackal.SeveritySafe, SizeBytes: 11},
		{RuleName: "fixture", Path: "/synthetic/b", Description: "caution", Severity: jackal.SeverityCaution, SizeBytes: 17},
		{RuleName: "fixture", Path: "/synthetic/warning", Description: "warning", Severity: jackal.SeverityWarning, SizeBytes: 23},
	}}
}

func largePreviewFixture() *jackal.PersistedScan {
	findings := make([]jackal.PersistedFinding, 10001)
	for i := range findings {
		findings[i] = jackal.PersistedFinding{RuleName: "fixture", Path: "/synthetic/a", Severity: jackal.SeveritySafe, SizeBytes: 11}
	}
	return &jackal.PersistedScan{Findings: findings}
}

func largePreviewTargetFixture() *jackal.PersistedScan {
	return &jackal.PersistedScan{Findings: []jackal.PersistedFinding{{
		RuleName: "fixture", Path: "/synthetic/" + strings.Repeat("x", (4<<20)+1), Severity: jackal.SeveritySafe,
	}}}
}
