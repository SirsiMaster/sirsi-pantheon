//go:build !windows

package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestDiskGrowthCLIRecordsFirstAdvisoryInIsolatedHome(t *testing.T) {
	home := t.TempDir()
	extra := []string{"HOME=" + home}
	probe := exec.Command("/usr/bin/env")
	probe.Env = sirsiTestEnv(repoRoot, testStoreDB, extra...)
	env, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(env), "\n") {
		if strings.HasPrefix(line, "HOME=") {
			if line != "HOME="+home {
				t.Fatal("HOME isolation failed")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("HOME missing")
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := jackal.AnalyzeResult{Path: "/private/secret-root", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 10}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes = 110
	write := func(name string, v jackal.AnalyzeResult) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(home, name)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	before, after := write("before.json", a), write("after.json", b)
	quietOut, quietErr, err := runSirsiWithEnv(t, 30*time.Second, extra, "disk-growth", "--before", before, "--after", after, "--threshold", "1000", "--record-alert", "--json")
	if err != nil {
		t.Fatalf("below threshold: %v %s", err, quietErr)
	}
	var quiet struct {
		Recording struct {
			Status string `json:"status"`
		} `json:"recording"`
	}
	if err := json.Unmarshal([]byte(quietOut), &quiet); err != nil || quiet.Recording.Status != "not-triggered" {
		t.Fatalf("below-threshold output: %+v %v", quiet, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi", "maat", "decisions.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("below-threshold journal unexpectedly exists: %v", err)
	}
	run := func() string {
		t.Helper()
		out, errout, err := runSirsiWithEnv(t, 30*time.Second, extra, "disk-growth", "--before", before, "--after", after, "--threshold", "1", "--record-alert", "--json")
		if err != nil {
			t.Fatalf("record: %v %s", err, errout)
		}
		return out
	}
	var result struct {
		Recording struct {
			Status   string `json:"status"`
			Advisory struct {
				BytesPerDay int64 `json:"bytes_per_day"`
			} `json:"advisory"`
		} `json:"recording"`
	}
	if err := json.Unmarshal([]byte(run()), &result); err != nil {
		t.Fatal(err)
	}
	if result.Recording.Status != "recorded" || result.Recording.Advisory.BytesPerDay != 100 {
		t.Fatalf("first: %+v", result)
	}
	b.AllocatedBytes = 210
	write("after.json", b)
	if err := json.Unmarshal([]byte(run()), &result); err != nil {
		t.Fatal(err)
	}
	if result.Recording.Status != "already-recorded" || result.Recording.Advisory.BytesPerDay != 100 {
		t.Fatalf("repeat: %+v", result)
	}
	path := filepath.Join(home, ".sirsi", "maat", "decisions.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 || bytes.Contains(raw, []byte("secret-root")) {
		t.Fatal("journal duplicated or leaked path")
	}
}
