package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSetupJSONReadiness(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		for _, tc := range []struct {
			missing    int
			fda, ready bool
		}{
			{0, true, true}, {0, false, false}, {1, true, false}, {1, false, false},
		} {
			var b bytes.Buffer
			if err := writeSetupJSON(&b, setupJSONReport{Platform: platform, MissingRequired: tc.missing, FullDiskAccess: tc.fda}); err != nil {
				t.Fatal(err)
			}
			var got setupJSONReport
			if err := json.Unmarshal(b.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			scope := "required dependency commands found on PATH and system TCC-directory read probe"
			if platform != "darwin" {
				scope = "required dependency commands found on PATH (Full Disk Access not applicable)"
			}
			if got.Ready != tc.ready || got.ReadinessScope != scope {
				t.Errorf("platform=%s missing=%d FDA=%t: %s", platform, tc.missing, tc.fda, b.String())
			}
		}
	}
}

// The sentinel argument prevents an inherited environment variable from turning a
// normal test invocation into a helper process.
func TestSetupOutputHelper(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "setup-output-child" {
		return
	}
	switch os.Getenv("SIRSI_SETUP_TEST_MODE") {
	case "json":
		if err := setupCmd.Flags().Set("json", "true"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := setupCmd.RunE(setupCmd, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "ready":
		printSetupSummary(0, true)
	case "missing":
		printSetupSummary(1, true)
	case "fda":
		printSetupSummary(0, false)
	case "probe-pass":
		printSetupFDAProbe(true)
	case "probe-fail":
		printSetupFDAProbe(false)
	default:
		fmt.Fprintln(os.Stderr, "invalid fixture mode")
		os.Exit(1)
	}
	os.Exit(0)
}

type setupBoundedOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *setupBoundedOutput) Write(p []byte) (int, error) {
	const limit = 64 * 1024
	n := len(p)
	remaining := limit - b.buf.Len()
	if n > remaining {
		b.overflow = true
		p = p[:remaining]
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func (b *setupBoundedOutput) String() string { return b.buf.String() }

func TestSetupOutputBound(t *testing.T) {
	var b setupBoundedOutput
	payload := bytes.Repeat([]byte("x"), 70*1024)
	if n, err := b.Write(payload); err != nil || n != len(payload) || !b.overflow || b.buf.Len() != 64*1024 {
		t.Fatalf("n=%d err=%v overflow=%t retained=%d", n, err, b.overflow, b.buf.Len())
	}
}

func runSetupOutputFixture(t *testing.T, mode string) (string, string) {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSetupOutputHelper$", "--", "setup-output-child")
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "PATH=" + bin, "SIRSI_SETUP_TEST_MODE=" + mode, "MAAT_SUBMIT_HELPER=1"}
	var stdout, stderr setupBoundedOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if err != nil || ctx.Err() != nil || stdout.overflow || stderr.overflow {
		t.Fatalf("fixture %s: err=%v timeout=%v overflow=%t/%t stdout=%q stderr=%q", mode, err, ctx.Err(), stdout.overflow, stderr.overflow, stdout.String(), stderr.String())
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "bin" {
		t.Fatalf("fixture wrote to HOME: %v", entries)
	}
	return stdout.String(), stderr.String()
}

func TestSetupJSONCommand(t *testing.T) {
	stdout, _ := runSetupOutputFixture(t, "json")
	var got setupJSONReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Platform != runtime.GOOS || got.ReadinessScope != setupReadinessScope(runtime.GOOS) || got.Ready != (got.MissingRequired == 0 && got.FullDiskAccess) {
		t.Errorf("unexpected setup JSON: %s", stdout)
	}
}

func TestSetupSummary(t *testing.T) {
	for _, tc := range []struct{ mode, want, absent string }{
		{"ready", "Required dependency commands were found on PATH and the system TCC-directory read probe passed", "Pantheon is ready"},
		{"missing", "required dependency(ies) still missing", "are ready"},
		{"fda", "System TCC-directory read probe did not pass; reason unknown", "are ready"},
		{"probe-pass", "not a complete permission audit", "Full Disk Access: granted"},
		{"probe-fail", "reason is unknown", "Full Disk Access: not granted"},
	} {
		out, errout := runSetupOutputFixture(t, tc.mode)
		combined := out + errout
		if !strings.Contains(combined, tc.want) || strings.Contains(combined, tc.absent) {
			t.Errorf("%s: %q", tc.mode, combined)
		}
	}
}
