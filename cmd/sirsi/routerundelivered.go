package main

import (
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// warnUndelivered prints, once per process and to STDERR only, held writes the
// relay reported as refused (never inside --json or other stdout output). When
// stderr is a real file it must be a terminal: wake loops and daemons that run
// these commands with a pipe or file stay quiet, and their output stays parseable.
func warnUndelivered(cmd *cobra.Command) {
	ns := routerstore.TakeUndeliveredNotices()
	if len(ns) == 0 {
		return
	}
	w := cmd.ErrOrStderr()
	if f, ok := w.(*os.File); ok {
		if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
			return
		}
	}
	_, _ = io.WriteString(w, routerstore.FormatUndelivered(ns))
}
