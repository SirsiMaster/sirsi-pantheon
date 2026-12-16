package routerstore

import "testing"

// This negative control records the present boundary: an old binary uses the
// unrestricted Backfill path and ignores the new authority key. It must not be
// used as evidence that the fence protects deployments containing old writers.
func TestLegacyFenceOldWriterBypassNegativeControl(t *testing.T) {
	store, oldWriter := legacyFencePair(t)
	item := Item{ID: "old-writer-control", From: "a", To: "b", Status: StatusOpen, Instructions: "body"}
	if err := store.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.backfillLegacyGuarded([]Item{item}); err != nil {
		t.Fatal(err)
	}
	if err := store.PromoteLegacyStoreAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := store.AckItem(item.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseItem(item.ID, "store result"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldWriter.Backfill([]Item{item}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusOpen || got.AckedAt != "" || got.Result != "" {
		t.Fatalf("control no longer reproduces old-writer bypass: %+v", got)
	}
}
