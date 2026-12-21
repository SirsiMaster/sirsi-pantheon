package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

// `sirsi menubar quarantine` / `unquarantine` — the sanctioned way to set or
// clear liveness.MenubarQuarantineMarkerPath. Mirrors `sirsi gemma
// quarantine`: plist presence alone cannot tell liveness-watch "the owner
// took this offline on purpose" (a `launchctl bootout` leaves the exact
// plist in place), so an explicit marker is the only durable signal.
var menubarCmd = &cobra.Command{
	Use:   "menubar",
	Short: "Control the SwiftUI menubar surface",
}

var menubarQuarantineCmd = &cobra.Command{
	Use:   "quarantine",
	Short: "Record menubar quarantine and request a best-effort stop",
	Long: `Writes the quarantine marker and requests a best-effort stop of the old
menubar process. The stop is not verified and launchd may restart a job.
Liveness-watch checks the marker before alerting on a down menubar. Without it, "the
menubar isn't running" has always meant "relaunch it" — there was no way to
say "I stopped this on purpose."

  sirsi menubar quarantine
  sirsi menubar unquarantine`,
	RunE: runMenubarQuarantine,
}

var menubarUnquarantineCmd = &cobra.Command{
	Use:   "unquarantine",
	Short: "Clear the quarantine marker so liveness-watch resumes alerting on a down menubar",
	RunE:  runMenubarUnquarantine,
}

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

func init() {
	menubarCmd.AddCommand(menubarQuarantineCmd, menubarUnquarantineCmd, menubarInspectCmd)
	rootCmd.AddCommand(menubarCmd)
}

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

func runMenubarQuarantine(cmd *cobra.Command, _ []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("menubar quarantine: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = quarantineMenubar(ctx, home, func() error {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		return exec.CommandContext(stopCtx, "/usr/bin/pkill", "-f", "Sirsi Menubar.app/Contents/MacOS/SirsiMenubar").Run()
	})
	if err != nil {
		return fmt.Errorf("menubar quarantine: %w", err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Menubar quarantine recorded; process stop is not verified. Liveness alerts resume after `sirsi menubar unquarantine`.")
	return nil
}

func quarantineMenubar(ctx context.Context, home string, stop func() error) error {
	if stop == nil {
		return fmt.Errorf("menubar stop operation unavailable")
	}
	return liveness.WithMenubarLifecycleLockDir(ctx, home, func(lock *liveness.MenubarLifecycleLock) error {
		return quarantineMenubarLocked(lock, stop)
	})
}

func quarantineMenubarLocked(lock *liveness.MenubarLifecycleLock, stop func() error) error {
	return quarantineMenubarLockedWithPublisher(lock, stop, publishMenubarQuarantineMarker)
}

func quarantineMenubarLockedWithPublisher(lock *liveness.MenubarLifecycleLock, stop func() error, publish func(*liveness.MenubarLifecycleLock, []byte) error) error {
	if err := publish(lock, []byte(time.Now().UTC().Format(time.RFC3339)+"\n")); err != nil {
		return err
	}
	if err := checkMenubarQuarantineMarker(lock); err != nil {
		return fmt.Errorf("quarantine marker outcome unknown; stop not requested, inspect before retrying: %w", err)
	}
	if err := lock.Validate(); err != nil {
		return fmt.Errorf("quarantine marker outcome unknown; stop not requested, inspect before retrying: %w", err)
	}
	// The marker remains even if the old best-effort stop cannot be verified.
	_ = stop()
	return nil
}

func runMenubarUnquarantine(cmd *cobra.Command, _ []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("menubar unquarantine: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := liveness.WithMenubarLifecycleLockDir(ctx, home, func(lock *liveness.MenubarLifecycleLock) error {
		return removeMenubarQuarantineMarker(lock)
	}); err != nil {
		return fmt.Errorf("menubar unquarantine: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Quarantine cleared. liveness-watch will alert on its next tick if the menubar is down.\n")
	return nil
}
