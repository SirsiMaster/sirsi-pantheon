package routerstore

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A failed response after a partially successful batch must be safely retryable.
func TestPartialImportRetryAfterLostResponse(t *testing.T) {
	backend, client := remoteHarness(t)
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
	client.client.Transport = &discardFirstImportResponse{next: http.DefaultTransport}
	if _, err := client.Backfill([]Item{old, fresh}); err == nil {
		t.Fatal("expected lost response")
	}
	rep, err := client.Backfill([]Item{old, fresh})
	if err != nil || rep.Unchanged != 1 || rep.Inserted != 0 || len(rep.Errors) != 1 {
		t.Fatalf("retry report=%+v err=%v", rep, err)
	}
	after, err := backend.Get(old.ID)
	if err != nil || after != before {
		t.Fatalf("stale row changed: %+v -> %+v (%v)", before, after, err)
	}
	got, err := backend.Get(fresh.ID)
	if err != nil || got != fresh {
		t.Fatalf("fresh row=%+v err=%v", got, err)
	}
	store := backend.(*SQLiteStore)
	rows, err := store.db.Query(`SELECT reason FROM audience_log WHERE method = ?`, "BackfillItem")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	outcomes := map[string]int{}
	batches := map[string]int{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var entry struct {
			Batch   string `json:"batch"`
			Item    string `json:"item"`
			Outcome string `json:"outcome"`
		}
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Batch == "" {
			t.Fatalf("missing audit batch: %s", raw)
		}
		batches[entry.Batch]++
		outcomes[entry.Item+":"+entry.Outcome]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || outcomes[old.ID+":conflict"] != 2 || outcomes[fresh.ID+":inserted"] != 1 || outcomes[fresh.ID+":unchanged"] != 1 {
		t.Fatalf("retry audit batches=%v outcomes=%v", batches, outcomes)
	}
}
