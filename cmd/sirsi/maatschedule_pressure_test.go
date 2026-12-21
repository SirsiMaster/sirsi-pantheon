package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// The actual handler calls os.Exit on refusal, so run it in a child. The
// scheduler's pressure injection produces the real (true, nil, nil) result.
func TestShouldDeferPressureExit(t *testing.T) {
	if mode := os.Getenv("SIRSI_TEST_DEFER_PRESSURE"); mode != "" {
		schedule.SetPressureFn(func() (guard.PressureLevel, string) {
			return guard.PressureWarn, "fixture"
		})
		maatLedger = func() (*schedule.Ledger, error) { return schedule.NewLedger(nil), nil }
		maatJSON = mode == "json"
		if err := maatShouldDeferCmd.RunE(maatShouldDeferCmd, []string{"m5"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, tc := range []struct{ mode, want string }{
		{"text", "local memory pressure"},
		{"json", `"current": null`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestShouldDeferPressureExit$")
			// TestMain's existing helper shortcut avoids rebuilding the CLI under
			// its isolated runtime HOME in this child.
			cmd.Env = append(os.Environ(), "MAAT_SUBMIT_HELPER=1", "SIRSI_TEST_DEFER_PRESSURE="+tc.mode)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != admissionRefusedExit {
				t.Fatalf("want exit %d, got %v; output: %s", admissionRefusedExit, err, out)
			}
			if !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "panic:") {
				t.Fatalf("unexpected %s output: %s", tc.mode, out)
			}
			if tc.mode == "json" {
				var result struct {
					Defer   bool                  `json:"defer"`
					Current *schedule.Reservation `json:"current"`
				}
				if err := json.Unmarshal(out, &result); err != nil || !result.Defer || result.Current != nil {
					t.Fatalf("pressure JSON must report defer=true and current=null: %+v, %v; output: %s", result, err, out)
				}
			}
		})
	}
}
