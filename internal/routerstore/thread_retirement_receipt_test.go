package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The fixture backend is SQLite by default and an explicitly disposable PG
// instance when the existing SIRSI_TEST_PG_DSN harness is supplied.
func TestRetirementReceiptAtomicReplayRestartAndPrune(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	original := ThreadRecord{ThreadID: "receipt-fixture", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"receipt-fixture","agent_id":"cloud-a","current_item":"keep","future":{"x":1}}`)}
	if ok, err := f.backend.UpsertThreadCAS(original); err != nil || !ok {
		t.Fatal(ok, err)
	}
	next := original
	next.Status = "closed"
	next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	receipt := ThreadRetirementReceipt{ID: "operation-fixture", Before: append([]byte(nil), original.Payload...), Observed: SnapshotThread(original), Data: map[string]string{"thread_id": original.ThreadID, "current_item": "keep"}}
	next.Payload, _ = json.Marshal(map[string]any{"thread_id": original.ThreadID, "agent_id": original.Agent, "status": "closed", "retirement_receipt": receipt})
	next.UpdateOnlyAgent = original.Agent
	next.Expected = SnapshotThread(original)
	next.RetireWithReceipt = true
	client := f.client("cloud-a")
	defer client.Close()
	if ok, err := client.UpsertThreadCAS(next); err != nil || !ok {
		t.Fatalf("retire: %v %v", ok, err)
	}
	if ok, err := client.UpsertThreadCAS(next); err != nil || !ok {
		t.Fatalf("identical replay: %v %v", ok, err)
	}
	conflict := next
	var doc map[string]any
	_ = json.Unmarshal(next.Payload, &doc)
	doc["extra"] = "different"
	conflict.Payload, _ = json.Marshal(doc)
	if ok, err := client.UpsertThreadCAS(conflict); err != nil || ok {
		t.Fatalf("different replay: %v %v", ok, err)
	}
	if ok, err := client.DeleteThreadCAS(next.ThreadID, next.Status, next.LastSeenAt, next.Host); err != nil || ok {
		t.Fatalf("scoped prune must retain receipt: %v %v", ok, err)
	}
	if ok, err := f.backend.DeleteThreadCAS(next.ThreadID, next.Status, next.LastSeenAt, next.Host); err != nil || ok {
		t.Fatalf("unscoped prune must retain receipt: %v %v", ok, err)
	}
	var reopened *SQLiteStore
	var err error
	if dsn := pgTestDSN(); dsn != "" {
		reopened, err = OpenPostgres(dsn)
	} else {
		reopened, err = OpenPath(f.backend.path)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.GetThreadRecord(original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Receipt ThreadRetirementReceipt `json:"retirement_receipt"`
	}
	if err = json.Unmarshal(got.Payload, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Receipt.ID != receipt.ID || !bytes.Equal(stored.Receipt.Before, original.Payload) {
		t.Fatalf("restart lost original receipt: %+v", stored)
	}
}

func TestRetirementReceiptOldServiceFailsClosed(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	original := ThreadRecord{ThreadID: "old-service", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"old-service"}`)}
	if ok, err := f.backend.UpsertThreadCAS(original); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// This synthetic v4-only service parses the real request but deliberately
	// has no v1 retirement receipt support. It never touches the backend.
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/call/UpsertThreadCAS" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		var request wireRequest
		var parts []json.RawMessage
		var marker string
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Args) != 1 || json.Unmarshal(request.Args[0], &parts) != nil || len(parts) != 2 || json.Unmarshal(parts[0], &marker) != nil || marker != "thread-owned-update.v4" {
			http.Error(w, "unsupported restricted thread version", http.StatusBadRequest)
			return
		}
		http.Error(w, "unexpected old-protocol mutation", http.StatusInternalServerError)
	}))
	defer old.Close()
	next := original
	next.Status = "closed"
	next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	next.UpdateOnlyAgent = original.Agent
	next.Expected = SnapshotThread(original)
	next.RetireWithReceipt = true
	next.Payload, _ = json.Marshal(map[string]any{"retirement_receipt": ThreadRetirementReceipt{ID: "op", Before: original.Payload, Data: map[string]string{"thread_id": original.ThreadID}}})
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	arg, _ := json.Marshal([]any{"thread-retirement-receipt.v1", compact})
	body, _ := json.Marshal(wireRequest{Args: []json.RawMessage{arg}})
	resp, err := http.Post(old.URL+"/v1/call/UpsertThreadCAS", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("old service status %d", resp.StatusCode)
	}
	got, err := f.backend.GetThreadRecord(original.ThreadID)
	if err != nil || got.Status != "active" || !bytes.Equal(got.Payload, original.Payload) {
		t.Fatalf("old service changed row: %+v %v", got, err)
	}
}

