package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func TestGemmaStatusRoutesWithoutGeneration(t *testing.T) {
	statusCalls, promptCalls := 0, 0
	root := &cobra.Command{Use: "gemma", RunE: func(*cobra.Command, []string) error {
		promptCalls++
		return nil
	}}
	root.AddCommand(newGemmaStatusCmd(func(*cobra.Command) error { statusCalls++; return nil }))
	root.SetArgs([]string{"status"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if statusCalls != 1 || promptCalls != 0 {
		t.Fatalf("status calls=%d prompt calls=%d", statusCalls, promptCalls)
	}
	actual, _, err := gemmaCmd.Find([]string{"status"})
	if err != nil || actual == gemmaCmd || actual.Name() != "status" {
		t.Fatalf("production command routing: command=%v err=%v", actual, err)
	}
}

func TestGemmaStatusRejectsExtraArguments(t *testing.T) {
	called := false
	root := &cobra.Command{Use: "gemma", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(newGemmaStatusCmd(func(*cobra.Command) error { called = true; return nil }))
	root.SetArgs([]string{"status", "unexpected"})
	if err := root.Execute(); err == nil || called {
		t.Fatalf("extra argument: err=%v status called=%t", err, called)
	}
}

func TestGemmaStatusJSONReportsQuarantine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "Library", "LaunchAgents", "ai.sirsi.gemma-broker.plist.quarantined")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := gemmaServeStatus(&out, home, true); err != nil {
		t.Fatal(err)
	}
	var got gemmaServiceStatus
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("status is not JSON: %v", err)
	}
	if got.State != "quarantined" || got.QuarantinePath != path || got.Endpoint != "" {
		t.Fatalf("unexpected quarantine report: %+v", got)
	}
}
