package maat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// cancelAfterChecks simulates cancellation between directory batches without
// relying on filesystem speed or scheduler timing.
type cancelAfterChecks struct{ remaining int }

func (*cancelAfterChecks) Deadline() (time.Time, bool) { return time.Time{}, false }
func (*cancelAfterChecks) Done() <-chan struct{}       { return nil }
func (c *cancelAfterChecks) Err() error {
	c.remaining--
	if c.remaining <= 0 {
		return context.Canceled
	}
	return nil
}

func TestVerifyWriteJournalContext(t *testing.T) {
	store, err := OpenStore(privateMemoryStoreRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for i := 0; i < 3; i++ {
		if _, err := store.PutEvidence([]byte(fmt.Sprintf("evidence-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	want, err := store.verifyWriteJournal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.verifyWriteJournalAllowContext(context.Background(), "")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("journal changed under context path: got=%v want=%v err=%v", got, want, err)
	}
	got, err = store.verifyWriteJournalAllowContext(&cancelAfterChecks{remaining: 6}, "")
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled verification must not return partial journal: got=%v err=%v", got, err)
	}
	if _, err := store.PutEvidence([]byte("writer-after-cancel")); err != nil {
		t.Fatalf("writer after canceled verification: %v", err)
	}
}

func TestReadHistoricalReceiptContextPreservesCustodyAndReleasesLock(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	reader, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	writer, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	receipt, err := reader.Preflight(testScope())
	if err != nil {
		t.Fatal(err)
	}
	retained, err := reader.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	digest := retained.Reference().ReceiptSHA256
	if err := reader.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	got, err := reader.readPreflightReceiptLockedContext(context.Background(), digest)
	reader.unlock()
	gotDigest, digestErr := got.Digest()
	if err != nil || digestErr != nil || gotDigest != digest {
		t.Fatalf("verified receipt differs: got=%+v err=%v", got, err)
	}
	if err := reader.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	_, err = reader.readPreflightReceiptLockedContext(&cancelAfterChecks{remaining: 6}, digest)
	reader.unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation while verifying journal, got %v", err)
	}
	if _, err := writer.PutEvidence([]byte("independent-writer-after-cancellation")); err != nil {
		t.Fatalf("independent writer after lock release: %v", err)
	}
}
func (*cancelAfterChecks) Value(any) any { return nil }

func TestReadDirectoryNamesContext(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 260; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("item-%03d", 259-i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })

	names, err := readDirectoryNamesContext(context.Background(), fd)
	if err != nil || len(names) != 260 || !sort.StringsAreSorted(names) {
		t.Fatalf("complete listing: count=%d sorted=%v err=%v", len(names), sort.StringsAreSorted(names), err)
	}
	if got, err := readDirectoryNamesContext(&cancelAfterChecks{remaining: 3}, fd); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled listing must not return partial names: got=%v err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := readDirectoryNamesContext(ctx, fd); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("already-canceled listing: got=%v err=%v", got, err)
	}
}
