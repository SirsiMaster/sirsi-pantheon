package routerstore

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

type heldReleaseEdge struct {
	down      bool
	forwarded int
	body      []byte
	headers   http.Header
	result    []byte
	upstream  http.RoundTripper
}

func (e *heldReleaseEdge) RoundTrip(req *http.Request) (*http.Response, error) {
	if e.down {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	e.forwarded++
	e.body, e.headers = body, req.Header.Clone()
	resp, err := e.upstream.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	e.result, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(e.result))
	return resp, nil
}

func TestHeldObservedReleaseMayApplyAfterUnchangedRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(EnvUseMachineIDHost, "")
	t.Setenv(EnvCloudHost, "")
	backend, err := OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	const host, agent, thread = "fixture-host", "fixture-agent", "held-release"
	seen := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	prior := quarantineRecord(t, thread, agent, host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatalf("seed quarantine: ok=%v err=%v", ok, err)
	}
	prior, err = backend.GetThreadRecord(thread)
	if err != nil {
		t.Fatal(err)
	}
	candidate := ThreadRecord{
		ThreadID: thread, Agent: agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload:         orphanPayload(t, thread, agent, host, "active", seen, nil, nil),
		ReleaseExpected: threadReleaseExpected(prior),
	}
	handler, err := Handler(backend, ServerOptions{Token: "synthetic-relay-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	spool := t.TempDir()
	rs := newRemoteStore("spool://"+spool, "", &callerBinding{agent: agent})
	rs.host, rs.runtime, rs.sessionDir = host, "fixture-runtime", ""
	rs.session, err = backend.MintSession(host, agent, rs.runtime)
	if err != nil {
		t.Fatal(err)
	}
	rs.perCall = 8 * time.Second
	edge := &heldReleaseEdge{down: true, upstream: &http.Transport{Proxy: nil}}
	relay := &Relay{Spool: spool, Base: server.URL, Token: "synthetic-relay-token", Client: &http.Client{Transport: edge}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	type result struct {
		applied bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		applied, err := rs.UpsertThreadCAS(candidate)
		done <- result{applied, err}
	}()
	requestPattern := filepath.Join(spool, agent, "req", "*.json")
	deadline := time.Now().Add(5 * time.Second)
	var requests []string
	for time.Now().Before(deadline) {
		requests, err = filepath.Glob(requestPattern)
		if err != nil || len(requests) != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || len(requests) != 1 {
		t.Fatalf("expected one published request: count=%d err=%v", len(requests), err)
	}
	relay.serveOnce() // The down edge holds the original envelope in outbox.
	select {
	case got := <-done:
		if got.applied || got.err == nil || !strings.Contains(got.err.Error(), "QUEUED_FOR_RETRY") {
			t.Fatalf("expected queued release: applied=%v err=%v", got.applied, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive queued response")
	}
	heldPath := filepath.Join(spool, agent, "outbox", filepath.Base(requests[0]))
	raw, err := os.ReadFile(heldPath)
	if err != nil {
		t.Fatal(err)
	}
	var held spoolRequest
	if err := json.Unmarshal(raw, &held); err != nil {
		t.Fatal(err)
	}
	wantBody, err := json.Marshal(wireRequest{Args: []json.RawMessage{mustHeldReleaseArg(t, candidate)}})
	if err != nil || held.Method != "UpsertThreadCAS" || !bytes.Equal(held.Body, wantBody) {
		t.Fatalf("held request is not the original observed release: method=%s err=%v", held.Method, err)
	}
	unchanged, err := backend.GetThreadRecord(thread)
	if err != nil || !reflect.DeepEqual(unchanged, prior) || edge.forwarded != 0 {
		t.Fatalf("held release changed the row or reached service: forwarded=%d err=%v", edge.forwarded, err)
	}

	edge.down = false
	relay.serveOnce() // No new client request: forward the retained original.
	if edge.forwarded != 1 || !bytes.Equal(edge.body, held.Body) {
		t.Fatalf("original request was not forwarded exactly once: count=%d", edge.forwarded)
	}
	for k, v := range held.Headers {
		if edge.headers.Get(k) != v {
			t.Fatalf("original signed header %s changed", k)
		}
	}
	var response wireResponse
	if err := json.Unmarshal(edge.result, &response); err != nil || response.Error != nil || len(response.Result) != 1 || string(response.Result[0]) != "true" {
		t.Fatalf("service did not confirm release: err=%v", err)
	}
	after, err := backend.GetThreadRecord(thread)
	if err != nil || after.Status != "active" || !bytes.Equal(after.Payload, candidate.Payload) {
		t.Fatalf("original release did not apply: status=%s err=%v", after.Status, err)
	}
	if _, err := os.Stat(heldPath); !os.IsNotExist(err) {
		t.Fatalf("delivered request remains in outbox: err=%v", err)
	}
}

func mustHeldReleaseArg(t *testing.T, candidate ThreadRecord) json.RawMessage {
	t.Helper()
	b, err := json.Marshal([]any{"thread-release-observed.v1", candidate})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