// The helper exits abruptly without Go cleanup, either inside an uncommitted
// transaction or immediately after the production retirement call commits.
func TestRetirementReceiptCrashHelper(t *testing.T) {
	mode := os.Getenv("FENCE_RECEIPT_CRASH_MODE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	var s *SQLiteStore
	var err error
	if dsn := os.Getenv("FENCE_RECEIPT_CRASH_PG"); dsn != "" {
		s, err = OpenPostgres(dsn)
	} else {
		s, err = OpenPath(os.Getenv("FENCE_RECEIPT_CRASH_DB"))
	}
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.GetThreadRecord("crash-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if mode == "before" {
		tx, err := s.beginImmediate()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`UPDATE threads SET status='closed',payload=? WHERE thread_id=?`, []byte(`{"uncommitted":true}`), old.ThreadID); err != nil {
			t.Fatal(err)
		}
		os.Exit(42)
	}
	receipt := ThreadRetirementReceipt{ID: "crash-operation", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID}}
	next := old
	next.Status = "closed"
	next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	next.UpdateOnlyAgent = old.Agent
	next.Expected = SnapshotThread(old)
	next.RetireWithReceipt = true
	next.Payload, _ = json.Marshal(map[string]any{"thread_id": old.ThreadID, "retirement_receipt": receipt})
	if ok, err := s.UpsertThreadCAS(next); err != nil || !ok {
		t.Fatalf("retire: %v %v", ok, err)
	}
	os.Exit(42)
}

