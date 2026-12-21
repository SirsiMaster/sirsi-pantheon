package main

import (
	"bytes"
	"encoding/json"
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
			scope := "required dependencies and Full Disk Access"
			if platform != "darwin" {
				scope = "required dependencies (Full Disk Access not applicable)"
			}
			if got.Ready != tc.ready || got.ReadinessScope != scope {
				t.Errorf("platform=%s missing=%d FDA=%t: %s", platform, tc.missing, tc.fda, b.String())
			}
		}
	}
}

func TestSetupJSONCommand(t *testing.T) {
	old := setupJSON
	flag := setupCmd.Flags().Lookup("json")
	oldChanged := flag.Changed
	if err := setupCmd.Flags().Set("json", "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setupJSON = old; flag.Changed = oldChanged })
	var err error
	stdout, _ := captureStdStreams(t, func() { err = setupCmd.RunE(setupCmd, nil) })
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
}

func TestSetupSummary(t *testing.T) {
	for _, tc := range []struct {
		missing int
		fda     bool
		want    string
		absent  string
	}{
		{0, true, "Required dependencies and Full Disk Access are ready", "Pantheon is ready"},
		{1, true, "required dependency(ies) still missing", "are ready"},
		{0, false, "Full Disk Access not yet granted", "are ready"},
	} {
		out, errout := captureStdStreams(t, func() { printSetupSummary(tc.missing, tc.fda) })
		combined := out + errout
		if !strings.Contains(combined, tc.want) || strings.Contains(combined, tc.absent) {
			t.Errorf("missing=%d fda=%t: %q", tc.missing, tc.fda, combined)
		}
	}
}
