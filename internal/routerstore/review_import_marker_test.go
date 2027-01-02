package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetirementDiscoveryBoundsLegacySQLiteTextByBytes(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// SQLite length(TEXT) stops at NUL, even when the text is much larger.
	payload := "x\x00" + strings.Repeat("a", retirementPayloadLimit)
	if _, err := s.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, "text", "lane-a", "closed", "2026-01-01", payload, "host-a"); err != nil {
		t.Fatal(err)
	}
	var textLength int
	if err := s.db.QueryRow(`SELECT length(payload) FROM threads WHERE thread_id=?`, "text").Scan(&textLength); err != nil || textLength >= len(payload) {
		t.Fatalf("fixture did not exercise TEXT length: %d %v", textLength, err)
	}
	var bounded []byte
	if err := s.db.QueryRow(`SELECT `+s.boundedThreadPayloadExpr()+` FROM threads WHERE thread_id=?`, "text").Scan(&bounded); err != nil || bounded != nil {
		t.Fatalf("oversized TEXT crossed byte boundary: %d %v", len(bounded), err)
	}
	if err := PrepareRetirementDiscoveryIndex(s); err != nil {
		t.Fatal(err)
	}
	page, err := s.ScanRetirementReceiptIDs(context.Background(), "lane-a", "", 2)
	if err != nil || len(page.IDs) != 1 || page.IDs[0] != "text" {
		t.Fatalf("oversized TEXT not retained for inspection: %+v %v", page, err)
	}
	if ok, err := s.DeleteThreadCAS("text", "closed", "2026-01-01", "host-a"); err != nil || ok {
		t.Fatalf("oversized TEXT pruned: %v %v", ok, err)
	}
}

// pruneStores selects SQLite or the explicitly disposable PostgreSQL fixture.
func TestImportedReceiptSpellingsRemainDiscoverableAndUnprunable(t *testing.T) {
	s, _ := pruneStores(t)
	variants := map[string]string{
		"spaced":    `{"retirement_receipt" : {"id":"x"}}`,
		"escaped":   `{"\u0072etirement_receipt":{"id":"x"}}`,
		"case":      `{"RETIREMENT_RECEIPT":{"id":"x"}}`,
		"duplicate": `{"retirement_receipt":{"id":"x"},"retirement_receipt":null}`,
		"invalid":   `{"retirement_receipt":`,
		"bad-utf8":  string([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}),
	}
	var rows []ThreadRecord
	for id, payload := range variants {
		rows = append(rows, ThreadRecord{ThreadID: id, Agent: "lane-a", Host: "host-a", Status: "closed", LastSeenAt: "2026-01-01", Payload: []byte(payload)})
	}
	if err := s.ImportThreadsIfEmpty(rows); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRetirementDiscoveryIndex(s); err != nil {
		t.Fatal(err)
	}
	page, err := s.ScanRetirementReceiptIDs(context.Background(), "lane-a", "", 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.IDs) != len(rows) {
		t.Fatalf("missed accepted variants: %+v", page)
	}
	for _, row := range rows {
		if _, err := s.DeleteThreadCASScoped(row.ThreadID, row.Status, row.LastSeenAt, row.Host, []string{"other-lane"}); err == nil {
			t.Fatalf("%s: foreign lane was not refused", row.ThreadID)
		}
		for _, scoped := range []bool{false, true} {
			var deleted bool
			var err error
			if scoped {
				deleted, err = s.DeleteThreadCASScoped(row.ThreadID, row.Status, row.LastSeenAt, row.Host, []string{row.Agent})
			} else {
				deleted, err = s.DeleteThreadCAS(row.ThreadID, row.Status, row.LastSeenAt, row.Host)
			}
			if err != nil || deleted {
				t.Fatalf("%s scoped=%v: deleted=%v err=%v", row.ThreadID, scoped, deleted, err)
			}
		}
		got, err := s.GetThreadRecord(row.ThreadID)
		if err != nil || !bytes.Equal(got.Payload, row.Payload) {
			t.Fatalf("%s: payload changed: %v", row.ThreadID, err)
		}
	}
}

func TestReviewSpacedImportedReceiptSurvivesDiscoveryAndPrune(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old := ThreadRecord{ThreadID: "synthetic", Agent: "fixture-agent", Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Host: "fixture-host", Payload: []byte(`{"thread_id":"synthetic"}`)}
	receipt := ThreadRetirementReceipt{ID: "fixture-receipt", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID}}
	payload, err := json.MarshalIndent(map[string]any{"thread_id": old.ThreadID, "retirement_receipt": receipt}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	payload = bytes.Replace(payload, []byte(`"retirement_receipt":`), []byte(`"retirement_receipt" :`), 1)
	if bytes.Contains(payload, []byte(`"retirement_receipt":`)) {
		t.Fatal("fixture is not spaced")
	}
	row := old
	row.Status = "closed"
	row.Payload = payload
	if err := s.ImportThreadsIfEmpty([]ThreadRecord{row}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRetirementDiscoveryIndex(s); err != nil {
		t.Fatal(err)
	}
	page, err := s.ScanRetirementReceiptIDs(context.Background(), row.Agent, "", 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.IDs) != 1 {
		t.Errorf("valid spaced imported receipt undiscovered: scanned=%d ids=%v", page.Scanned, page.IDs)
	}
	pruned, err := s.DeleteThreadCAS(row.ThreadID, row.Status, row.LastSeenAt, row.Host)
	if err != nil {
		t.Fatal(err)
	}
	if pruned {
		t.Errorf("valid spaced imported receipt was pruned by old API")
	}
}
