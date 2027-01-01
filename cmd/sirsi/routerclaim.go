package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

var (
	claimAgent string
	claimRenew string
)

// routerClaimCmd takes the store's fenced item lease from the CLI. pull and show
// are read-only and list every open item, so without this several sessions of one
// agent could all work the same item.
var routerClaimCmd = &cobra.Command{
	Use:   "claim <id>",
	Short: "Lease an item before working it, so no other session is handed it",
	Long: `Take the fenced lease on an open item addressed to you. While it is held the
item leaves 'router pull' and a second claim is refused. Finish it with
'router respond <id> --lease <token>' or 'router close <id> --lease <token>'.

The lease lasts 30 minutes; renew it with 'router claim <id> --renew <token>'.
An expired lease reopens the item and uses up one of its tries.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if claimRenew != "" {
			if err := f.Store().RenewLease(args[0], claimRenew, routerstore.MaxLeaseTTL); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "  Renewed %s\n", args[0])
			return err
		}
		me, reason := resolveCurrentAgent(filepath.Join(repoRoot, ".agents", "idea-router"), claimAgent)
		if me == "" {
			return fmt.Errorf("resolve acting agent: %s", reason)
		}
		if err := f.ValidateAgent("acting agent", me); err != nil {
			return err
		}
		lease, err := f.Store().ClaimItem(me, args[0], routerstore.MaxLeaseTTL)
		if errors.Is(err, routerstore.ErrNoWork) {
			return fmt.Errorf("%s is not claimable by %s (leased by another session, closed, blocked or not yours), so do not work it: %w", args[0], me, err)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "  Claimed %s until %s\n  lease: %s\n", args[0], lease.Expires.Format(time.RFC3339), lease.Token)
		return err
	},
}

func init() {
	routerClaimCmd.Flags().StringVar(&claimAgent, "agent", "", "Acting agent id, which must be the item's recipient (otherwise resolved from the current session)")
	routerClaimCmd.Flags().StringVar(&claimRenew, "renew", "", "Renew the lease with this token instead of claiming")
	routerCmd.AddCommand(routerClaimCmd)
}
