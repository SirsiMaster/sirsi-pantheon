package dispatch

import (
	"net/http/httptest"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// Reported 2026-12-12 (claude-apollo-m5-rail): closing item B made closed item A
// read open again. Close A, close B, through a remote client, in store-only
// (cutover) mode: every closed item must stay closed on the backend and out of
// the recipient's inbox.
func TestRemoteCloseOfSecondItemDoesNotReopenFirst(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	f := testFacade(t)
	h, err := routerstore.Handler(f.store, routerstore.ServerOptions{Token: "test", RuleOfRa: "off"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	rs := routerstore.NewRemoteStore(srv.URL, "test")
	client := New(f.root, rs)

	var ids []string
	for _, title := range []string{"one", "two", "three"} {
		id, err := client.Send("a", "b", title, "review", "x")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id.ID)
	}
	for i, id := range ids {
		if err := client.AckItem("b", id); err != nil {
			t.Fatal(err)
		}
		if err := client.CloseItem("b", id, "done "+id); err != nil {
			t.Fatal(err)
		}
		for j, other := range ids {
			row, err := f.store.Get(other)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{true: "closed", false: "open"}[j <= i]; row.Status != want {
				t.Fatalf("after closing %s, %s is %q on the backend, want %q", id, other, row.Status, want)
			}
		}
	}
	rows, err := client.Inbox("b")
	if err != nil || len(rows) != 0 {
		t.Fatalf("inbox after closing everything: %v %v", rows, err)
	}
}
