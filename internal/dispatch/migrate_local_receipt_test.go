//go:build !windows

package dispatch

import (
	"errors"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func TestLocalReceiptedMigrationRetainsExactSnapshot(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	f := testFacade(t)
	id, err := work.SendTyped(f.root, "a", "b", "fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	rep, err := f.MigrateWithLocalReceipt(home)
	if err != nil || rep.BatchID == "" || rep.FilesSeen != 1 || rep.Inserted != 1 {
		t.Fatalf("migration: %+v %v", rep, err)
	}
	authority, items, err := LoadAtomicLegacyBatch(home, rep.BatchID)
	if err != nil || authority == "" || len(items) != 1 || items[0].ID != id || items[0].Instructions != "body" {
		t.Fatalf("retained: %+v %v", items, err)
	}
	if _, err := f.Store().Get(id); err != nil {
		t.Fatalf("imported item: %v", err)
	}
	if _, err := f.MigrateWithLocalReceipt(home); !errors.Is(err, routerstore.ErrLegacyAttemptActive) {
		t.Fatalf("unacknowledged repeat: %v", err)
	}
}
