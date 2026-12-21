//go:build !windows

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
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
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
	a := jackal.AnalyzeResult{Path: "/private/secret-root", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: false, ExcludedPaths: []string{"private-excluded"}, ExcludedMatches: []string{"private-excluded"}, ExcludedCount: 1, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 10}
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
			Evidence string `json:"evidence"`
			Advisory struct {
				AlertKey    string `json:"alert_key"`
				BytesPerDay int64  `json:"bytes_per_day"`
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
	if bytes.Count(raw, []byte("\n")) != 1 || bytes.Contains(raw, []byte("secret-root")) || bytes.Contains(raw, []byte("private-excluded")) {
		t.Fatal("journal duplicated or leaked path")
	}

	// Read the same retained decision through the actual CLI and stdio MCP
	// entry points, using the same isolated home and journal.
	caseJSON, caseErr, err := runSirsiWithEnv(t, 30*time.Second, extra, "maat", "casebook", "--json")
	if err != nil {
		t.Fatalf("casebook CLI: %v %s", err, caseErr)
	}
	var cliView casebook.View
	if err := json.Unmarshal([]byte(caseJSON), &cliView); err != nil {
		t.Fatal(err)
	}
	assertView := func(surface string, view casebook.View, raw string) {
		t.Helper()
		if len(view.Cases) != 1 || view.Cases[0].DiskGrowthAlert == nil {
			t.Fatalf("%s cases: %+v", surface, view.Cases)
		}
		c := view.Cases[0]
		if c.Evidence != result.Recording.Evidence || c.DiskGrowthAlert.AlertKey != result.Recording.Advisory.AlertKey || c.DiskGrowthAlert.BytesPerDay != 100 {
			t.Fatalf("%s changed retained receipt: %+v", surface, c)
		}
		if strings.Contains(raw, "secret-root") || strings.Contains(raw, "private-excluded") {
			t.Fatalf("%s exposed the private root or exclusion", surface)
		}
	}
	assertView("CLI", cliView, caseJSON)
	ctx, cancel := context.WithTimeout(context.Background(), hangBound(30*time.Second))
	defer cancel()
	mcp := exec.CommandContext(ctx, testBinary, "mcp")
	mcp.Dir = repoRoot
	mcp.Env = sirsiTestEnv(repoRoot, testStoreDB, extra...)
	mcp.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"maat_casebook","arguments":{}}}` + "\n")
	var mcpErr bytes.Buffer
	mcp.Stderr = &mcpErr
	output, err := mcp.Output()
	if err != nil {
		t.Fatalf("MCP: %v %s", err, &mcpErr)
	}
	dec := json.NewDecoder(bytes.NewReader(output))
	var init struct {
		ID    int             `json:"id"`
		Error json.RawMessage `json:"error"`
	}
	if err := dec.Decode(&init); err != nil || init.ID != 1 || len(init.Error) != 0 {
		t.Fatalf("MCP initialize: %+v %v", init, err)
	}
	var response struct {
		ID     int             `json:"id"`
		Error  json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := dec.Decode(&response); err != nil || response.ID != 2 || len(response.Error) != 0 || response.Result.IsError || len(response.Result.Content) != 1 {
		t.Fatalf("MCP casebook: %+v %v", response, err)
	}
	var mcpView casebook.View
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &mcpView); err != nil {
		t.Fatal(err)
	}
	assertView("MCP", mcpView, response.Result.Content[0].Text)
}
