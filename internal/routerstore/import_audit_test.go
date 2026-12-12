package routerstore

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestImportAuditRecordsOutcomesWhenGateOff(t *testing.T) {
	var logs strings.Builder
	store, client := ruleHarness(t, "off", &logs)
	item := Item{ID: "audit-item", From: "a", To: "b", Status: "open"}
	rs := client("operator", "")
	if _, err := rs.Backfill([]Item{item}); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseItem(item.ID, "retained"); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Backfill([]Item{item}); err != nil {
		t.Fatal(err)
	}
	s := store.(*SQLiteStore)
	rows, err := s.db.Query(`SELECT reason FROM audience_log WHERE method = ? ORDER BY ts`, "BackfillItem")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	outcomes := map[string]int{}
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
		if entry.Batch == "" || entry.Item != item.ID {
			t.Fatalf("invalid audit: %s", raw)
		}
		outcomes[entry.Outcome]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if outcomes["inserted"] != 1 || outcomes["conflict"] != 1 {
		t.Fatalf("outcomes=%v", outcomes)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := store.AudienceSince("2000-01-01T00:00:00Z")
	if err != nil || report.Recorded || report.Gated != 0 || len(report.Failures) != 0 {
		t.Fatalf("import outcomes polluted gate statistics: %+v err=%v", report, err)
	}
}

func TestImportAuditFailureRollsBackInsert(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.exec(`DROP TABLE audience_log`); err != nil {
		t.Fatal(err)
	}
	it := Item{ID: "audit-failure", From: "a", To: "b", Status: "open"}
	if _, err := s.serviceImport([]Item{it}, AudienceEntry{Agent: "operator"}); err == nil {
		t.Fatal("missing audit must fail import")
	}
	if _, err := s.Get(it.ID); err == nil {
		t.Fatal("insert committed without audit")
	}
}
