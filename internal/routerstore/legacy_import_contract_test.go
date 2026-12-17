package routerstore

import "testing"

// Before cutover, a later authoritative file snapshot can close an item that
// was previously imported as open. Use only a synthetic in-memory store.
func TestLegacyBackfillPropagatesFileClose(t *testing.T) {
	s := newTestStore(t)
	item := Item{ID: "synthetic-legacy-message", From: "sender", To: "recipient", Title: "test", Type: "review", Status: "open", Opened: "2026-01-01T00:00:00Z", Instructions: "original"}
	if _, err := s.Backfill([]Item{item}); err != nil {
		t.Fatal(err)
	}
	item.Status, item.Closed, item.Result = "closed", "2026-01-02T00:00:00Z", "legacy result"
	if _, err := s.Backfill([]Item{item}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != item.Status || got.Closed != item.Closed || got.Result != item.Result {
		t.Fatalf("legacy close not imported: got (%q,%q,%q), want (%q,%q,%q)", got.Status, got.Closed, got.Result, item.Status, item.Closed, item.Result)
	}
}
