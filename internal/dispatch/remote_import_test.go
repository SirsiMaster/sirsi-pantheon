package dispatch

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// Synthetic local HTTP and filesystem only: no production router or sessions.
func TestRemoteMigrationReportsReplayAndConflict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture", RuleOfRa: "off"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := routerstore.NewRemoteStore(server.URL, "fixture")
	t.Cleanup(func() { _ = client.Close() })
	root := filepath.Join(t.TempDir(), "idea-router")
	if err := work.EnsureRoot(root); err != nil {
		t.Fatal(err)
	}
	id, err := work.SendTyped(root, "a", "b", "legacy fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if err := work.SetBlockedBy(root, id, "unresolved-source-dependency"); err != nil {
		t.Fatal(err)
	}
	f := New(root, client)
	if _, err := f.Migrate(); err == nil {
		t.Fatal("remote migration without a retained batch ID must refuse")
	}
	if _, err := backend.Get(id); err == nil {
		t.Fatal("unidentified migration wrote an item")
	}
	snapshot, err := f.PrepareMigration()
	if err != nil {
		t.Fatal(err)
	}
	authority, err := client.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RetainImportBatch(os.Getenv("HOME"), "11111111111111111111111111111111", authority, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := work.SendTyped(root, "a", "b", "later file", "review", "changed source"); err != nil {
		t.Fatal(err)
	}
	var retainedAuthority string
	retainedAuthority, snapshot, err = LoadImportBatch(os.Getenv("HOME"), "11111111111111111111111111111111")
	if err != nil || retainedAuthority != authority || len(snapshot) != 1 || snapshot[0].ID != id {
		t.Fatalf("retained source snapshot changed: %+v err=%v", snapshot, err)
	}
	first, err := f.MigrateWithBatch("11111111111111111111111111111111", authority, snapshot)
	if err != nil || first.Inserted != 1 || first.CountOut() != 1 || len(first.Errors) != 0 {
		t.Fatalf("first migration=%+v err=%v", first, err)
	}
	imported, err := backend.Get(id)
	if err != nil || imported.BlockedBy != "unresolved-source-dependency" {
		t.Fatalf("import lost source dependency: item=%+v err=%v", imported, err)
	}
	page, err := client.ImportReceiptPage("11111111111111111111111111111111", 0, 10)
	if err != nil || page.Receipt.State != "complete" || len(page.Items) != 1 || page.Items[0].ItemID != id {
		t.Fatalf("migration receipt=%+v err=%v", page, err)
	}
	replay, err := f.MigrateWithBatch("22222222222222222222222222222222", authority, snapshot)
	if err != nil || replay.Unchanged != 1 || replay.Updated != 0 || replay.CountOut() != 1 || len(replay.Errors) != 0 {
		t.Fatalf("identical replay=%+v err=%v", replay, err)
	}
	if err := backend.AckItem(id); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(id, "authoritative result"); err != nil {
		t.Fatal(err)
	}
	conflict, err := f.MigrateWithBatch("33333333333333333333333333333333", authority, snapshot)
	if err != nil || conflict.CountOut() != 0 || len(conflict.Errors) == 0 {
		t.Fatalf("stale migration must report conflict: %+v err=%v", conflict, err)
	}
	got, err := backend.Get(id)
	if err != nil || got.Status != "closed" || got.Result != "authoritative result" || got.AckedAt == "" {
		t.Fatalf("store state not preserved: %+v err=%v", got, err)
	}
}

func TestMigrationRefusesUnreadableOrMalformedSource(t *testing.T) {
	for _, kind := range []string{"malformed", "unreadable", "malformed-dependency", "malformed-dependency-colon", "duplicate-dependency", "unterminated-quote", "missing-routing"} {
		t.Run(kind, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "router")
			if err := work.EnsureRoot(root); err != nil {
				t.Fatal(err)
			}
			id, err := work.SendTyped(root, "a", "b", "valid", "review", "body")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "items", "bad.md")
			switch kind {
			case "malformed":
				err = os.WriteFile(path, []byte("no frontmatter"), 0600)
			case "unreadable":
				err = os.Symlink(filepath.Join(root, "missing"), path)
			case "malformed-dependency":
				err = os.WriteFile(path, []byte("---\nfrom: a\nto: b\nstatus: open\nblocked_by dependency-id\n---\n"), 0600)
			case "malformed-dependency-colon":
				err = os.WriteFile(path, []byte("---\nfrom: a\nto: b\nstatus: open\nblocked_by dependency-id: x\n---\n"), 0600)
			case "duplicate-dependency":
				err = os.WriteFile(path, []byte("---\nfrom: a\nto: b\nstatus: open\nblocked_by: first\nblocked_by: second\n---\n"), 0600)
			case "unterminated-quote":
				err = os.WriteFile(path, []byte("---\nfrom: a\nto: b\nstatus: open\nblocked_by: \"dependency-id\n---\n"), 0600)
			case "missing-routing":
				err = os.WriteFile(path, []byte("---\nstatus: open\n---\n"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			f := New(root, store)
			if _, err := f.Migrate(); err == nil {
				t.Fatal("migration silently skipped a source item")
			}
			if _, err := store.Get(id); err == nil {
				t.Fatal("migration wrote valid items before detecting bad source")
			}
		})
	}
}
