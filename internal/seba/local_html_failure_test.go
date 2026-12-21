package seba

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalHTMLReportsCleanupFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "output")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	cleanupErr := errors.New("synthetic cleanup failure")
	err := writeLocalHTMLWith(target, "inert fixture", func(string) error { return nil }, func(*os.File) error { return nil }, func(string) error { return cleanupErr })
	if err == nil || !errors.Is(err, cleanupErr) || !strings.Contains(err.Error(), "replace diagram") {
		t.Fatalf("missing replacement or cleanup error: %v", err)
	}
}

func TestLocalHTMLACLFailureDoesNotWriteContent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "output")
	aclErr := errors.New("synthetic ACL refusal")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeLocalHTMLWith(target, "new sensitive fixture", func(string) error { return nil }, func(*os.File) error { return aclErr }, os.Remove)
	if !errors.Is(err, aclErr) {
		t.Fatalf("missing ACL error: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "original" {
		t.Fatalf("existing output changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v %v", entries, err)
	}
}

func TestGraphRecordsInstalledOutputWhenCleanupFails(t *testing.T) {
	g := NewGraph()
	var data map[string]string
	g.writeHTML = func(string, string) error {
		return errors.Join(errHTMLInstalledCleanup, errors.New("synthetic cleanup failure"))
	}
	g.inscribe = func(_ string, _ string, _ string, d map[string]string) { data = d }
	err := g.RenderHTML("inert-output")
	if !errors.Is(err, errHTMLInstalledCleanup) || data["cleanup"] != "failed" || data["output"] != "inert-output" {
		t.Fatalf("error=%v data=%v", err, data)
	}
}

func TestLocalHTMLRejectsNonemptyStage(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "output")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	secureDir := func(stage string) error {
		// Simulate an unexpected entry appearing before the directory is secured.
		if err := os.WriteFile(filepath.Join(stage, "unexpected"), []byte("inert"), 0o600); err != nil {
			return err
		}
		return clearLocalHTMLDirACL(stage)
	}
	err := writeLocalHTMLWith(target, "inert output", secureDir, clearLocalHTMLACL, os.Remove)
	if err == nil || !strings.Contains(err.Error(), "staging directory is not empty") || errors.Is(err, errHTMLInstalledCleanup) {
		t.Fatalf("expected rejection before install: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "original" {
		t.Fatalf("existing output changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected directory entries: %v %v", entries, err)
	}
}
