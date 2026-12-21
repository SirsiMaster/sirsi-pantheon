package maat

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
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

func BenchmarkJournalVerificationSyntheticHistory(b *testing.B) {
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
	for i := 0; i < 1024; i++ {
		if _, err := store.PutEvidence([]byte(fmt.Sprintf("synthetic-%d", i))); err != nil {
			b.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"collect", func() error { _, err := store.verifyWriteJournal(); return err }},
		{"stream", func() error { return store.verifyWriteJournalStreamContext(context.Background()) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := store.lock(unix.LOCK_SH); err != nil {
					b.Fatal(err)
				}
				err := tc.run()
				store.unlock()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