func TestRetirementReceiptSurvivesProcessCrash(t *testing.T) {
	for _, mode := range []string{"before", "after"} {
		t.Run(mode, func(t *testing.T) {
			s := openBackendStore(t, filepath.Join(t.TempDir(), "crash.db"))
			defer s.Close()
			old := ThreadRecord{ThreadID: "crash-fixture", Agent: "fixture", Host: "fixture-host", Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"crash-fixture","item":"original"}`)}
			if ok, err := s.UpsertThreadCAS(old); err != nil || !ok {
				t.Fatal(ok, err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestRetirementReceiptCrashHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "FENCE_RECEIPT_CRASH_MODE="+mode, "FENCE_RECEIPT_CRASH_DB="+s.path, "FENCE_RECEIPT_CRASH_PG="+pgTestDSN())
			out, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 42 {
				t.Fatalf("helper did not crash at boundary: %v %s", err, out)
			}
			got, err := s.GetThreadRecord(old.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "before" {
				if got.Status != "active" || !bytes.Equal(got.Payload, old.Payload) {
					t.Fatalf("uncommitted retirement survived: %+v", got)
				}
				return
			}
			var payload struct {
				Receipt ThreadRetirementReceipt `json:"retirement_receipt"`
			}
			if err = json.Unmarshal(got.Payload, &payload); err != nil || got.Status != "closed" || payload.Receipt.ID != "crash-operation" || !bytes.Equal(payload.Receipt.Before, old.Payload) {
				t.Fatalf("committed receipt missing after crash: %+v %v", got, err)
			}
		})
	}
}

func TestRetirementReceiptRejectsWrongOriginalAndOldDecoder(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	original := ThreadRecord{ThreadID: "receipt-invalid", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"receipt-invalid","agent_id":"cloud-a"}`)}
	if ok, err := f.backend.UpsertThreadCAS(original); err != nil || !ok {
		t.Fatal(ok, err)
	}
	next := original
	next.Status = "closed"
	next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	next.UpdateOnlyAgent = original.Agent
	next.Expected = SnapshotThread(original)
	next.RetireWithReceipt = true
	next.Payload, _ = json.Marshal(map[string]any{"retirement_receipt": ThreadRetirementReceipt{ID: "invalid", Before: []byte(`{}`), Data: map[string]string{"thread_id": original.ThreadID}}})
	client := f.client("cloud-a")
	defer client.Close()
	if ok, err := client.UpsertThreadCAS(next); err == nil || ok {
		t.Fatalf("mismatched original accepted: %v %v", ok, err)
	}
	got, err := f.backend.GetThreadRecord(original.ThreadID)
	if err != nil || got.Status != "active" || !bytes.Equal(got.Payload, original.Payload) {
		t.Fatalf("invalid retirement changed row: %+v %v", got, err)
	}
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal([]any{"thread-retirement-receipt.v1", compact})
	if err != nil {
		t.Fatal(err)
	}
	var legacy ThreadRecord
	if err := json.Unmarshal(wire, &legacy); err == nil {
		t.Fatal("old object decoder accepted receipt protocol")
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(wire, &parts); err != nil {
		t.Fatal(err)
	}
	var marker string
	_ = json.Unmarshal(parts[0], &marker)
	if marker == "thread-owned-update.v4" || marker == "thread-owned-update.v3" {
		t.Fatal("old versioned decoder would accept marker")
	}
}

func TestRetirementReceiptCannotBeForgedByLegacyWrites(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	old := ThreadRecord{ThreadID: "forgery", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"forgery"}`)}
	if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatal(ok, err)
	}
	forged := old
	forged.Status = "closed"
	forged.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	forged.Payload, _ = json.Marshal(map[string]any{"thread_id": old.ThreadID, "retirement_receipt": ThreadRetirementReceipt{ID: "fake", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID}}})
	for _, attempt := range []struct {
		name string
		call func() error
	}{
		{"single", func() error { _, err := f.backend.UpsertThreadCAS(forged); return err }},
		{"scoped-single", func() error { _, err := f.backend.UpsertThreadCASScoped(forged, []string{"cloud-a"}); return err }},
		{"bulk", func() error { return f.backend.UpsertThreads([]ThreadRecord{forged}) }},
		{"scoped-bulk", func() error { return f.backend.UpsertThreadsScoped([]ThreadRecord{forged}, []string{"cloud-a"}) }},
		{"resume", func() error { return f.backend.ResumeThreadCAS(forged, old.LastSeenAt) }},
		{"scoped-resume", func() error { return f.backend.ResumeThreadCASScoped(forged, old.LastSeenAt, []string{"cloud-a"}) }},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			if err := attempt.call(); err == nil {
				t.Fatal("legacy method accepted reserved receipt")
			}
		})
	}
	got, err := f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || got.Status != "active" || !bytes.Equal(got.Payload, old.Payload) {
		t.Fatalf("legacy method changed row: %+v %v", got, err)
	}
}

func TestRetirementAcknowledgmentFencesReplayAndOtherFields(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	old := ThreadRecord{ThreadID: "ack-thread", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"ack-thread","note":"original"}`)}
	if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatal(ok, err)
	}
	receipt := ThreadRetirementReceipt{ID: "ack-op", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID}}
	closed := old
	closed.Status = "closed"
	closed.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	closed.UpdateOnlyAgent = old.Agent
	closed.Expected = SnapshotThread(old)
	closed.RetireWithReceipt = true
	closed.Payload, _ = json.Marshal(map[string]any{"thread_id": old.ThreadID, "note": "original", "retirement_receipt": receipt})
	client := f.client("cloud-a")
	defer client.Close()
	if ok, err := client.UpsertThreadCAS(closed); err != nil || !ok {
		t.Fatalf("retire: %v %v", ok, err)
	}
	stored, err := client.GetThreadRecord(old.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var outer map[string]json.RawMessage
	var inner map[string]json.RawMessage
	_ = json.Unmarshal(stored.Payload, &outer)
	_ = json.Unmarshal(outer["retirement_receipt"], &inner)
	snapshot := SnapshotThread(stored)
	inner["acknowledged"], _ = json.Marshal(ThreadReceiptAcknowledgment{ReceiptID: receipt.ID, PriorPayloadSHA256: snapshot.PayloadSHA256})
	outer["retirement_receipt"], _ = json.Marshal(inner)
	ack := stored
	ack.Payload, _ = json.Marshal(outer)
	ack.UpdateOnlyAgent = stored.Agent
	ack.Expected = snapshot
	ack.AcknowledgeReceipt = true
	forged := ack
	var changed map[string]json.RawMessage
	_ = json.Unmarshal(ack.Payload, &changed)
	changed["note"] = json.RawMessage(`"altered"`)
	forged.Payload, _ = json.Marshal(changed)
	if ok, err := client.UpsertThreadCAS(forged); err == nil || ok {
		t.Fatalf("ack changed unrelated field: %v %v", ok, err)
	}
	escaped := ack
	escaped.Payload = bytes.Replace(ack.Payload, []byte(`"retirement_receipt":`), []byte(`"\u0072etirement_receipt":`), 1)
	if bytes.Equal(escaped.Payload, ack.Payload) {
		t.Fatal("fixture did not escape receipt key")
	}
	if ok, err := client.UpsertThreadCAS(escaped); err == nil || ok {
		t.Fatalf("ack bypassed prune guard encoding: %v %v", ok, err)
	}
	if ok, err := client.UpsertThreadCAS(ack); err != nil || !ok {
		t.Fatalf("ack: %v %v", ok, err)
	}
	if ok, err := client.UpsertThreadCAS(ack); err != nil || !ok {
		t.Fatalf("identical ack replay: %v %v", ok, err)
	}
	badReplay := ack
	badReplay.Expected = &ThreadSnapshot{Status: snapshot.Status, LastSeenAt: snapshot.LastSeenAt, Host: snapshot.Host, PayloadSHA256: make([]byte, 32)}
	if ok, err := client.UpsertThreadCAS(badReplay); err != nil || ok {
		t.Fatalf("mismatched replay accepted: %v %v", ok, err)
	}
	got, err := f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || !bytes.Equal(got.Payload, ack.Payload) {
		t.Fatalf("ack payload changed: %+v %v", got, err)
	}
	// ACK only witnesses publication. It does not authorize deleting the
	// authoritative original or make the terminal row eligible for pruning.
	if ok, err := client.DeleteThreadCAS(old.ThreadID, "closed", stored.LastSeenAt, stored.Host); err != nil || ok {
		t.Fatalf("acknowledged receipt was pruned: %v %v", ok, err)
	}
	got, err = f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || !bytes.Equal(got.Payload, ack.Payload) {
		t.Fatalf("prune changed acknowledged receipt: %+v %v", got, err)
	}
}

