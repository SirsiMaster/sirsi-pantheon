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

var recoveryAgent, recoveryAfter, recoveryDirectory string
var recoveryLimit int
var threadRecoverReceiptsCmd = &cobra.Command{
	Use:   "recover-receipts",
	Short: "Recover one bounded page of retirement receipts",
	Long:  "Scans at most --limit closed rows for one agent, publishes unacknowledged receipts, and returns a cursor. On error repeat the same cursor. Start a later scan with an empty cursor to include newly inserted earlier IDs.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if recoveryAgent == "" || recoveryDirectory == "" {
			return errors.New("--agent and --directory are required")
		}
		repo, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no idea-router found: %w", err)
		}
		page, runErr := router.RecoverRetirementReceiptPage(filepath.Join(repo, ".agents", "idea-router"), recoveryAgent, recoveryAfter, recoveryDirectory, recoveryLimit)
		// Always expose partial results and the retry cursor, including on failure.
		result := map[string]any{"scanned": page.Scanned, "checked": page.Checked, "next": page.Next}
		if runErr != nil {
			result["error"] = runErr.Error()
		}
		outputErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		return errors.Join(runErr, outputErr)
	},
}

func init() {
	threadRecoverReceiptsCmd.Flags().StringVar(&recoveryAgent, "agent", "", "Agent lane to scan")
	threadRecoverReceiptsCmd.Flags().StringVar(&recoveryAfter, "after", "", "Resume cursor from the previous page")
	threadRecoverReceiptsCmd.Flags().StringVar(&recoveryDirectory, "directory", "", "Existing private receipt publication directory")
	threadRecoverReceiptsCmd.Flags().IntVar(&recoveryLimit, "limit", 32, "Maximum closed rows to scan (1-64)")
	threadCmd.AddCommand(threadRecoverReceiptsCmd)
}
