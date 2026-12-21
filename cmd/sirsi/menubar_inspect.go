package main

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
	"github.com/spf13/cobra"
)

var menubarInspectCmd = newMenubarInspectCmd(setup.ObserveMenubarLifecycle, func() bool { return JsonOutput })

func newMenubarInspectCmd(observe func() (setup.MenubarLifecycleState, error), jsonMode func() bool) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect",
		Short: "Inspect the local menubar launch agents without changing them",
		Long:  "Reads the current user's launchd state, disabled overrides, plist presence and quarantine marker. Observations are not atomic and do not establish UI responsiveness.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMenubarInspection(cmd.OutOrStdout(), observe, jsonMode())
		},
	}
}

func init() { menubarCmd.AddCommand(menubarInspectCmd) }

func runMenubarInspection(w io.Writer, observe func() (setup.MenubarLifecycleState, error), asJSON bool) error {
	started := time.Now().UTC()
	state, err := observe()
	finished := time.Now().UTC()
	if err != nil {
		return fmt.Errorf("inspect menubar: %w", err)
	}
	return writeMenubarInspection(w, state, started, finished, asJSON)
}

func writeMenubarInspection(w io.Writer, state setup.MenubarLifecycleState, started, finished time.Time, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(struct {
			Schema       string                      `json:"schema"`
			Atomic       bool                        `json:"atomic"`
			ObservedFrom string                      `json:"observed_from_utc"`
			ObservedTo   string                      `json:"observed_until_utc"`
			State        setup.MenubarLifecycleState `json:"state"`
		}{"sirsi.menubar.observation.v1", false, started.Format(time.RFC3339Nano), finished.Format(time.RFC3339Nano), state})
	}
	_, err := fmt.Fprintf(w, "Menubar observation (non-atomic; UI responsiveness not tested)\nQuarantined: %t\nCurrent agent: %s; disabled override: %s; plist present: %t\nLegacy agent: %s; disabled override: %s; plist present: %t\n", state.Quarantined, state.Canonical.Loaded, state.Canonical.Disabled, state.Canonical.PlistPresent, state.Legacy.Loaded, state.Legacy.Disabled, state.Legacy.PlistPresent)
	return err
}