func TestRetirementAcknowledgmentOldDecoderRefuses(t *testing.T) {
	r := ThreadRecord{ThreadID: "ack", Agent: "lane", Status: "closed", Host: "host", LastSeenAt: "2026-12-01T00:00:00Z", Payload: []byte(`{}`), UpdateOnlyAgent: "lane", Expected: SnapshotThread(ThreadRecord{Status: "closed", Payload: []byte(`{}`)}), AcknowledgeReceipt: true}
	compact, err := compactOwnedThread(r)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal([]any{"thread-retirement-ack.v1", compact})
	if err != nil {
		t.Fatal(err)
	}
	var old ThreadRecord
	if err = json.Unmarshal(wire, &old); err == nil {
		t.Fatal("old object decoder accepted acknowledgment")
	}
	var decoded ThreadRecord
	if err = decodeThreadCASArgument(wire, &decoded); err != nil || !decoded.AcknowledgeReceipt || decoded.RetireWithReceipt {
		t.Fatalf("new decoder: %+v %v", decoded, err)
	}
	r.RetireWithReceipt = true
	if _, err = compactOwnedThread(r); err == nil {
		t.Fatal("conflicting retirement and acknowledgment accepted")
	}
}

func TestRetirementReceiptRejectsPreAcknowledgment(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	old := ThreadRecord{ThreadID: "preack", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: []byte(`{"thread_id":"preack"}`)}
	if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatal(ok, err)
	}
	next := old
	next.Status = "closed"
	next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
	next.UpdateOnlyAgent = old.Agent
	next.Expected = SnapshotThread(old)
	next.RetireWithReceipt = true
	receipt := ThreadRetirementReceipt{ID: "op", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID}, Acknowledged: &ThreadReceiptAcknowledgment{ReceiptID: "op", PriorPayloadSHA256: make([]byte, 32)}}
	next.Payload, _ = json.Marshal(map[string]any{"thread_id": old.ThreadID, "retirement_receipt": receipt})
	client := f.client("cloud-a")
	defer client.Close()
	if ok, err := client.UpsertThreadCAS(next); err == nil || ok {
		t.Fatalf("preack accepted: %v %v", ok, err)
	}
	row, err := f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || row.Status != "active" || !bytes.Equal(row.Payload, old.Payload) {
		t.Fatalf("preack changed row: %+v %v", row, err)
	}
}

