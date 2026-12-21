package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

type setupCommandCase struct {
	name                        string
	status                      setup.Status
	intentional, ready, wantErr bool
}

type setupFixtureOutput struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
}

func (w *setupFixtureOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	const limit = 256 << 10
	n := len(p)
	if remaining := limit - w.buf.Len(); len(p) > remaining {
		w.truncated = true
		p = p[:remaining]
	}
	_, _ = w.buf.Write(p)
	return n, nil
}

func selectedSetupFixture(name string) bool {
	want := "-test.run=^" + name + "$"
	for _, arg := range os.Args[1:] {
		if arg == want {
			return true
		}
	}
	return false
}

func TestSetupFixtureOutputLimit(t *testing.T) {
	var out setupFixtureOutput
	first := bytes.Repeat([]byte("x"), 256<<10)
	if n, err := out.Write(first); err != nil || n != len(first) || out.truncated {
		t.Fatalf("first write=%d err=%v truncated=%v", n, err, out.truncated)
	}
	second := []byte("overflow")
	if n, err := out.Write(second); err != nil || n != len(second) || !out.truncated || out.buf.Len() != 256<<10 {
		t.Fatalf("second write=%d err=%v truncated=%v retained=%d", n, err, out.truncated, out.buf.Len())
	}
}

func setupCommandCases() []setupCommandCase {
	return []setupCommandCase{
		{"installed ready", setup.StatusOK, false, true, false},
		{"installed incomplete", setup.StatusOK, false, false, false},
		{"failed ready", setup.StatusFailed, false, true, true},
		{"failed incomplete", setup.StatusFailed, false, false, true},
		{"unqualified ready", setup.StatusSkipped, false, true, true},
		{"unqualified incomplete", setup.StatusSkipped, false, false, true},
		{"quarantine intentional ready", setup.StatusSkipped, true, true, false},
		{"quarantine intentional incomplete", setup.StatusSkipped, true, false, false},
	}
}

func setupCommandSubprocess(t *testing.T, name, fixture string) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^"+name+"$", "-test.v")
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "PATH=/usr/bin:/bin", "MAAT_SUBMIT_HELPER=1", "PANTHEON_SETUP_COMMAND_FIXTURE=" + fixture}
	var out setupFixtureOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if err != nil {
		t.Fatalf("fixture subprocess: %v: %s", err, out.buf.String())
	}
	if out.truncated {
		t.Fatal("fixture output exceeded limit")
	}
	return out.buf.Bytes()
}

func TestSetupCommandInjectedOutcomes(t *testing.T) {
	for _, tc := range setupCommandCases() {
		t.Run(tc.name, func(t *testing.T) {
			out := setupCommandSubprocess(t, "TestSetupCommandFixtureHelper", tc.name)
			wantSummary := "Setup incomplete:"
			if tc.ready {
				wantSummary = "Required dependencies and Full Disk Access are ready."
			}
			if !strings.Contains(string(out), wantSummary) || !strings.Contains(string(out), "observed quarantine outcome") {
				t.Fatalf("missing expected output in %q", out)
			}
		})
	}
}

func TestSetupCommandFixtureHelper(t *testing.T) {
	child := os.Getenv("PANTHEON_SETUP_COMMAND_FIXTURE")
	if child == "" || os.Getenv("MAAT_SUBMIT_HELPER") != "1" || !selectedSetupFixture("TestSetupCommandFixtureHelper") {
		t.Skip("subprocess fixture only")
	}
	for _, tc := range setupCommandCases() {
		if tc.name == child {
			runSetupCommandFixture(t, tc)
			return
		}
	}
	t.Fatalf("unknown fixture %q", child)
}

func runSetupCommandFixture(t *testing.T, tc setupCommandCase) {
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
		platform: "darwin", terminal: func(uintptr) bool { return false },
		json:           func() error { t.Fatal("unexpected JSON path"); return nil },
		installSurface: func(setup.Surface) setup.InstallResult { return result("surface") },
		installMenubar: func() setup.InstallResult {
			record("menubar")
			return setup.InstallResult{Surface: setup.SurfaceMenubar, Status: tc.status, IntentionalSkip: tc.intentional, Message: "observed quarantine outcome"}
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
	cmd := &cobra.Command{Use: "setup", SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error { return runSetupWith(c, args, actions) }}
	err := cmd.Execute()
	if (err != nil) != tc.wantErr {
		t.Fatalf("Execute error = %v, want error %v", err, tc.wantErr)
	}
	if tc.wantErr && (!strings.Contains(err.Error(), "observed quarantine outcome") || !strings.Contains(err.Error(), "other setup actions may already have completed")) {
		t.Fatalf("missing partial-outcome warning: %v", err)
	}
	wantCalls := []string{"surface", "menubar", "ctr", "dependency", "permission", "registration", "router", "broker", "gate", "dependency"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", calls, wantCalls)
	}
}

func TestSetupCommandJSONDispatchOnly(t *testing.T) {
	out := setupCommandSubprocess(t, "TestSetupCommandJSONFixtureHelper", "json")
	if !strings.Contains(string(out), "SETUP_JSON_DISPATCH_VERIFIED") {
		t.Fatalf("JSON fixture did not complete: %q", out)
	}
}

func TestSetupCommandJSONFixtureHelper(t *testing.T) {
	if os.Getenv("MAAT_SUBMIT_HELPER") != "1" || os.Getenv("PANTHEON_SETUP_COMMAND_FIXTURE") != "json" || !selectedSetupFixture("TestSetupCommandJSONFixtureHelper") {
		t.Skip("subprocess fixture only")
	}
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
	t.Log("SETUP_JSON_DISPATCH_VERIFIED")
}
