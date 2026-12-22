package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func TestUnsentObservedReleaseIsNotDeliveredLater(t *testing.T) {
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
	relay.serveOnce() // Both forwards fail before reaching the service.
	select {
	case got := <-done:
		if got.applied || got.err == nil || !strings.Contains(got.err.Error(), "release not queued") {
			t.Fatalf("expected unsent release: applied=%v err=%v", got.applied, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive queued response")
	}
	heldPath := filepath.Join(spool, agent, "outbox", filepath.Base(requests[0]))
	if _, err := os.Stat(heldPath); !os.IsNotExist(err) {
		t.Fatalf("unsent release unexpectedly retained for retry: %v", err)
	}
	unchanged, err := backend.GetThreadRecord(thread)
	if err != nil || !reflect.DeepEqual(unchanged, prior) || edge.forwarded != 0 {
		t.Fatalf("held release changed the row or reached service: forwarded=%d err=%v", edge.forwarded, err)
	}

	edge.down = false
	relay.serveOnce() // Restoring connectivity must not replay the unsent release.
	after, err := backend.GetThreadRecord(thread)
	if err != nil || edge.forwarded != 0 || !reflect.DeepEqual(after, prior) {
		t.Fatalf("unsent release was replayed: forwarded=%d err=%v", edge.forwarded, err)
	}

	// A new, explicitly submitted release still works when service is reachable.
	go func() {
		applied, err := rs.UpsertThreadCAS(candidate)
		done <- result{applied, err}
	}()
	deadline = time.Now().Add(5 * time.Second)
	requests = nil
	for time.Now().Before(deadline) {
		requests, err = filepath.Glob(requestPattern)
		if err != nil || len(requests) != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || len(requests) != 1 {
		t.Fatalf("expected one new release request: count=%d err=%v", len(requests), err)
	}
	relay.serveOnce()
	select {
	case got := <-done:
		if !got.applied || got.err != nil {
			t.Fatalf("reachable release failed: applied=%v err=%v", got.applied, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive reachable release response")
	}
	after, err = backend.GetThreadRecord(thread)
	if err != nil || edge.forwarded != 1 || after.Status != "active" || !bytes.Equal(after.Payload, candidate.Payload) {
		t.Fatalf("new release not applied: forwarded=%d status=%s err=%v", edge.forwarded, after.Status, err)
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

func TestObservedReleaseQueueClassification(t *testing.T) {
	encode := func(args ...json.RawMessage) []byte {
		b, err := json.Marshal(wireRequest{Args: args})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	marked := mustHeldReleaseArg(t, ThreadRecord{ThreadID: "t"})
	for _, tc := range []struct {
		name string
		req  spoolRequest
		want bool
	}{
		{"marked", spoolRequest{Method: "UpsertThreadCAS", Body: encode(marked)}, true},
		{"other-method", spoolRequest{Method: "SendGuarded", Body: encode(marked)}, false},
		{"unversioned", spoolRequest{Method: "UpsertThreadCAS", Body: encode(json.RawMessage(`{"thread_id":"t"}`))}, false},
		{"other-version", spoolRequest{Method: "UpsertThreadCAS", Body: encode(json.RawMessage(`["thread-insert-only.v1",{}]`))}, false},
		{"extra-arg", spoolRequest{Method: "UpsertThreadCAS", Body: encode(marked, marked)}, false},
		{"bad-json", spoolRequest{Method: "UpsertThreadCAS", Body: []byte(`{`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isObservedRelease(tc.req); got != tc.want {
				t.Fatalf("isObservedRelease = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestObservedReleaseAmbiguousForwardStaysUnknown(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture unreachable")}
	readDNS := &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}
	writeDNS := &net.OpError{Op: "write", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}
	for _, tc := range []struct {
		name string
		errs []error
	}{
		{"read-nested-dns", []error{readDNS}},
		{"write-nested-dns", []error{writeDNS}},
		{"joined-outcome", []error{errors.Join(dial, errors.New("possibly sent"))}},
		{"response-lost", []error{errors.New("response lost")}},
		{"safe-dial-then-ambiguous", []error{dial, readDNS}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, lane, id := t.TempDir(), "fixture-lane", "fixture-1"
			for _, dir := range []string{"req", "res", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			body, err := json.Marshal(wireRequest{Args: []json.RawMessage{mustHeldReleaseArg(t, ThreadRecord{ThreadID: "t"})}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, lane, "req", id+".json")
			if err := writeAtomic(path, spoolRequest{Method: "UpsertThreadCAS", Body: body}, 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					if calls >= len(tc.errs) {
						t.Fatal("unexpected additional forward")
					}
					err := tc.errs[calls]
					calls++
					return nil, err
				})}}
			rl.handleOne(context.Background(), lane, path)
			raw, err := os.ReadFile(filepath.Join(root, lane, "res", id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var response spoolResponse
			if err := json.Unmarshal(raw, &response); err != nil || response.Status != http.StatusBadGateway || !strings.Contains(string(response.Body), "OUTCOME UNKNOWN") {
				t.Fatalf("expected unknown outcome: status=%d body=%s err=%v", response.Status, response.Body, err)
			}
			if calls != len(tc.errs) {
				t.Fatalf("forward count=%d, want %d", calls, len(tc.errs))
			}
			if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
				t.Fatalf("unknown request not retained in failed custody: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !os.IsNotExist(err) {
				t.Fatalf("unknown request unexpectedly queued: %v", err)
			}
		})
	}
}

// An entry already queued by an old relay remains eligible for replay. The
// new first-attempt rule does not reconcile or erase this existing custody.
func TestLegacyQueuedObservedReleaseCanStillBeForwarded(t *testing.T) {
	root, lane, id := t.TempDir(), "fixture-lane", "fixture-legacy"
	if err := os.MkdirAll(filepath.Join(root, lane, "outbox"), 0700); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(wireRequest{Args: []json.RawMessage{mustHeldReleaseArg(t, ThreadRecord{ThreadID: "t"})}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, lane, "outbox", id+".json")
	if err := writeAtomic(path, spoolRequest{Method: "UpsertThreadCAS", Body: body}, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"result":[true]}`)), Header: make(http.Header)}, nil
		})}}
	if got := rl.retryOutboxOne(context.Background(), lane, path); got != outboxDelivered || calls != 1 {
		t.Fatalf("legacy entry disposition=%v forward count=%d", got, calls)
	}
}

func TestObservedReleaseSafeRedialSucceeds(t *testing.T) {
	root, lane, id := t.TempDir(), "fixture-lane", "fixture-1"
	for _, dir := range []string{"req", "res", "inflight"} {
		if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(wireRequest{Args: []json.RawMessage{mustHeldReleaseArg(t, ThreadRecord{ThreadID: "t"})}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, lane, "req", id+".json")
	if err := writeAtomic(path, spoolRequest{Method: "UpsertThreadCAS", Body: body}, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture unreachable")}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"result":[true]}`)), Header: make(http.Header)}, nil
		})}}
	rl.handleOne(context.Background(), lane, path)
	raw, err := os.ReadFile(filepath.Join(root, lane, "res", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var response spoolResponse
	if err := json.Unmarshal(raw, &response); err != nil || response.Status != http.StatusOK || calls != 2 {
		t.Fatalf("safe redial status=%d calls=%d err=%v", response.Status, calls, err)
	}
}

func TestUnsentObservedReleaseSettlementFailureRetainsCustody(t *testing.T) {
	for _, mode := range []string{"publish", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			root, lane, id := t.TempDir(), "fixture-lane", "fixture-1"
			for _, dir := range []string{"req", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			resDir := filepath.Join(root, lane, "res")
			if mode == "publish" {
				if err := os.WriteFile(resDir, []byte("obstruction"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(resDir, 0700); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(wireRequest{Args: []json.RawMessage{mustHeldReleaseArg(t, ThreadRecord{ThreadID: "t"})}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, lane, "req", id+".json")
			if err := writeAtomic(path, spoolRequest{Method: "UpsertThreadCAS", Body: body}, 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					calls++
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture unreachable")}
				})}}
			if mode == "cleanup" {
				rl.removeInflightFn = func(string) error { return errors.New("fixture cleanup failure") }
			}
			rl.handleOne(context.Background(), lane, path)
			if calls != 2 || !rl.settlementFailed.Load() {
				t.Fatalf("calls=%d settlement debt=%v", calls, rl.settlementFailed.Load())
			}
			if _, err := os.Stat(filepath.Join(root, lane, "inflight", id+".json")); err != nil {
				t.Fatalf("inflight custody missing: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !os.IsNotExist(err) {
				t.Fatalf("release unexpectedly queued: %v", err)
			}
			if mode == "cleanup" {
				if n := rl.recoverInflight(); n != 1 {
					t.Fatalf("restart recovered %d items", n)
				}
				raw, err := os.ReadFile(filepath.Join(resDir, id+".json"))
				if err != nil {
					t.Fatal(err)
				}
				var response spoolResponse
				if err := json.Unmarshal(raw, &response); err != nil || response.Status != http.StatusBadGateway || !strings.Contains(string(response.Body), "OUTCOME UNKNOWN") {
					t.Fatalf("restart must report unknown: status=%d body=%s err=%v", response.Status, response.Body, err)
				}
				if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
					t.Fatalf("restart failed custody missing: %v", err)
				}
			}
		})
	}
}
