package maat

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// This benchmark uses synthetic retained evidence only. It measures the
// current read implementation, not any installed store or production SLA.
func BenchmarkHistoricalReceiptReadSyntheticHistory(b *testing.B) {
	for _, count := range []int{64, 256, 1024} {
		b.Run(fmt.Sprintf("evidence-%d", count), func(b *testing.B) {
			root, err := filepath.EvalSymlinks(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			if err := os.Chmod(root, 0o700); err != nil {
				b.Fatal(err)
			}
			store, err := OpenStore(root)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = store.Close() })
			receipt, err := store.Preflight(Scope{Component: "synthetic", Profile: "local", Operation: "benchmark"})
			if err != nil {
				b.Fatal(err)
			}
			retained, err := store.RetainPreflightReceipt(receipt)
			if err != nil {
				b.Fatal(err)
			}
			for i := 0; i < count; i++ {
				if _, err := store.PutEvidence([]byte(fmt.Sprintf("synthetic-%d", i))); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				read, err := store.TryReadPreflightReceipt(retained.Reference().ReceiptSHA256)
				if err != nil || read.ActionAuthorized || read.ReceiptSHA256 != retained.Reference().ReceiptSHA256 {
					b.Fatalf("read: %+v %v", read, err)
				}
			}
		})
	}
}
