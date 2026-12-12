package routerstore

import (
	"net/http"
	"testing"
)

// A lost response after a partially successful batch can be read and retried
// under the same caller-retained identity without rewriting either item.
func TestPartialImportRetryAfterLostResponse(t *testing.T) {
	backend, client := remoteHarness(t)
	id := "60606060606060606060606060606060"
	old := Item{ID: "partial-stale", From: "a", To: "b", Status: "open", Instructions: "old"}
	fresh := Item{ID: "partial-fresh", From: "a", To: "b", Status: "open", Instructions: "new"}
	if err := backend.Put(old); err != nil {
		t.Fatal(err)
	}
	if err := backend.AckItem(old.ID); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(old.ID, "retained"); err != nil {
		t.Fatal(err)
	}
	before, err := backend.Get(old.ID)
	if err != nil {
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
		t.Fatalf("retry=%+v err=%v", rep, err)
	}
	after, err := backend.Get(old.ID)
	if err != nil || after != before {
		t.Fatalf("stale row changed: %+v -> %+v (%v)", before, after, err)
	}
	got, err := backend.Get(fresh.ID)
	if err != nil || got != fresh {
		t.Fatalf("fresh row=%+v err=%v", got, err)
	}
}
