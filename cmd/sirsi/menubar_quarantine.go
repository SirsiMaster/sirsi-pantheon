package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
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
	Short: "Stop the menubar and tell liveness-watch to stand down",
	Long: `Writes the quarantine marker, then stops the menu bar app. The app
leaves at once when it sees the marker, and liveness-watch checks it BEFORE
alerting on a down menubar. Without this, "the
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

func init() {
	menubarCmd.AddCommand(menubarQuarantineCmd, menubarUnquarantineCmd)
	rootCmd.AddCommand(menubarCmd)
}

func runMenubarQuarantine(cmd *cobra.Command, _ []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("menubar quarantine: %w", err)
	}
	return quarantineMenubar(cmd.OutOrStdout(), home, exitStatus, time.Sleep)
}

// exitStatus returns a command's exit status, or an error when it did not run.
func exitStatus(name string, args ...string) (int, error) {
	err := exec.Command(name, args...).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// quarantineMenubar writes the marker before stopping anything: a relaunch
// that follows the stop must already find it.
func quarantineMenubar(out io.Writer, home string, run func(string, ...string) (int, error), sleep func(time.Duration)) error {
	path := liveness.MenubarQuarantineMarkerPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("menubar quarantine: %w", err)
	}
	if err := os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return fmt.Errorf("menubar quarantine: %w", err)
	}
	running := func() (bool, error) {
		code, err := run("pgrep", "-f", liveness.MenubarProcessPattern)
		if err == nil && code != 0 && code != 1 {
			err = fmt.Errorf("pgrep exited %d", code)
		}
		return err == nil && code == 0, err
	}
	up, err := running()
	if err != nil {
		return fmt.Errorf("menubar quarantine: marker written, but could not tell whether the menu bar app is running: %w", err)
	}
	if !up {
		fmt.Fprintln(out, "Menubar quarantined. It was not running.")
		return nil
	}
	// The result is judged by what is still running, not by pkill's status.
	_, _ = run("pkill", "-f", liveness.MenubarProcessPattern)
	// A relaunched copy sees the marker and leaves by itself; give it time.
	for range 20 {
		if up, err = running(); err == nil && !up {
			fmt.Fprintln(out, "Menubar quarantined and stopped.")
			return nil
		}
		sleep(500 * time.Millisecond)
	}
	return errors.New("menubar quarantine: marker written, but could not stop the menu bar app; quit it from its menu")
}

func runMenubarUnquarantine(cmd *cobra.Command, _ []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("menubar unquarantine: %w", err)
	}
	path := liveness.MenubarQuarantineMarkerPath(home)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("menubar unquarantine: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Quarantine cleared. This did not start the menu bar app: open Pantheon, or let it start at your next login.\n")
	return nil
}
