package dispatch

import (
	"net/http/httptest"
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
	f := New(root, client)
	first, err := f.Migrate()
	if err != nil || first.Inserted != 1 || first.CountOut() != 1 || len(first.Errors) != 0 {
		t.Fatalf("first migration=%+v err=%v", first, err)
	}
	replay, err := f.Migrate()
	if err != nil || replay.Unchanged != 1 || replay.Updated != 0 || replay.CountOut() != 1 || len(replay.Errors) != 0 {
		t.Fatalf("identical replay=%+v err=%v", replay, err)
	}
	if err := backend.AckItem(id); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(id, "authoritative result"); err != nil {
		t.Fatal(err)
	}
	conflict, err := f.Migrate()
	if err != nil || conflict.CountOut() != 0 || len(conflict.Errors) == 0 {
		t.Fatalf("stale migration must report conflict: %+v err=%v", conflict, err)
	}
	got, err := backend.Get(id)
	if err != nil || got.Status != "closed" || got.Result != "authoritative result" || got.AckedAt == "" {
		t.Fatalf("store state not preserved: %+v err=%v", got, err)
	}
}
