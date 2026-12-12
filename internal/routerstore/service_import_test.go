package routerstore

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func remoteImportNewBatch(t *testing.T, client *RemoteStore, items []Item) (BackfillReport, error) {
	t.Helper()
	id, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	authority, err := client.ImportAuthorityID()
	if err != nil {
		return BackfillReport{}, err
	}
	return client.BackfillWithBatch(id, authority, items)
}

type discardFirstImportResponse struct {
	next http.RoundTripper
	done atomic.Bool
}

func (d *discardFirstImportResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.next.RoundTrip(req)
	if err == nil && req.URL.Path == "/v1/call/Backfill" && d.done.CompareAndSwap(false, true) {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil, errors.New("synthetic response lost after server execution")
	}
	return resp, err
}

func TestRemoteImportPreservesLeasedAndClosedItems(t *testing.T) {
	backend, client := remoteHarness(t)
	closed := Item{ID: "synthetic-closed", From: "a", To: "b", Status: "open", Instructions: "old"}
	leased := Item{ID: "synthetic-leased", From: "a", To: "b", Status: "open", Instructions: "old"}
	for _, item := range []Item{closed, leased} {
		if err := backend.Put(item); err != nil {
			t.Fatal(err)
		}
	}
	if err := backend.AckItem(closed.ID); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(closed.ID, "retained"); err != nil {
		t.Fatal(err)
	}
	before, err := backend.Get(closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := backend.ClaimItem("b", leased.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Put(closed); err == nil {
		t.Fatal("direct remote Put accepted")
	}
	fresh := Item{ID: "synthetic-fresh", From: "a", To: "b", Status: "open", Instructions: "new"}
	report, err := remoteImportNewBatch(t, client, []Item{closed, leased, fresh})
	if err != nil || report.Inserted != 1 || len(report.Errors) != 2 {
		t.Fatalf("import report=%+v err=%v", report, err)
	}
	after, err := backend.Get(closed.ID)
	if err != nil || after.Status != before.Status || after.Result != before.Result || after.AckedAt != before.AckedAt {
		t.Fatalf("closed state changed: before=%+v after=%+v err=%v", before, after, err)
	}
	if _, err := backend.ClaimItem("b", leased.ID, time.Minute); err == nil {
		t.Fatal("overlapping claim accepted")
	}
	if err := backend.Complete(leased.ID, lease.Token, "finished"); err != nil {
		t.Fatalf("original owner lost lease: %v", err)
	}
	if _, err := backend.Get(fresh.ID); err != nil {
		t.Fatalf("new item not imported: %v", err)
	}
}

func TestRemoteBackfillRejectsStaleClosedSnapshot(t *testing.T) {
	backend, client := remoteHarness(t)
	old := Item{ID: "synthetic-stale-over-wire", From: "a", To: "b", Status: "open", Instructions: "old"}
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
	report, err := remoteImportNewBatch(t, client, []Item{old})
	if err != nil {
		t.Fatal(err)
	}
	after, err := backend.Get(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.Result != before.Result || after.AckedAt != before.AckedAt {
		t.Fatalf("remote backfill erased state: before=(%q,%q,%q), after=(%q,%q,%q)", before.Status, before.Result, before.AckedAt, after.Status, after.Result, after.AckedAt)
	}
	if report.Inserted != 0 || len(report.Errors) != 1 {
		t.Fatalf("conflict was not reported: %+v", report)
	}
}

func TestRemoteBackfillReportsIdenticalReplay(t *testing.T) {
	backend, client := remoteHarness(t)
	item := Item{ID: "synthetic-identical-replay", From: "a", To: "b", Status: "open", Instructions: "same"}
	first, err := remoteImportNewBatch(t, client, []Item{item})
	if err != nil || first.Inserted != 1 || len(first.Errors) != 0 {
		t.Fatalf("first import=%+v err=%v", first, err)
	}
	replay, err := remoteImportNewBatch(t, client, []Item{item})
	if err != nil || replay.Unchanged != 1 || replay.Inserted != 0 || replay.Updated != 0 || len(replay.Errors) != 0 {
		t.Fatalf("identical replay=%+v err=%v", replay, err)
	}
	if err := backend.AckItem(item.ID); err != nil {
		t.Fatal(err)
	}
	conflict, err := remoteImportNewBatch(t, client, []Item{item})
	if err != nil || conflict.Unchanged != 0 || len(conflict.Errors) != 1 {
		t.Fatalf("changed recipient state must be a conflict: %+v err=%v", conflict, err)
	}
}

func TestRemoteBackfillRetryAfterLostResponse(t *testing.T) {
	backend, client := remoteHarness(t)
	client.client.Transport = &discardFirstImportResponse{next: http.DefaultTransport}
	item := Item{ID: "synthetic-lost-response", From: "a", To: "b", Status: "open", Instructions: "body"}
	id := "50505050505050505050505050505050"
	authority, err := client.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.BackfillWithBatch(id, authority, []Item{item}); err == nil {
		t.Fatal("lost response unexpectedly reported success")
	}
	if _, err := backend.Get(item.ID); err != nil {
		t.Fatalf("fixture did not commit before response loss: %v", err)
	}
	retry, err := client.BackfillWithBatch(id, authority, []Item{item})
	if err != nil || retry.Unchanged != 0 || retry.Inserted != 1 || len(retry.Errors) != 0 {
		t.Fatalf("retry report=%+v err=%v", retry, err)
	}
	if err := backend.AckItem(item.ID); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(item.ID, "retained after retry"); err != nil {
		t.Fatal(err)
	}
	conflict, err := remoteImportNewBatch(t, client, []Item{item})
	if err != nil || len(conflict.Errors) != 1 {
		t.Fatalf("stale retry must conflict: %+v err=%v", conflict, err)
	}
	got, err := backend.Get(item.ID)
	if err != nil || got.Status != "closed" || got.Result != "retained after retry" || got.AckedAt == "" {
		t.Fatalf("retry erased store lifecycle: %+v err=%v", got, err)
	}
}

func TestRemoteBackfillRejectsUnknownProtocol(t *testing.T) {
	backend, client := remoteHarness(t)
	item := Item{ID: "synthetic-unknown-protocol", From: "a", To: "b", Status: "open"}
	var report BackfillReport
	err := client.call("Backfill", []any{[]any{"guarded-import.v9", "40404040404040404040404040404040", []Item{item}}}, &report)
	if err == nil {
		t.Fatal("unknown protocol unexpectedly accepted")
	}
	if _, err := backend.Get(item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown protocol wrote item or returned unexpected error: %v", err)
	}
}
