package maat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStreamingJournalVerifierParity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, root, digest, key string)
		valid  bool
	}{
		{name: "complete", valid: true},
		{name: "unknown-record", change: func(t *testing.T, root, _, _ string) {
			if err := os.WriteFile(filepath.Join(root, "writes", "unexpected"), []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing-intent", change: func(t *testing.T, root, _, key string) {
			if err := os.Remove(filepath.Join(root, "writes", key+".prepared.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing-commit", change: func(t *testing.T, root, _, key string) {
			if err := os.Remove(filepath.Join(root, "writes", key+".committed.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid-intent", change: func(t *testing.T, root, _, key string) {
			if err := os.WriteFile(filepath.Join(root, "writes", key+".prepared.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid-commit", change: func(t *testing.T, root, _, key string) {
			if err := os.WriteFile(filepath.Join(root, "writes", key+".committed.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "changed-target", change: func(t *testing.T, root, digest, _ string) {
			if err := os.WriteFile(filepath.Join(root, "evidence", digest), []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing-target", change: func(t *testing.T, root, digest, _ string) {
			if err := os.Remove(filepath.Join(root, "evidence", digest)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := privateMemoryStoreRoot(t)
			store, err := OpenStore(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			data := []byte("synthetic evidence")
			digest, err := store.PutEvidence(data)
			if err != nil {
				t.Fatal(err)
			}
			intent, err := newWriteIntent("evidence", digest, data)
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, root, digest, intent.Key)
			}
			if err := store.lock(unix.LOCK_SH); err != nil {
				t.Fatal(err)
			}
			defer store.unlock()
			_, legacyErr := store.verifyWriteJournal()
			streamErr := store.verifyWriteJournalStreamContext(context.Background())
			if (legacyErr == nil) != tc.valid || (streamErr == nil) != tc.valid {
				t.Fatalf("valid=%v legacy=%v streaming=%v", tc.valid, legacyErr, streamErr)
			}
		})
	}
}

func TestStreamingJournalVerifierCancels(t *testing.T) {
	store, err := OpenStore(privateMemoryStoreRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.PutEvidence([]byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	if err := store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer store.unlock()
	if err := store.verifyWriteJournalStreamContext(&cancelAfterChecks{remaining: 5}); !errors.Is(err, context.Canceled) {
		t.Fatalf("streaming verifier did not preserve cancellation: %v", err)
	}
}

// A commit entry can be seen before a noncooperating writer exposes its
// counterpart. Even if the counterpart later appears, the committed-entry
// path must not accept an absent target without checking it.
func TestStreamingCommittedEntryRejectsMissingTarget(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	store, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	data := []byte("synthetic evidence")
	digest, err := store.PutEvidence(data)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := newWriteIntent("evidence", digest, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "evidence", digest)); err != nil {
		t.Fatal(err)
	}
	if err := store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer store.unlock()
	if err := store.verifyWriteJournalStreamEntry(context.Background(), intent.Key+".committed.json"); err == nil {
		t.Fatal("committed entry accepted without checking the missing target")
	}
}
