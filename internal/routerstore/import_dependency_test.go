package routerstore

import (
	"errors"
	"testing"
	"time"
)

func TestRemoteImportDoesNotRebindDependency(t *testing.T) {
	for _, includeSource := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-source", true: "conflicting-source"}[includeSource], func(t *testing.T) {
			store, client := remoteHarness(t)
			unrelated := Item{ID: "blocker", To: "lane", Title: "unrelated", Status: "closed"}
			if err := store.Put(unrelated); err != nil {
				t.Fatal(err)
			}
			items := []Item{{ID: "dependent", To: "lane", Status: "open", BlockedBy: "blocker"}}
			if includeSource {
				items = append(items, Item{ID: "blocker", To: "lane", Title: "source blocker", Status: "open"})
			}
			authority, err := client.ImportAuthorityID()
			if err != nil {
				t.Fatal(err)
			}
			report, err := client.BackfillWithBatch("cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd", authority, items)
			if err != nil || len(report.Errors) == 0 {
				t.Fatalf("report=%+v err=%v", report, err)
			}
			if _, err := store.Get("dependent"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("dependent imported: %v", err)
			}
			if lease, err := store.ClaimNext("lane", time.Minute); !errors.Is(err, ErrNoWork) {
				t.Fatalf("expected no claimable work: lease=%+v err=%v", lease, err)
			}
		})
	}
}

func TestRemoteImportPreservesVerifiedDependency(t *testing.T) {
	store, client := remoteHarness(t)
	blocker := Item{ID: "blocker", To: "lane", Status: "open"}
	dependent := Item{ID: "dependent", To: "lane", Status: "open", BlockedBy: "blocker"}
	authority, err := client.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	report, err := client.BackfillWithBatch("efefefefefefefefefefefefefefefef", authority, []Item{blocker, dependent})
	if err != nil || report.Inserted != 2 || len(report.Errors) != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	got, err := store.Get("dependent")
	if err != nil || got.BlockedBy != "blocker" {
		t.Fatalf("dependent=%+v err=%v", got, err)
	}
	if lease, err := store.ClaimItem("lane", "dependent", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("expected blocked dependency: lease=%+v err=%v", lease, err)
	}
	if err := store.CloseItem("blocker", "done"); err != nil {
		t.Fatal(err)
	}
	if lease, err := store.ClaimItem("lane", "dependent", time.Minute); err != nil || lease.ItemID != "dependent" {
		t.Fatalf("dependent did not become claimable: lease=%+v err=%v", lease, err)
	}
}