func TestRetirementReceiptParkedStateRequiresMatchingSuccessor(t *testing.T) {
	for _, tc := range []struct {
		name, status, anchorAgent, anchorHost, anchorSurface, anchorMachine, anchorStatus string
		anchorPID                                                                         int
		want                                                                              bool
	}{
		{"matching", "suspended", "cloud-a", "cloud-host", "fixture-surface", "machine-a", "active", 42, true},
		{"quarantined", "quarantined", "cloud-a", "cloud-host", "fixture-surface", "machine-a", "active", 42, false},
		{"wrong-agent", "suspended", "other", "cloud-host", "fixture-surface", "machine-a", "active", 42, false},
		{"wrong-host", "suspended", "cloud-a", "other-host", "fixture-surface", "machine-a", "active", 42, false},
		{"wrong-surface", "suspended", "cloud-a", "cloud-host", "other-surface", "machine-a", "active", 42, false},
		{"wrong-machine", "suspended", "cloud-a", "cloud-host", "fixture-surface", "machine-b", "active", 42, false},
		{"parked-successor", "suspended", "cloud-a", "cloud-host", "fixture-surface", "machine-a", "suspended", 42, false},
		{"pidless-successor", "suspended", "cloud-a", "cloud-host", "fixture-surface", "machine-a", "active", 0, false},
		{"missing-successor", "suspended", "cloud-a", "cloud-host", "fixture-surface", "machine-a", "", 42, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScopedFixture(t, []string{"cloud-a"})
			body, _ := json.Marshal(map[string]any{"thread_id": "parked", "agent_id": "cloud-a", "surface": "fixture-surface", "machine_id": "machine-a"})
			old := ThreadRecord{ThreadID: "parked", Agent: "cloud-a", Host: f.host, Status: tc.status, LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: body}
			if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
				t.Fatal(ok, err)
			}
			anchorBody, _ := json.Marshal(map[string]any{"thread_id": "successor", "agent_id": tc.anchorAgent, "status": tc.anchorStatus, "surface": tc.anchorSurface, "machine_id": tc.anchorMachine, "pid": tc.anchorPID})
			anchor := ThreadRecord{ThreadID: "successor", Agent: tc.anchorAgent, Host: tc.anchorHost, Status: tc.anchorStatus, LastSeenAt: "2026-12-01T00:00:00.000000000Z", Payload: anchorBody}
			if tc.anchorStatus != "" {
				if ok, err := f.backend.UpsertThreadCAS(anchor); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			next := old
			next.Status = "closed"
			next.LastSeenAt = "2026-12-01T00:00:01.000000000Z"
			next.UpdateOnlyAgent = old.Agent
			next.Expected = SnapshotThread(old)
			next.RetireWithReceipt = true
			receipt := ThreadRetirementReceipt{ID: "op", Before: old.Payload, Observed: SnapshotThread(old), Data: map[string]string{"thread_id": old.ThreadID, "superseded_by": "successor"}}
			next.Payload, _ = json.Marshal(map[string]any{"thread_id": old.ThreadID, "retirement_receipt": receipt})
			client := f.client("cloud-a")
			defer client.Close()
			applied, err := client.UpsertThreadCAS(next)
			if tc.want {
				if err != nil || !applied {
					t.Fatalf("matching successor refused: %v %v", applied, err)
				}
			} else if err == nil || applied {
				t.Fatalf("invalid successor accepted: %v %v", applied, err)
			}
			got, err := f.backend.GetThreadRecord(old.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want && (got.Status != old.Status || !bytes.Equal(got.Payload, old.Payload)) {
				t.Fatalf("refusal mutated row: %+v", got)
			}
		})
	}
}

