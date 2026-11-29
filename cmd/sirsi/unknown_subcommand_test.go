package main

import (
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestRejectUnknownSubcommands(t *testing.T) {
	run := func(args ...string) error {
		root := &cobra.Command{Use: "sirsi", SilenceErrors: true, SilenceUsage: true}
		group := &cobra.Command{Use: "stacklab"}
		group.AddCommand(&cobra.Command{Use: "doctor", RunE: func(*cobra.Command, []string) error { return nil }})
		root.AddCommand(group)
		root.SetOut(io.Discard)
		rejectUnknownSubcommands(root)
		root.SetArgs(args)
		return root.Execute()
	}
	if err := run("stacklab", "bogus"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unknown subcommand: err = %v", err)
	}
	for _, args := range [][]string{{"stacklab"}, {"stacklab", "doctor"}} {
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
