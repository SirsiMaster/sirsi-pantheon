package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// undeliveredNoticeEnv set to 0 silences the warning for machine callers that
// parse a router command's combined output. It also disables the late re-send
// below: a caller that cannot see the report must not get a hidden send.
const undeliveredNoticeEnv = "SIRSI_UNDELIVERED_NOTICE"

// resendBudget bounds the time a late re-send can add to a command.
const resendBudget = 20 * time.Second

// resendHeldFn re-sends this lane's own saved copies of 401-refused SendGuarded
// notices (internal/routerstore/heldsend.go). It returns the notices still to
// warn about and the lines to print. A seam so tests need no router.
var resendHeldFn = func(ns []routerstore.UndeliveredNotice) ([]routerstore.UndeliveredNotice, []string) {
	found := false
	for _, n := range ns {
		found = found || routerstore.ResendCandidate(n)
	}
	if !found {
		return ns, nil
	}
	st, err := routerstore.Resolve()
	if err != nil {
		return ns, nil
	}
	defer st.Close()
	rs, ok := st.(*routerstore.RemoteStore)
	if !ok {
		return ns, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), resendBudget)
	defer cancel()
	return rs.ResendHeld(ctx, ns)
}

// warnUndelivered prints, once per process and to STDERR only, held writes the
// relay reported as refused (never inside --json or other stdout output). It
// prints whether or not stderr is a terminal: lanes are agents whose shell tools
// capture stderr through a pipe, and a terminal-only check would hide it from
// them. Programs that parse stderr set SIRSI_UNDELIVERED_NOTICE=0.
//
// Before warning it re-sends, once, this lane's own saved copy of a message the
// service refused with 401 (the signature expired while the relay held it). It
// never changes the command's stdout or exit code.
func warnUndelivered(cmd *cobra.Command) {
	ns := routerstore.TakeUndeliveredNotices()
	if len(ns) == 0 || os.Getenv(undeliveredNoticeEnv) == "0" {
		return
	}
	ns, lines := resendHeldFn(ns)
	for _, l := range lines {
		_, _ = io.WriteString(cmd.ErrOrStderr(), "sirsi: "+l+"\n")
	}
	if len(ns) > 0 {
		_, _ = io.WriteString(cmd.ErrOrStderr(), routerstore.FormatUndelivered(ns))
	}
}

// newQuietPullCmd builds `sirsi router pull <agent>` for the wake paths that
// parse its combined output: the child keeps the inherited env plus the opt-out.
func newQuietPullCmd(ctx context.Context, self, agent string) *exec.Cmd {
	c := exec.CommandContext(ctx, self, "router", "pull", agent)
	c.Env = append(os.Environ(), undeliveredNoticeEnv+"=0")
	return c
}
