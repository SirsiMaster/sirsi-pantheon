package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/spf13/cobra"
)

var receiptThreadID, receiptDirectory string

var threadPublishReceiptCmd = &cobra.Command{
	Use:   "publish-receipt",
	Short: "Publish and acknowledge one retained retirement receipt",
	Long:  "Publishes one retained receipt to an existing private directory, then acknowledges it. Repeating the same operation verifies the existing publication. An uncertain response remains an error; retry the same thread and directory.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if receiptThreadID == "" || receiptDirectory == "" {
			return errors.New("--thread and --directory are required")
		}
		repo, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no idea-router found: %w", err)
		}
		if err = router.PublishRetiredThreadReceipt(filepath.Join(repo, ".agents", "idea-router"), receiptThreadID, receiptDirectory); err != nil {
			return err
		}
		if JsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"thread_id": receiptThreadID, "published": true, "acknowledged": true})
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Published and acknowledged receipt for %s.\n", receiptThreadID)
		return err
	},
}

func init() {
	threadPublishReceiptCmd.Flags().StringVar(&receiptThreadID, "thread", "", "Thread ID with a retained retirement receipt")
	threadPublishReceiptCmd.Flags().StringVar(&receiptDirectory, "directory", "", "Existing private directory for durable receipt files")
	threadCmd.AddCommand(threadPublishReceiptCmd)
}
