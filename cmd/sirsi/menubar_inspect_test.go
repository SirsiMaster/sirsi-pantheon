package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
	"github.com/spf13/cobra"
)

func TestMenubarInspectionOutputDoesNotClaimAtomicOrResponsive(t *testing.T) {
	state := setup.MenubarLifecycleState{
		Canonical:   setup.MenubarLaunchState{Loaded: "absent", Disabled: "unset"},
		Legacy:      setup.MenubarLaunchState{Loaded: "stopped", Disabled: "true", PlistPresent: true},
		Quarantined: true,
	}
	var out bytes.Buffer
	started := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
	finished := started.Add(time.Second)
	if err := writeMenubarInspection(&out, state, started, finished, true); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Schema string                      `json:"schema"`
		Atomic bool                        `json:"atomic"`
		From   string                      `json:"observed_from_utc"`
		To     string                      `json:"observed_until_utc"`
		State  setup.MenubarLifecycleState `json:"state"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Schema != "sirsi.menubar.observation.v1" || report.Atomic || report.From != "2026-12-20T01:02:03Z" || report.To != "2026-12-20T01:02:04Z" || !report.State.Quarantined || report.State.Legacy.Loaded != "stopped" || report.State.Legacy.Disabled != "true" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if strings.Contains(out.String(), "last_exit_status") {
		t.Fatalf("unknown exit status was emitted: %s", out.String())
	}
	out.Reset()
	zero := int64(0)
	state.Canonical.LastExitStatus = &zero
	if err := writeMenubarInspection(&out, state, started, finished, true); err != nil || !strings.Contains(out.String(), `"last_exit_status":0`) {
		t.Fatalf("known zero exit status missing: %s %v", out.String(), err)
	}
	out.Reset()
	if err := writeMenubarInspection(&out, state, started, finished, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "non-atomic") || !strings.Contains(out.String(), "UI responsiveness not tested") || !strings.Contains(out.String(), "Legacy agent: stopped") {
		t.Fatalf("unexpected text: %q", out.String())
	}
}

func TestMenubarInspectionFailureDoesNotEmitObservation(t *testing.T) {
	var out bytes.Buffer
	err := runMenubarInspection(&out, func() (setup.MenubarLifecycleState, error) {
		return setup.MenubarLifecycleState{}, errors.New("observation unavailable")
	}, true)
	if err == nil || out.Len() != 0 {
		t.Fatalf("failure = %v, output = %q", err, out.String())
	}
	if err := menubarInspectCmd.Args(menubarInspectCmd, []string{"unexpected"}); err == nil {
		t.Fatal("unexpected positional argument accepted")
	}
}

func TestMenubarInspectCommandJSONAndFailure(t *testing.T) {
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%t", failing), func(t *testing.T) {
			calls := 0
			jsonMode := false
			cmd := newMenubarInspectCmd(func() (setup.MenubarLifecycleState, error) {
				calls++
				if failing {
					return setup.MenubarLifecycleState{}, errors.New("fixture unavailable")
				}
				return setup.MenubarLifecycleState{Canonical: setup.MenubarLaunchState{Loaded: "absent", Disabled: "unset"}}, nil
			}, func() bool { return jsonMode })
			cmd.Flags().BoolVar(&jsonMode, "json", false, "fixture JSON")
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"--json"})
			err := cmd.Execute()
			if calls != 1 || (err != nil) != failing {
				t.Fatalf("calls = %d, error = %v", calls, err)
			}
			if failing && out.Len() != 0 {
				t.Fatalf("failure emitted output: %q", out.String())
			}
			if !failing && !strings.Contains(out.String(), `"schema":"sirsi.menubar.observation.v1"`) {
				t.Fatalf("missing JSON observation: %q", out.String())
			}
		})
	}
	t.Run("unexpected argument", func(t *testing.T) {
		calls := 0
		cmd := newMenubarInspectCmd(func() (setup.MenubarLifecycleState, error) {
			calls++
			return setup.MenubarLifecycleState{}, nil
		}, func() bool { return true })
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"unexpected"})
		if err := cmd.Execute(); err == nil || calls != 0 || out.Len() != 0 {
			t.Fatalf("argument error = %v, calls = %d, output = %q", err, calls, out.String())
		}
	})
}

func TestMenubarInspectInheritsRootJSONFlag(t *testing.T) {
	jsonMode, calls := false, 0
	root := &cobra.Command{Use: "sirsi", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().BoolVar(&jsonMode, "json", false, "fixture JSON")
	group := &cobra.Command{Use: "menubar"}
	group.AddCommand(newMenubarInspectCmd(func() (setup.MenubarLifecycleState, error) {
		calls++
		return setup.MenubarLifecycleState{Canonical: setup.MenubarLaunchState{Loaded: "absent", Disabled: "unset"}}, nil
	}, func() bool { return jsonMode }))
	root.AddCommand(group)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"menubar", "inspect", "--json"})
	if err := root.Execute(); err != nil || calls != 1 || !strings.Contains(out.String(), `"schema":"sirsi.menubar.observation.v1"`) {
		t.Fatalf("error = %v, calls = %d, output = %q", err, calls, out.String())
	}
}
