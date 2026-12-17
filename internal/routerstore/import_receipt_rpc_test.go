package routerstore

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestReceiptServerRefusesLegacyRawImport(t *testing.T) {
	backend, client := remoteHarness(t)
	item := Item{ID: "legacy-raw-refusal", From: "a", To: "b", Status: "open"}
	session, err := client.ensureSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var report BackfillReport
	// Bypass the new client wrapper to send the old raw wire shape.
	if err := client.do(context.Background(), "Backfill", []any{[]Item{item}}, &session, &report); err == nil {
		t.Fatal("legacy raw import unexpectedly accepted")
	}
	if _, err := backend.Get(item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy raw import wrote an item: %v", err)
	}
}

func TestImportBatchRejectsDifferentLedger(t *testing.T) {
	// Two independent SQLite ledgers, not two schemas in one PostgreSQL test DB.
	t.Setenv("SIRSI_TEST_PG_DSN", "")
	_, first := remoteHarness(t)
	otherStore, other := remoteHarness(t)
	firstID, err := first.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := other.ImportAuthorityID()
	if err != nil || otherID == firstID {
		t.Fatalf("independent ledger identities: first=%q other=%q err=%v", firstID, otherID, err)
	}
	item := Item{ID: "wrong-ledger", Status: "open"}
	if _, err := other.BackfillWithBatch("abababababababababababababababab", firstID, []Item{item}); err == nil {
		t.Fatal("import to a different ledger was accepted")
	}
	if _, err := otherStore.Get(item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong ledger was mutated: %v", err)
	}
}

func TestRemoteReceiptImportLostResponseAndResume(t *testing.T) {
	backend, client := remoteHarness(t)
	id := "40404040404040404040404040404040"
	old := Item{ID: "rpc-stale", From: "a", To: "b", Status: "open"}
	fresh := Item{ID: "rpc-fresh", From: "a", To: "b", Status: "open"}
	if err := backend.Put(old); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(old.ID, "retained"); err != nil {
		t.Fatal(err)
	}
	authority, err := client.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	client.client.Transport = &discardFirstImportResponse{next: http.DefaultTransport}
	if _, err := client.BackfillWithBatch(id, authority, []Item{old, fresh}); err == nil {
		t.Fatal("expected lost response")
	}
	page, err := client.ImportReceiptPage(id, 0, 10)
	if err != nil || page.Receipt.State != "complete" || len(page.Items) != 2 || page.Items[0].Outcome != "conflict" || page.Items[1].Outcome != "inserted" {
		t.Fatalf("receipt=%+v err=%v", page, err)
	}
	rep, err := client.BackfillWithBatch(id, authority, []Item{old, fresh})
	if err != nil || rep.BatchID != id || rep.Inserted != 1 || len(rep.Errors) != 1 {
		t.Fatalf("replay=%+v err=%v", rep, err)
	}
	got, err := backend.Get(old.ID)
	if err != nil || got.Result != "retained" {
		t.Fatalf("old item=%+v err=%v", got, err)
	}
	if _, err := client.Backfill([]Item{fresh}); err == nil {
		t.Fatal("unidentified remote import accepted")
	}
}
