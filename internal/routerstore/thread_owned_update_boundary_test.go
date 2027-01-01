package routerstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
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
	// Reconstruct the superseded full-payload version for its negative control.
	legacyV2 := map[string]any{"ThreadID": r.ThreadID, "Agent": r.Agent, "Status": r.Status, "LastSeenAt": r.LastSeenAt, "Payload": r.Payload, "Host": r.Host, "UpdateOnlyAgent": r.Agent, "Expected": map[string]any{"Status": r.Status, "LastSeenAt": r.LastSeenAt, "Payload": r.Payload, "Host": r.Host}}
	next := encode([]any{"thread-owned-update.v2", legacyV2})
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

// Exercises actual RemoteStore -> spool request file -> relay -> service ->
// SQLite, including an incompressible 2 MiB JSON string and a re-read.
func TestOwnedThreadUpdateLargePayloadThroughSpool(t *testing.T) {
	t.Setenv("SIRSI_AGENT_ID", "bounded-lane")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(EnvCloudHost, "")
	t.Setenv(EnvUseMachineIDHost, "")
	backend, err := OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	h, err := Handler(backend, ServerOptions{Token: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	svc := httptest.NewServer(h)
	defer svc.Close()
	spool := t.TempDir()
	relay := &Relay{Spool: spool, Base: svc.URL, Token: "fixture-token", Log: discardLog(), Client: svc.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- relay.Serve(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fixture relay did not stop")
		}
	}()
	rs := NewMemoryOnlyRemoteStore("spool://"+spool, "")
	defer rs.Close()
	// Random bytes encoded as base64 form an unpredictable 2 MiB JSON string.
	raw := make([]byte, 3*(2<<20)/4)
	random := rand.New(rand.NewSource(20270101))
	if _, err := random.Read(raw); err != nil {
		t.Fatal(err)
	}
	randomText := base64.StdEncoding.EncodeToString(raw)
	payload, err := json.Marshal(map[string]any{"thread_id": "bounded-thread", "agent_id": "bounded-lane", "answer_role": false, "extension": randomText})
	if err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	original := ThreadRecord{ThreadID: "bounded-thread", Agent: "bounded-lane", Host: host, Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Payload: payload}
	if ok, err := backend.UpsertThreadCAS(original); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	observed, err := rs.GetThreadRecord(original.ThreadID)
	if err != nil || !bytes.Equal(observed.Payload, payload) {
		t.Fatalf("spool read: %v", err)
	}
	next := observed
	next.UpdateOnlyAgent = observed.Agent
	next.Expected = SnapshotThread(observed)
	next.LastSeenAt = "2026-01-01T00:00:01Z"
	var object map[string]json.RawMessage
	if err := json.Unmarshal(observed.Payload, &object); err != nil {
		t.Fatal(err)
	}
	object["answer_role"] = json.RawMessage(`true`)
	next.Payload, err = json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	arg, err := json.Marshal([]any{"thread-owned-update.v4", compact})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(wireRequest{Args: []json.RawMessage{arg}})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) >= spoolMaxBody {
		t.Fatalf("v4 request exceeds spool limit: %d >= %d", len(body), spoolMaxBody)
	}
	if ok, err := rs.UpsertThreadCAS(next); err != nil || !ok {
		t.Fatalf("spool v4 update: %v %v", ok, err)
	}
	after, err := rs.GetThreadRecord(original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(after.Payload, &got); err != nil {
		t.Fatal(err)
	}
	if string(got["answer_role"]) != "true" || !bytes.Equal(got["extension"], object["extension"]) {
		t.Fatal("mutation lost unknown payload field")
	}
	t.Logf("payload=%d bytes; v4 request=%d bytes; spool request limit=%d", len(payload), len(body), spoolMaxBody)
}

// Fixed-size metadata still consumes wire bytes. Keep a near-ceiling control so
// a 2 MiB success is never mistaken for parity over the entire prior range.
func TestOwnedThreadUpdateV3NearSpoolCeiling(t *testing.T) {
	encode := func(arg any) []byte {
		t.Helper()
		b, err := json.Marshal(arg)
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(wireRequest{Args: []json.RawMessage{b}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	record := ThreadRecord{ThreadID: "thread", Agent: "lane", Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Host: "host", Payload: []byte(`{"x":""}`)}
	base := len(encode(record))
	padding := ((spoolMaxBody - base) / 4) * 3
	record.Payload = append([]byte(`{"x":"`), bytes.Repeat([]byte("x"), padding)...)
	record.Payload = append(record.Payload, []byte(`"}`)...)
	old := encode(record)
	if len(old) > spoolMaxBody {
		t.Fatalf("legacy fixture exceeded ceiling: %d", len(old))
	}
	next := record
	next.UpdateOnlyAgent = record.Agent
	next.Expected = SnapshotThread(record)
	body := encode([]any{"thread-owned-update.v3", next})
	if len(body) <= spoolMaxBody {
		t.Fatalf("near-limit fixture failed to expose overhead: old=%d v3=%d limit=%d", len(old), len(body), spoolMaxBody)
	}
	req, err := http.NewRequest(http.MethodPost, "http://example.invalid/v1/call/UpsertThreadCAS", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	tr := &spoolTransport{root: t.TempDir(), wait: time.Second}
	if _, err := tr.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "request body over") {
		t.Fatalf("near-limit v3 not refused: %v", err)
	}
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	v4 := encode([]any{"thread-owned-update.v4", compact})
	if len(v4) > spoolMaxBody {
		t.Fatalf("v4 fails original exact legacy boundary: %d > %d", len(v4), spoolMaxBody)
	}
	var decoded ThreadRecord
	arg, err := json.Marshal([]any{"thread-owned-update.v4", compact})
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeThreadCASArgument(arg, &decoded); err != nil || !bytes.Equal(decoded.Payload, record.Payload) {
		t.Fatalf("v4 changed original boundary payload: %v", err)
	}
	t.Logf("legacy=%d v3=%d v4=%d spool limit=%d", len(old), len(body), len(v4), spoolMaxBody)
}

// Both mutations cross the real spool and service. First prove that the old
// request is accepted at exactly 4 MiB; then apply the same high-entropy row
// with v4 while preserving its full payload and observed-row fence.
func TestOwnedThreadUpdateV4LegacySpoolCeiling(t *testing.T) {
	t.Setenv("SIRSI_AGENT_ID", "ceiling-lane")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(EnvCloudHost, "")
	t.Setenv(EnvUseMachineIDHost, "")
	backend, err := OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	handler, err := Handler(backend, ServerOptions{Token: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	svc := httptest.NewServer(handler)
	defer svc.Close()
	spool := t.TempDir()
	relay := &Relay{Spool: spool, Base: svc.URL, Token: "fixture-token", Log: discardLog(), Client: svc.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- relay.Serve(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fixture relay did not stop")
		}
	}()
	rs := NewMemoryOnlyRemoteStore("spool://"+spool, "")
	defer rs.Close()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	record := ThreadRecord{ThreadID: "ceiling-thread", Agent: "ceiling-lane", Host: host, Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Payload: []byte(`{"opaque":""}`)}
	encode := func(arg any) []byte {
		t.Helper()
		raw, err := json.Marshal(arg)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(wireRequest{Args: []json.RawMessage{raw}})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	// One-byte ID adjustments make the legacy body exactly the documented limit.
	for len(encode(record))%4 != spoolMaxBody%4 {
		record.ThreadID += "x"
	}
	base := len(encode(record))
	padding := ((spoolMaxBody - base) / 4) * 3
	source := make([]byte, 3*((padding+3)/4))
	if _, err := rand.New(rand.NewSource(20270102)).Read(source); err != nil {
		t.Fatal(err)
	}
	randomText := base64.StdEncoding.EncodeToString(source)[:padding]
	record.Payload = []byte(`{"opaque":"` + randomText + `"}`)
	if n := len(encode(record)); n != spoolMaxBody {
		t.Fatalf("legacy fixture=%d want=%d", n, spoolMaxBody)
	}
	if ok, err := backend.UpsertThreadCAS(record); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	old := record
	old.LastSeenAt = "2026-01-01T00:00:01Z"
	if ok, err := rs.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatalf("legacy exact-ceiling spool update: %v %v", ok, err)
	}
	observed, err := rs.GetThreadRecord(record.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(observed.Payload, record.Payload) {
		t.Fatal("legacy update changed payload")
	}
	next := observed
	next.UpdateOnlyAgent = observed.Agent
	next.Expected = SnapshotThread(observed)
	next.LastSeenAt = "2026-01-01T00:00:02Z"
	compact, err := compactOwnedThread(next)
	if err != nil {
		t.Fatal(err)
	}
	v4 := encode([]any{"thread-owned-update.v4", compact})
	if len(v4) > spoolMaxBody {
		t.Fatalf("v4 exceeds spool limit: %d", len(v4))
	}
	if ok, err := rs.UpsertThreadCAS(next); err != nil || !ok {
		t.Fatalf("v4 exact-ceiling spool update: %v %v", ok, err)
	}
	final, err := rs.GetThreadRecord(record.ThreadID)
	if err != nil || !bytes.Equal(final.Payload, record.Payload) || final.LastSeenAt != next.LastSeenAt {
		t.Fatalf("v4 lost payload or update: %v", err)
	}
	t.Logf("legacy request=%d v4 request=%d spool limit=%d payload=%d", len(encode(old)), len(v4), spoolMaxBody, len(record.Payload))
}
