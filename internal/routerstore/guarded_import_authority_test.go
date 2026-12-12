package routerstore

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// This tests the service's ordinary Rule-of-Ra registration gate; it does not
// establish that every registered caller is authorized to import every item.
func TestGuardedImportEnforcesRegistration(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	item := Item{ID: "authority-test", From: "sender", To: "recipient", Status: "open", Instructions: "original"}
	anon := client("test-lane", "")
	if _, err := anon.BackfillWithBatch("11111111111111111111111111111111", "00000000000000000000000000000000", []Item{item}); !errors.Is(err, ErrUnregistered) {
		t.Fatalf("unregistered import was not refused: %v", err)
	}
	if _, err := backend.Get(item.ID); err == nil {
		t.Fatal("refused import wrote an item")
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC)
	register(t, backend, "test-import-thread", "test-lane", host, "active", now)
	registered := client("test-lane", "test-import-thread")
	report, err := remoteImportNewBatch(t, registered, []Item{item})
	if err != nil || report.Inserted != 1 {
		t.Fatalf("registered import: %+v %v", report, err)
	}
	if err := backend.AckItem(item.ID); err != nil {
		t.Fatal(err)
	}
	if err := backend.CloseItem(item.ID, "preserved"); err != nil {
		t.Fatal(err)
	}
	before, err := backend.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	report, err = remoteImportNewBatch(t, registered, []Item{item})
	if err != nil || len(report.Errors) != 1 {
		t.Fatalf("stale replay report=%+v err=%v", report, err)
	}
	after, err := backend.Get(item.ID)
	if err != nil || after != before {
		t.Fatalf("stale replay changed row: %+v => %+v err=%v", before, after, err)
	}
	if err := registered.Put(item); err == nil {
		t.Fatal("registered caller bypassed safe import via Put")
	}
}

func TestGuardedImportRefusesScopedLane(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	rs := f.client("cloud-a")
	item := Item{ID: "scope-test", From: "cloud-a", To: "other", Status: "open", Instructions: "original"}
	_, err := rs.BackfillWithBatch("22222222222222222222222222222222", "00000000000000000000000000000000", []Item{item})
	wantLaneScope(t, "scoped Backfill", err)
	if _, err := f.backend.Get(item.ID); err == nil {
		t.Fatal("refused scoped import wrote a row")
	}
}

func TestGuardedImportRefusesUnscopedHost(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	token, _, err := f.backend.MintHostToken("ordinary-host", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	rs := NewRemoteStore(f.url, token)
	rs.sessionDir, rs.host, rs.agent = "", "ordinary-host", "sender"
	item := Item{ID: "unscoped-import-test", From: "another-agent", To: "recipient", Status: "open"}
	_, err = rs.BackfillWithBatch("22222222222222222222222222222222", "00000000000000000000000000000000", []Item{item})
	wantLaneScope(t, "unscoped host Backfill", err)
	if _, err := f.backend.Get(item.ID); err == nil {
		t.Fatal("refused unscoped host import wrote a row")
	}
}

func TestRemotePutRefusedBeforeNetwork(t *testing.T) {
	rs := NewRemoteStore("http://127.0.0.1:1", "fixture")
	if err := rs.Put(Item{ID: "unsafe-upsert"}); err == nil || !strings.Contains(err.Error(), "remote Put is disabled") {
		t.Fatalf("remote Put did not refuse before network access: %v", err)
	}
}

func TestImportReceiptReadRequiresOperator(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	id := "20202020202020202020202020202020"
	if _, _, err := f.backend.reserveImportReceipt(id, []Item{{ID: "one", Status: "open"}}, AudienceEntry{Agent: "operator"}); err != nil {
		t.Fatal(err)
	}
	tok, _, err := f.backend.MintHostToken("ordinary-host", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host := NewRemoteStore(f.url, tok)
	host.sessionDir, host.host, host.agent = "", "ordinary-host", "sender"
	if _, err := host.ImportReceiptPage(id, 0, 1); err == nil {
		t.Fatal("ordinary host read receipt")
	}
	if _, _, err := host.GetState(importReceiptPrefix + id); err == nil {
		t.Fatal("ordinary host bypassed receipt endpoint")
	}
	operator := NewRemoteStore(f.url, "t0k")
	operator.sessionDir = ""
	page, err := operator.ImportReceiptPage(id, 0, 1)
	if err != nil || page.Receipt.BatchID != id || page.Receipt.State != "incomplete" {
		t.Fatalf("operator page=%+v err=%v", page, err)
	}
}

func TestImportAuthorityReadRequiresOperator(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	tok, _, err := f.backend.MintHostToken("ordinary-host", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host := NewRemoteStore(f.url, tok)
	host.sessionDir, host.host, host.agent = "", "ordinary-host", "sender"
	if _, err := host.ImportAuthorityID(); err == nil {
		t.Fatal("ordinary host accessed import authority")
	}
	operator := NewRemoteStore(f.url, "t0k")
	operator.sessionDir = ""
	id, err := operator.ImportAuthorityID()
	if err != nil || ValidateImportBatchID(id) != nil {
		t.Fatalf("operator authority=%q err=%v", id, err)
	}
}
