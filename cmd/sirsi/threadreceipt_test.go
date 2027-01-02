package main

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestPublishReceiptRequiresExplicitThreadAndDirectory(t *testing.T) {
	oldThread, oldDir := receiptThreadID, receiptDirectory
	t.Cleanup(func() { receiptThreadID, receiptDirectory = oldThread, oldDir })
	for _, tc := range []struct{ thread, dir string }{{"", ""}, {"id", ""}, {"", "/private"}} {
		receiptThreadID, receiptDirectory = tc.thread, tc.dir
		if err := threadPublishReceiptCmd.RunE(&cobra.Command{}, nil); err == nil {
			t.Fatalf("accepted incomplete scope: %+v", tc)
		}
	}
}
