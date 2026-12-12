package routerstore

import (
	"strings"
	"testing"
)

func TestImportReceiptsDoNotPolluteGateStatistics(t *testing.T) {
	var logs strings.Builder
	store, client := ruleHarness(t, "off", &logs)
	item := Item{ID: "audit-item", From: "a", To: "b", Status: "open"}
	id := "70707070707070707070707070707070"
	rs := client("operator", "")
	authority, err := rs.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.BackfillWithBatch(id, authority, []Item{item}); err != nil {
		t.Fatal(err)
	}
	page, err := rs.ImportReceiptPage(id, 0, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Outcome != "inserted" {
		t.Fatalf("receipt=%+v err=%v", page, err)
	}
	report, err := store.AudienceSince("2000-01-01T00:00:00Z")
	if err != nil || report.Recorded || report.Gated != 0 || len(report.Failures) != 0 {
		t.Fatalf("receipt polluted gate statistics: %+v err=%v", report, err)
	}
}
