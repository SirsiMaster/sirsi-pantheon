package main

import (
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

func TestSetupCommandInjectedOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      setup.Status
		intentional bool
		ready       bool
		wantErr     bool
	}{
		{"failed ready", setup.StatusFailed, false, true, true},
		{"failed incomplete", setup.StatusFailed, false, false, true},
		{"unqualified ready", setup.StatusSkipped, false, true, true},
		{"unqualified incomplete", setup.StatusSkipped, false, false, true},
		{"quarantine intentional ready", setup.StatusSkipped, true, true, false},
		{"quarantine intentional incomplete", setup.StatusSkipped, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldInstall, oldJSON, oldSurfaces := setupInstall, setupJSON, setupSurfaces
			setupInstall, setupJSON, setupSurfaces = false, false, "cli"
			t.Cleanup(func() { setupInstall, setupJSON, setupSurfaces = oldInstall, oldJSON, oldSurfaces })

			var calls []string
			record := func(s string) { calls = append(calls, s) }
			result := func(s string) setup.InstallResult {
				record(s)
				return setup.InstallResult{Surface: setup.SurfaceCLI, Status: setup.StatusOK, Message: s}
			}
			actions := setupActions{
				platform:       "darwin",
				terminal:       func(uintptr) bool { return false },
				json:           func() error { t.Fatal("unexpected JSON path"); return nil },
				installSurface: func(setup.Surface) setup.InstallResult { return result("surface") },
				installMenubar: func() setup.InstallResult {
					record("menubar")
					return setup.InstallResult{Surface: setup.SurfaceCLI, Status: tc.status, IntentionalSkip: tc.intentional, Message: "observed quarantine outcome"}
				},
				installCTR:   func() ([]string, error) { record("ctr"); return nil, nil },
				dependencies: func() []setup.Dependency { return []setup.Dependency{{Name: "fixture", Required: true}} },
				installed:    func(setup.Dependency) (bool, string) { record("dependency"); return tc.ready, "" },
				installDependency: func(setup.Dependency, io.Writer, io.Writer) error {
					t.Fatal("unexpected dependency install")
					return nil
				},
				fullDiskAccess:     func() bool { record("permission"); return tc.ready },
				binaryPath:         func() string { return "/fixture/sirsi" },
				openFullDiskAccess: func() error { t.Fatal("unexpected permission pane"); return nil },
				registerWake:       func() ([]string, error) { record("registration"); return nil, nil },
				installRouter:      func() setup.InstallResult { return result("router") },
				installBroker:      func() setup.InstallResult { return result("broker") },
				armGate:            func() setup.InstallResult { return result("gate") },
				currentRepo:        func() string { t.Fatal("unexpected repository probe"); return "" },
				installRunner:      func(string, string, func(string)) error { t.Fatal("unexpected runner install"); return nil },
			}
			// Cobra's returned error is what the CLI propagates as a nonzero exit.
			cmd := &cobra.Command{Use: "setup", SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error { return runSetupWith(c, args, actions) }}
			out := captureSetupOutput(t, func() {
				err := cmd.Execute()
				if (err != nil) != tc.wantErr {
					t.Fatalf("Execute error = %v, want error %v", err, tc.wantErr)
				}
				if tc.wantErr && (!strings.Contains(err.Error(), "observed quarantine outcome") || !strings.Contains(err.Error(), "other setup actions may already have completed")) {
					t.Fatalf("missing partial-outcome warning: %v", err)
				}
			})
			wantCalls := []string{"surface", "menubar", "ctr", "dependency", "permission", "registration", "router", "broker", "gate", "dependency"}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, wantCalls)
			}
			wantSummary := "Setup incomplete:"
			if tc.ready {
				wantSummary = "Required dependencies and Full Disk Access are ready."
			}
			if !strings.Contains(out, wantSummary) {
				t.Fatalf("missing summary %q in %q", wantSummary, out)
			}
			if !strings.Contains(out, "observed quarantine outcome") {
				t.Fatalf("missing menu-bar outcome in %q", out)
			}
		})
	}
}

func TestSetupCommandJSONDispatchOnly(t *testing.T) {
	old := setupJSON
	setupJSON = true
	t.Cleanup(func() { setupJSON = old })
	marker := errors.New("JSON handler called")
	cmd := &cobra.Command{Use: "setup", SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error {
		return runSetupWith(c, args, setupActions{json: func() error { return marker }})
	}}
	if err := cmd.Execute(); !errors.Is(err, marker) {
		t.Fatalf("JSON dispatch: %v", err)
	}
}

func captureSetupOutput(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "setup-output")
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = file, file
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr; _ = file.Close() }()
	f()
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
