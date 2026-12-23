package main

import (
	"bytes"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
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
			scope := "checks that the required commands are installed and that one protected folder can be read (not a full permission check)"
			if platform != "darwin" {
				scope = "checks that the required commands are installed"
			}
			if got.Ready != tc.ready || got.ReadinessScope != scope {
				t.Errorf("platform=%s missing=%d FDA=%t: %s", platform, tc.missing, tc.fda, b.String())
			}
		}
	}
}

// Observation only: PATH and HOME are empty temp dirs, and HOME stays empty.
func TestSetupJSONCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	var err error
	stdout, _ := captureStdStreams(t, func() { err = runSetupJSON() })
	if err != nil {
		t.Fatal(err)
	}
	var got setupJSONReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Platform != runtime.GOOS || got.ReadinessScope != setupReadinessScope(runtime.GOOS) || got.Ready != (got.MissingRequired == 0 && got.FullDiskAccess) {
		t.Errorf("unexpected setup JSON: %s", stdout)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Errorf("setup --json wrote to HOME: %v %v", entries, err)
	}
}

// Success is claimed only when both checks pass, and never as "ready".
func TestSetupSummary(t *testing.T) {
	const passed = "Setup checks passed"
	for _, tc := range []struct {
		missing int
		folder  bool
		want    string
	}{
		{0, true, passed},
		{1, true, "1 required dependency(ies) still missing"},
		{0, false, "could not read a protected folder"},
	} {
		out, errout := captureStdStreams(t, func() { printSetupSummary(tc.missing, tc.folder) })
		got := out + errout
		ok := tc.missing == 0 && tc.folder
		if !strings.Contains(got, tc.want) || strings.Contains(got, passed) != ok || strings.Contains(got, "Pantheon is ready") {
			t.Errorf("missing=%d folder=%t: %q", tc.missing, tc.folder, got)
		}
	}
}