func TestRetirementReceiptIDPagesAreBoundedAndLaneScoped(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	if _, err := f.backend.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 2); !errors.Is(err, ErrRetirementIndexMissing) {
		t.Fatalf("unindexed scan was not refused: %v", err)
	}
	unprepared := f.client("cloud-a")
	if _, err := unprepared.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 2); !errors.Is(err, ErrRetirementIndexMissing) {
		t.Fatalf("remote unindexed scan was not refused: %v", err)
	}
	_ = unprepared.Close()
	if err := PrepareRetirementDiscoveryIndex(f.backend); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.backend.ScanRetirementReceiptIDs(ctx, "cloud-a", "", 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled discovery continued: %v", err)
	}
	for _, row := range []struct{ id, agent, payload string }{
		{"a", "cloud-a", `{"note":"ordinary"}`},
		{"b", "cloud-a", `{"retirement_receipt":{"id":"b"}}`},
		{"c", "cloud-a", `{"retirement_receipt":{"id":"c"}}`},
		{"foreign", "other", `{"retirement_receipt":{"id":"x"}}`},
	} {
		if _, err := f.backend.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, row.id, row.agent, "closed", "2026-12-01T00:00:00Z", []byte(row.payload), f.host); err != nil {
			t.Fatal(err)
		}
	}
	client := f.client("cloud-a")
	defer client.Close()
	one, err := client.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 2)
	if err != nil || one.Scanned != 2 || one.Next != "b" || len(one.IDs) != 1 || one.IDs[0] != "b" {
		t.Fatalf("first page %+v %v", one, err)
	}
	two, err := client.ScanRetirementReceiptIDs(context.Background(), "cloud-a", one.Next, 2)
	if err != nil || two.Scanned != 1 || two.Next != "" || len(two.IDs) != 1 || two.IDs[0] != "c" {
		t.Fatalf("second page %+v %v", two, err)
	}
	// A restart must begin a fresh pass: a new row can sort behind a cursor
	// that was already returned, and no snapshot persists between pages.
	if _, err := f.backend.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, "aa", "cloud-a", "closed", "2026-12-01T00:00:00Z", []byte(`{"retirement_receipt":{"id":"aa"}}`), f.host); err != nil {
		t.Fatal(err)
	}
	restarted, err := client.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 2)
	if err != nil || restarted.Scanned != 2 || restarted.Next != "aa" || len(restarted.IDs) != 1 || restarted.IDs[0] != "aa" {
		t.Fatalf("restart did not discover earlier insertion: %+v %v", restarted, err)
	}
	if _, err = client.ScanRetirementReceiptIDs(context.Background(), "other", "", 2); err == nil {
		t.Fatal("foreign lane scan allowed")
	}
	if _, err = client.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 65); err == nil {
		t.Fatal("unbounded scan allowed")
	}
	if _, err = client.ScanRetirementReceiptIDs(context.Background(), "", "", 2); err == nil {
		t.Fatal("empty scope allowed")
	}
}

