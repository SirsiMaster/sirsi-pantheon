package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/thoth"
	"github.com/spf13/cobra"
)

func captureThothSyncOutput(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old; _ = f.Close() }()
	fn()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(string(data), "")
}

func thothSyncTestCommand() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("dry-run", false, "")
	cmd.Flags().String("since", "", "")
	return cmd
}

func TestThothSyncReportsActualWriter(t *testing.T) {
	for _, tc := range []struct {
		name, delegate, want  string
		wantError, wantNative bool
	}{
		{"native", "", "Derived statistics written to .thoth/stats.generated.yaml; authored memory.yaml was not modified.", false, true},
		{"delegate-noop", "exit 0", "External sync completed (via sirsi-thoth); file changes were not verified.", false, false},
		{"delegate-error", "exit 7", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			root, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, ".thoth"), 0700); err != nil {
				t.Fatal(err)
			}
			memory := filepath.Join(root, ".thoth", "memory.yaml")
			original := []byte("project: authored\n")
			if err := os.WriteFile(memory, original, 0600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			if tc.delegate != "" {
				path := filepath.Join(bin, "thoth-sync")
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.delegate+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			var runErr error
			out := captureThothSyncOutput(t, func() {
				runErr = runThothSyncWith(thothSyncTestCommand(), func(opts thoth.SyncOptions) error {
					called = true
					if opts.RepoRoot != root || !opts.UpdateDate {
						return errors.New("unexpected sync options")
					}
					return os.WriteFile(filepath.Join(root, ".thoth", "stats.generated.yaml"), []byte("fixture: true\n"), 0600)
				})
			})
			if (runErr != nil) != tc.wantError {
				t.Fatalf("error = %v", runErr)
			}
			if called != tc.wantNative {
				t.Fatalf("native called = %v, want %v", called, tc.wantNative)
			}
			if tc.want != "" && !strings.Contains(out, tc.want) {
				t.Fatalf("output = %q, want %q", out, tc.want)
			}
			if strings.Contains(out, "Memory synced") || (tc.wantError && strings.Contains(out, "completed")) {
				t.Fatalf("misleading output: %q", out)
			}
			got, err := os.ReadFile(memory)
			if err != nil || string(got) != string(original) {
				t.Fatalf("memory changed: %q, %v", got, err)
			}
			_, err = os.Stat(filepath.Join(root, ".thoth", "stats.generated.yaml"))
			if (err == nil) != tc.wantNative {
				t.Fatalf("stats file: %v", err)
			}
		})
	}
}

func TestThothSyncNativeFailureIsNotSuccess(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir(filepath.Join(root, ".thoth"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	want := errors.New("synthetic sync failure")
	var got error
	out := captureThothSyncOutput(t, func() { got = runThothSyncWith(thothSyncTestCommand(), func(thoth.SyncOptions) error { return want }) })
	if !errors.Is(got, want) || strings.Contains(out, "Derived statistics written") {
		t.Fatalf("error %v; output %q", got, out)
	}
}

func TestThothSyncDryRunAndSinceAreSafe(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		wantError bool
	}{
		{"dry-run", []string{"--dry-run"}, false},
		{"dry-run-true", []string{"--dry-run=true"}, false},
		{"since", []string{"--since", "48 hours ago"}, true},
		{"empty-since", []string{"--since="}, true},
		{"dry-run-and-since", []string{"--dry-run", "--since=24 hours ago"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			if err := os.Mkdir(filepath.Join(root, ".thoth"), 0700); err != nil {
				t.Fatal(err)
			}
			for name, data := range map[string]string{"memory.yaml": "project: authored\n", "journal.md": "journal fixture\n", "stats.generated.yaml": "previous stats\n"} {
				if err := os.WriteFile(filepath.Join(root, ".thoth", name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			bin := t.TempDir()
			marker := filepath.Join(root, "delegate-was-invoked")
			t.Setenv("PATH", bin)
			t.Setenv("THOTH_TEST_MARKER", marker)
			delegate := filepath.Join(bin, "thoth-sync")
			if err := os.WriteFile(delegate, []byte("#!/bin/sh\nprintf invoked > \"$THOTH_TEST_MARKER\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(delegate, 0700); err != nil {
				t.Fatal(err)
			}
			cmd := thothSyncTestCommand()
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				return runThothSyncWith(cmd, func(thoth.SyncOptions) error { t.Error("native writer invoked"); return nil })
			}
			cmd.SetArgs(tc.args)
			var runErr error
			out := captureThothSyncOutput(t, func() { runErr = cmd.Execute() })
			if (runErr != nil) != tc.wantError {
				t.Fatalf("error: %v", runErr)
			}
			if tc.wantError && !strings.Contains(runErr.Error(), "--since is not supported") {
				t.Fatalf("error: %v", runErr)
			}
			if !tc.wantError && (!strings.Contains(out, "native statistics preview only") || !strings.Contains(out, "external delegate was not invoked or previewed") || !strings.Contains(out, "module_count:")) {
				t.Fatalf("output: %q", out)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("delegate marker: %v", err)
			}
			for name, want := range map[string]string{"memory.yaml": "project: authored\n", "journal.md": "journal fixture\n", "stats.generated.yaml": "previous stats\n"} {
				got, err := os.ReadFile(filepath.Join(root, ".thoth", name))
				if err != nil || string(got) != want {
					t.Fatalf("%s changed: %q %v", name, got, err)
				}
			}
			entries, err := os.ReadDir(filepath.Join(root, ".thoth"))
			if err != nil || len(entries) != 3 {
				t.Fatalf("unexpected .thoth entries: %v %v", entries, err)
			}
		})
	}
}

func TestThothSyncHelpDoesNotPromiseMemoryOrJournalWrites(t *testing.T) {
	if strings.Contains(thothSyncCmd.Short, "memory.yaml") || strings.Contains(thothSyncCmd.Short, "journal.md") || strings.Contains(thothCmd.Long, "Sync memory.yaml and journal.md") {
		t.Fatal("help must not promise memory or journal writes")
	}
}
