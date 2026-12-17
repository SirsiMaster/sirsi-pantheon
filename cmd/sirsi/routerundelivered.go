package main

import (
	"context"
	"io"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// undeliveredNoticeEnv set to 0 silences the warning for machine callers that
// parse a router command's combined output.
const undeliveredNoticeEnv = "SIRSI_UNDELIVERED_NOTICE"

// warnUndelivered prints, once per process and to STDERR only, held writes the
// relay reported as refused (never inside --json or other stdout output). It
// prints whether or not stderr is a terminal: lanes are agents whose shell tools
// capture stderr through a pipe, and a terminal-only check would hide it from
// them. Programs that parse stderr set SIRSI_UNDELIVERED_NOTICE=0.
func warnUndelivered(cmd *cobra.Command) {
	ns := routerstore.TakeUndeliveredNotices()
	if len(ns) == 0 || os.Getenv(undeliveredNoticeEnv) == "0" {
		return
	}
	_, _ = io.WriteString(cmd.ErrOrStderr(), routerstore.FormatUndelivered(ns))
}

// newQuietPullCmd builds `sirsi router pull <agent>` for the wake paths that
// parse its combined output: the child keeps the inherited env plus the opt-out.
func newQuietPullCmd(ctx context.Context, self, agent string) *exec.Cmd {
	c := exec.CommandContext(ctx, self, "router", "pull", agent)
	c.Env = append(os.Environ(), undeliveredNoticeEnv+"=0")
	return c
}
