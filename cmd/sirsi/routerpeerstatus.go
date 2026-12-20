package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

var routerPeerStatusCmd = &cobra.Command{
	Use:   "peer-status",
	Short: "Show which Mac this one is, each peer's last relay beacon, and whether this Mac would repair it (read-only)",
	Long: `Uses the same machine registry, Mac recognition and supervisor-row loader as the resident
peer-relay-heal duty, and shows its last recorded pass. Changes nothing and runs no ssh.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := findRouterRoot()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 40*time.Second)
		defer cancel()
		now := time.Now()
		st, err := router.CollectPeerStatus(ctx, root, now)
		if err != nil {
			return err
		}
		if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(st)
		}
		fmt.Printf("this Mac: host %q, hw.model %s, recognized as %q (%s)\n", st.ThisHost, st.HwModel, st.Self, st.SelfWhy)
		if st.RegistryNote != "" {
			fmt.Println("registry:", st.RegistryNote)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "MACHINE\tROW HOST\tLAST BEACON (its clock)\tAGE\tRECOGNIZED BY\tWOULD THIS MAC ACT")
		for _, m := range st.Macs {
			host, last, age := "-", "-", "-"
			if r := m.Row; r != nil {
				host, last, age = r.Host, r.LastSeen.UTC().Format("15:04:05Z"), now.Sub(r.LastSeen).Round(time.Second).String()
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", m.Machine, host, last, age, m.RecognizedBy, m.WouldAct)
		}
		_ = w.Flush()
		for _, r := range st.Unplaced {
			fmt.Printf("unplaced supervisor row: host %q thread %s last %s (not matched to any registered Mac)\n", r.Host, r.ThreadID, r.LastSeen.UTC().Format("15:04:05Z"))
		}
		return nil
	},
}

func init() { routerCmd.AddCommand(routerPeerStatusCmd) }