func TestSnapshotResumeRejectsSameTimestampPayloadChange(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	old := ThreadRecord{ThreadID: "suspended-fixture", Agent: "cloud-a", Host: f.host, Status: "suspended", LastSeenAt: "2026-12-01T00:00:00Z", Payload: []byte(`{"thread_id":"suspended-fixture","state":"old"}`)}
	if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	resume := old
	resume.Status = "active"
	resume.LastSeenAt = "2026-11-30T23:59:59Z" // preserve resume behavior under clock skew
	resume.Payload = []byte(`{"thread_id":"suspended-fixture","state":"resumed"}`)
	resume.UpdateOnlyAgent = old.Agent
	resume.Expected = SnapshotThread(old)
	resume.ResumeSuspended = true
	changed := []byte(`{"thread_id":"suspended-fixture","state":"newer"}`)
	if _, err := f.backend.db.Exec(`UPDATE threads SET payload=? WHERE thread_id=?`, changed, old.ThreadID); err != nil {
		t.Fatal(err)
	}
	client := f.client("cloud-a")
	defer client.Close()
	if ok, err := client.UpsertThreadCAS(resume); err != nil || ok {
		t.Fatalf("stale resume: %v %v", ok, err)
	}
	current, err := f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || current.Status != "suspended" || !bytes.Equal(current.Payload, changed) {
		t.Fatalf("stale resume changed row: %+v %v", current, err)
	}
	resume.Expected = SnapshotThread(current)
	if ok, err := client.UpsertThreadCAS(resume); err != nil || !ok {
		t.Fatalf("fresh resume: %v %v", ok, err)
	}
	current, err = f.backend.GetThreadRecord(old.ThreadID)
	if err != nil || current.Status != "active" || !bytes.Equal(current.Payload, resume.Payload) {
		t.Fatalf("fresh resume: %+v %v", current, err)
	}
}

func TestSnapshotResumeWireRefusesLegacyDecoder(t *testing.T) {
	old := ThreadRecord{ThreadID: "resume", Agent: "lane", Status: "suspended", Host: "host", Payload: []byte(`{}`)}
	next := old
	next.Status = "active"
	next.UpdateOnlyAgent = old.Agent
	next.Expected = SnapshotThread(old)
	next.ResumeSuspended = true
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal([]any{"thread-resume-snapshot.v1", compact})
	if err != nil {
		t.Fatal(err)
	}
	var oldDecoder ThreadRecord
	if err = json.Unmarshal(wire, &oldDecoder); err == nil {
		t.Fatal("old object decoder accepted snapshot resume")
	}
	var decoded ThreadRecord
	if err = decodeThreadCASArgument(wire, &decoded); err != nil || !decoded.ResumeSuspended || decoded.Expected == nil {
		t.Fatalf("current decoder: %+v %v", decoded, err)
	}
}

