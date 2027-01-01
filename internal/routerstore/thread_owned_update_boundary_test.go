package routerstore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A readable/already-stored large row can fit a legacy single-payload request
// yet exceed the spool limit when v2 repeats the payload. This is a retained
// regression control, not evidence that the new path supports such rows.
func TestOwnedThreadUpdateSpoolPayloadBoundary(t *testing.T) {
	payload := append([]byte(`{"thread_id":"thread","agent_id":"lane","pid":12345,"start_time":"fixture-generation","padding":"`), bytes.Repeat([]byte("x"), 2<<20)...)
	payload = append(payload, []byte(`"}`)...)
	r := ThreadRecord{ThreadID: "thread", Agent: "lane", Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Payload: payload, Host: "host"}
	encode := func(arg any) []byte {
		t.Helper()
		raw, err := json.Marshal(arg)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(wireRequest{Args: []json.RawMessage{raw}})
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	store, err := OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if applied, err := store.UpsertThreadCAS(r); err != nil || !applied {
		t.Fatalf("seed admitted row: %v %v", applied, err)
	}
	stored, err := store.GetThreadRecord(r.ThreadID)
	if err != nil || !bytes.Equal(stored.Payload, payload) {
		t.Fatalf("read admitted row: %v", err)
	}
	if !json.Valid(stored.Payload) {
		t.Fatal("fixture is not a readable JSON payload")
	}
	old := encode(r)
	r.UpdateOnlyAgent = "lane"
	r.Expected = threadSnapshot(r)
	next := encode([]any{"thread-owned-update.v2", r})
	if len(old) >= spoolMaxBody || len(next) <= spoolMaxBody {
		t.Fatalf("fixture did not straddle spool boundary: old=%d v2=%d limit=%d", len(old), len(next), spoolMaxBody)
	}
	req, err := http.NewRequest(http.MethodPost, "http://example.invalid/v1/call/UpsertThreadCAS", bytes.NewReader(next))
	if err != nil {
		t.Fatal(err)
	}
	transport := &spoolTransport{root: t.TempDir(), wait: time.Second}
	if _, err := transport.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "request body over") {
		t.Fatalf("spool did not refuse v2 body: %v", err)
	}
	t.Logf("legacy wire %d bytes; v2 wire %d bytes; spool limit %d bytes", len(old), len(next), spoolMaxBody)
}
