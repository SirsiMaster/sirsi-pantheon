package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnalyzeCLIReportsAllHiddenEntries(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 23; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf(".hidden-%02d", i)), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runSirsi(t, 30*time.Second, "analyze", root, "--json", "--limit", "1")
	if err != nil {
		t.Fatalf("analyze failed: %v: %s", err, stderr)
	}
	var result struct {
		Complete  bool
		TotalSize int64
		Entries   []struct{ Name string }
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("invalid JSON: %v: %s", err, stdout)
	}
	if !result.Complete || result.TotalSize != 23 || len(result.Entries) != 23 {
		t.Fatalf("JSON omitted entries or marked scan incomplete: %+v", result)
	}
}

func TestAnalyzeCLIRejectsInvalidLimits(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"analyze", root, "--timeout", "0s"}, {"analyze", root, "--limit", "-1"}} {
		_, _, err := runSirsi(t, 30*time.Second, args...)
		if err == nil {
			t.Fatalf("expected refusal for %v", args)
		}
	}
}

func TestAnalyzeCLIReportsIncompleteScan(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("current user can read mode-000 directory")
	}
	stdout, _, err := runSirsi(t, 30*time.Second, "analyze", root, "--json")
	if err == nil {
		t.Fatal("incomplete scan must exit nonzero")
	}
	var result struct {
		Complete   bool
		IssueCount int
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("invalid partial JSON: %v: %s", err, stdout)
	}
	if result.Complete || result.IssueCount == 0 {
		t.Fatalf("missing incomplete indication: %+v", result)
	}
}

func TestAnalyzeCLIReportsUnreadableRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0700) })
	if _, err := os.ReadDir(root); err == nil {
		t.Skip("current user can read mode-000 directory")
	}
	stdout, _, err := runSirsi(t, 30*time.Second, "analyze", root, "--json")
	if err == nil {
		t.Fatal("unreadable root must exit nonzero")
	}
	var result struct {
		Complete   bool
		IssueCount int
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("invalid partial JSON for unreadable root: %v: %s", err, stdout)
	}
	if result.Complete || result.IssueCount == 0 {
		t.Fatalf("missing root read issue: %+v", result)
	}
}

func TestAnalyzeCLIExclusions(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"private,one", "visible"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "file"), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runSirsi(t, 30*time.Second, "analyze", root, "--json", "--exclude", "private,one")
	if err != nil {
		t.Fatalf("scoped analysis failed: %v: %s", err, stderr)
	}
	var result struct {
		Complete, ScopeComplete bool
		ExcludedCount           int
		TotalSize               int64
		Entries                 []struct{ Name string }
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Complete || !result.ScopeComplete || result.ExcludedCount != 1 || result.TotalSize != 5 || len(result.Entries) != 1 || result.Entries[0].Name != "visible" {
		t.Fatalf("incorrect scoped result: %+v", result)
	}
}

func TestAnalyzeCLIUnmatchedExclusionFails(t *testing.T) {
	root := t.TempDir()
	stdout, _, err := runSirsi(t, 30*time.Second, "analyze", root, "--json", "--exclude", "not-present")
	if err == nil {
		t.Fatal("unmatched exclusion must fail")
	}
	var result struct {
		Complete, ScopeComplete bool
		IssueCount              int
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("invalid partial JSON: %v", err)
	}
	if result.Complete || result.ScopeComplete || result.IssueCount != 1 {
		t.Fatalf("unmatched exclusion not reported: %+v", result)
	}
}