func TestFencedThreadWriterCutoverIsOptIn(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		t.Run(fmt.Sprintf("enforce-%t", enforce), func(t *testing.T) {
			f := newScopedFixture(t, []string{"cloud-a"})
			h, err := Handler(f.backend, ServerOptions{Token: "fixture-token", RequireFencedThreadWrites: enforce})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(h)
			defer srv.Close()
			f.url = srv.URL
			client := f.client("cloud-a")
			defer client.Close()
			old := ThreadRecord{ThreadID: "cutover", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-12-01T00:00:00Z", Payload: []byte(`{"thread_id":"cutover","state":"old"}`)}
			if ok, err := f.backend.UpsertThreadCAS(old); err != nil || !ok {
				t.Fatal(ok, err)
			}
			legacy := old
			legacy.LastSeenAt = "2026-12-01T00:00:01Z"
			legacy.Payload = []byte(`{"thread_id":"cutover","state":"legacy"}`)
			ok, err := client.UpsertThreadCAS(legacy)
			if enforce && (err == nil || ok) {
				t.Fatalf("legacy upsert accepted: %v %v", ok, err)
			}
			if !enforce && (err != nil || !ok) {
				t.Fatalf("default compatibility: %v %v", ok, err)
			}
			batchErr := client.UpsertThreads([]ThreadRecord{legacy})
			if enforce && !errors.Is(batchErr, ErrLegacyThreadWriter) {
				t.Fatalf("legacy batch refusal: %v", batchErr)
			}
			if !enforce && batchErr != nil {
				t.Fatalf("default batch: %v", batchErr)
			}
			// An unscoped operator reaches the import gate; scoped callers are
			// already refused for a different reason.
			operator := NewRemoteStore(srv.URL, "fixture-token")
			operator.sessionDir = ""
			operator.host = f.host
			operator.agent = "cloud-a"
			defer operator.Close()
			importErr := operator.ImportThreadsIfEmpty([]ThreadRecord{legacy})
			if enforce && (!errors.Is(importErr, ErrLegacyThreadWriter)) {
				t.Fatalf("legacy import refusal: %v", importErr)
			}
			if !enforce && importErr != nil {
				t.Fatalf("default import: %v", importErr)
			}
			suspended := old
			suspended.ThreadID = "suspended-cutover"
			suspended.Status = "suspended"
			if ok, err := f.backend.UpsertThreadCAS(suspended); err != nil || !ok {
				t.Fatal(ok, err)
			}
			legacyResume := suspended
			legacyResume.Status = "active"
			legacyResume.LastSeenAt = "2026-12-01T00:00:01Z"
			resumeErr := client.ResumeThreadCAS(legacyResume, suspended.LastSeenAt)
			if enforce && (!errors.Is(resumeErr, ErrLegacyThreadWriter)) {
				t.Fatalf("legacy resume refusal: %v", resumeErr)
			}
			if !enforce && resumeErr != nil {
				t.Fatalf("default resume: %v", resumeErr)
			}
			gotSuspended, err := f.backend.GetThreadRecord(suspended.ThreadID)
			if err != nil || (enforce && gotSuspended.Status != "suspended") || (!enforce && gotSuspended.Status != "active") {
				t.Fatalf("resume outcome: %+v %v", gotSuspended, err)
			}
			if enforce {
				fencedResume := legacyResume
				fencedResume.UpdateOnlyAgent = gotSuspended.Agent
				fencedResume.Expected = SnapshotThread(gotSuspended)
				fencedResume.ResumeSuspended = true
				if ok, err := client.UpsertThreadCAS(fencedResume); err != nil || !ok {
					t.Fatalf("fenced resume refused by cutover: %v %v", ok, err)
				}
			}
			current, err := f.backend.GetThreadRecord(old.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if enforce && !bytes.Equal(current.Payload, old.Payload) {
				t.Fatal("refused write changed row")
			}
			next := current
			next.Payload = []byte(`{"thread_id":"cutover","state":"fenced"}`)
			next.LastSeenAt = "2026-12-01T00:00:02Z"
			next.UpdateOnlyAgent = current.Agent
			next.Expected = SnapshotThread(current)
			if ok, err := client.UpsertThreadCAS(next); err != nil || !ok {
				t.Fatalf("fenced update: %v %v", ok, err)
			}
		})
	}
}

func TestRetirementDiscoveryOversizedPayloadIsNotSkipped(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	if err := PrepareRetirementDiscoveryIndex(f.backend); err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("x"), (4<<20)+1)
	if _, err := f.backend.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, "oversized", "cloud-a", "closed", "2026-12-01T00:00:00Z", large, f.host); err != nil {
		t.Fatal(err)
	}
	page, err := f.backend.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 1)
	if err != nil || len(page.IDs) != 1 || page.IDs[0] != "oversized" {
		t.Fatalf("oversized row silently skipped: %+v %v", page, err)
	}
}

func TestRetirementDiscoveryRejectsMismatchedIndex(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	if _, err := f.backend.db.Exec(`CREATE INDEX idx_threads_retirement_discovery ON threads(agent,status,thread_id) WHERE status='closed'`); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRetirementDiscoveryIndex(f.backend); !errors.Is(err, ErrRetirementIndexMissing) {
		t.Fatalf("misconfigured existing index accepted: %v", err)
	}
	if _, err := f.backend.ScanRetirementReceiptIDs(context.Background(), "cloud-a", "", 1); !errors.Is(err, ErrRetirementIndexMissing) {
		t.Fatalf("misconfigured scan accepted: %v", err)
	}
}
