package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/spf13/cobra"
)

var stacklabStoreCmd = &cobra.Command{
	Use:   "store",
	Short: "What is in this Mac's Stack Lab: models, hub, copies in flight, engines",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		s := apollo.ReadStackLabStore(home)
		w := cmd.OutOrStdout()
		if JsonOutput {
			return json.NewEncoder(w).Encode(s)
		}
		fmt.Fprintln(w, s.Headline)
		if s.Advice != "" {
			fmt.Fprintln(w, "What to do: "+s.Advice)
		}
		for _, m := range s.Models {
			tag := ""
			if m.ApolloDefault {
				tag = " · Apollo's default"
			}
			fmt.Fprintf(w, "Model: %s, %s, %.1f GB%s\n", m.Name, m.Variant, float64(m.SizeBytes)/1e9, tag)
		}
		fmt.Fprintln(w, "Hub: "+s.Hub.Detail)
		if len(s.MovingNow) == 0 {
			fmt.Fprintln(w, "Copying now: nothing")
		}
		for _, c := range s.MovingNow {
			fmt.Fprintf(w, "Copying now: %s (%s)\n", c.Model, c.State)
		}
		for _, e := range s.Engines {
			fmt.Fprintf(w, "Engine: %s. %s\n", e.Name, e.Description)
		}
		return nil
	},
}

func init() { stacklabCmd.AddCommand(stacklabStoreCmd) }
