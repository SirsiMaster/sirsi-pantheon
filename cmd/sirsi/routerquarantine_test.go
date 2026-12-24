package main

import (
	"os"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/spf13/cobra"
)

// The --agent flags must never change what the bare command does, and a
// lane-shaped mistake must never stand the whole fabric down.
func TestRouterQuarantineCommandScope(t *testing.T) {
	chdirRegistryFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cmd := routerQuarantineCmd
	run := func(flags map[string]string) error {
		for name, value := range flags {
			if err := cmd.Flags().Set(name, value); err != nil {
				t.Fatal(err)
			}
		}
		defer func() {
			for name := range flags {
				f := cmd.Flags().Lookup(name)
				_ = f.Value.Set("")
				f.Changed = false
			}
		}()
		return cmd.RunE(cmd, nil)
	}
	marker := router.FabricQuarantineMarkerPath(home)
	for _, flags := range []map[string]string{{"reason": "why"}, {"agent": "", "reason": "why"}} {
		if run(flags) == nil {
			t.Errorf("%v was accepted", flags)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%v set the fabric marker", flags)
		}
	}
	if err := run(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("bare quarantine did not set the fabric marker: %v", err)
	}
}

func TestRouterQuarantineCommandsRefuseAPositionalID(t *testing.T) {
	for _, cmd := range []*cobra.Command{routerQuarantineCmd, routerUnquarantineCmd} {
		if cmd.ValidateArgs([]string{"claude-home"}) == nil {
			t.Errorf("%s accepted a positional agent id", cmd.Name())
		}
	}
}
