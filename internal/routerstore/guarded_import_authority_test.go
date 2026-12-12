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
	if _, err := anon.Backfill([]Item{item}); !errors.Is(err, ErrUnregistered) {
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
	report, err := registered.Backfill([]Item{item})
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
	report, err = registered.Backfill([]Item{item})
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
	_, err := rs.Backfill([]Item{item})
	wantLaneScope(t, "scoped Backfill", err)
	if _, err := f.backend.Get(item.ID); err == nil {
		t.Fatal("refused scoped import wrote a row")
	}
}
