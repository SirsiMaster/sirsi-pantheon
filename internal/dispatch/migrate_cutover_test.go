package dispatch

import (
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// A file captured before cutover cannot replace a later store-only closure.
func TestLocalMigrateRefusesAfterCutover(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	f := testFacade(t)
	created, err := f.Send("a", "b", "legacy fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.PrepareMigration()
	if err != nil || len(snapshot) != 1 || snapshot[0].ID != created.ID {
		t.Fatalf("missing stale-file precondition: audit=%q snapshot=%+v err=%v", created.AuditPath, snapshot, err)
	}
	t.Setenv(routercfg.StoreWakeEnv, "1")
	// Another store-only writer need not update this process's legacy file.
	if err := f.Store().AckItem(created.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.Store().CloseItem(created.ID, "done in store"); err != nil {
		t.Fatal(err)
	}
	before, err := f.Store().Get(created.ID)
	if err != nil || before.Status != "closed" || before.AckedAt == "" || before.Result != "done in store" {
		t.Fatalf("invalid precondition: %+v, %v", before, err)
	}
	_, migrateErr := f.Migrate()
	after, err := f.Store().Get(created.ID)
	if err != nil || after.Status != before.Status || after.AckedAt != before.AckedAt || after.Result != before.Result || after.Closed != before.Closed {
		t.Fatalf("closed store row changed: before=%+v after=%+v read=%v migrate=%v", before, after, err, migrateErr)
	}
	if migrateErr == nil || !strings.Contains(migrateErr.Error(), "cutover") {
		t.Fatalf("expected cutover refusal, got %v", migrateErr)
	}
}

func TestLocalMigrateRefusesBeforeReadingSource(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)
	f.root = "\x00invalid-source"
	if _, err := f.Migrate(); err == nil || !strings.Contains(err.Error(), "cutover") {
		t.Fatalf("expected cutover refusal before source read, got %v", err)
	}
}

func TestLocalMigrateStillRefreshesAuthoritativeFilesBeforeCutover(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	f := testFacade(t)
	id, err := work.SendTyped(f.root, "a", "b", "legacy", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := work.Close(f.root, id, "legacy result"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Migrate(); err != nil {
		t.Fatal(err)
	}
	got, err := f.Store().Get(id)
	if err != nil || got.Status != "closed" || got.Result != "legacy result" {
		t.Fatalf("pre-cutover refresh: %+v, %v", got, err)
	}
}
