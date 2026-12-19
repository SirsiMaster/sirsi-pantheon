package routerstore

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// adoptCounter counts the two registry reads a service call can make.
type adoptCounter struct {
	Store
	full, live atomic.Int32
}

func (c *adoptCounter) ListThreads() ([]ThreadRecord, error) {
	c.full.Add(1)
	return c.Store.ListThreads()
}

func (c *adoptCounter) ListNonTerminalThreads() ([]ThreadRecord, error) {
	c.live.Add(1)
	return c.Store.ListNonTerminalThreads()
}

// adoptFixture serves a registry holding the dispatcher's env thread, the session's own live thread, and
// terminal history that also names the session, and returns a client bound the way an inherited env is.
func adoptFixture(t *testing.T) (*adoptCounter, *RemoteStore) {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	counter := &adoptCounter{Store: backend}
	h, err := Handler(counter, ServerOptions{Token: "t0k", MaxWait: 3 * time.Second})
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(AudienceTS) }
	if err := backend.UpsertThreads([]ThreadRecord{
		{ThreadID: "thr-env", Agent: "lane-a", Host: "h1", Status: "active", LastSeenAt: at(-time.Hour), Payload: []byte(`{"session_id":"dispatcher"}`)},
		{ThreadID: "thr-own", Agent: "lane-a", Host: "h1", Status: "active", LastSeenAt: at(-time.Minute), Payload: []byte(`{"session_id":"sess-1"}`)},
		{ThreadID: "thr-closed", Agent: "lane-a", Host: "h1", Status: "closed", LastSeenAt: at(-time.Second), Payload: []byte(`{"session_id":"sess-1"}`)},
		{ThreadID: "thr-reaped", Agent: "lane-a", Host: "h1", Status: "reaped", LastSeenAt: at(-time.Second), Payload: []byte(`{"session_id":"sess-1"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	rs := NewRemoteStore(srv.URL, "t0k")
	rs.sessionDir = ""
	rs.host, rs.agent, rs.threadID, rs.sessionHint = "h1", "lane-a", "thr-env", "sess-1"
	return counter, rs
}

// Every process that mints a session under an inherited env thread (sirsi mcp, router pull, router ledger,
// any CLI call in a Claude session) looks up the thread its own provider session registered. That lookup
// only accepts active/idle/blocked rows, so it must read the live set, not the whole history.
func TestAdoptActualThreadReadsLiveRowsNotHistory(t *testing.T) {
	counter, rs := adoptFixture(t)
	rs.adoptActualThread(context.Background())
	if rs.threadID != "thr-own" {
		t.Fatalf("adopted %q, want the session's own live thread thr-own (never a terminal row)", rs.threadID)
	}
	if full, live := counter.full.Load(), counter.live.Load(); full != 0 || live != 1 {
		t.Fatalf("lookup read full=%d live=%d, want 0 full and 1 live", full, live)
	}
}

// A service that predates ListNonTerminalThreads falls back to the full read for the same answer; any other
// failure keeps the env thread and reads nothing wider.
func TestAdoptActualThreadFallsBackOnlyOnUnknownMethod(t *testing.T) {
	counter, rs := adoptFixture(t)
	notServed["ListNonTerminalThreads"] = true
	t.Cleanup(func() { delete(notServed, "ListNonTerminalThreads") })
	rs.adoptActualThread(context.Background())
	if rs.threadID != "thr-own" {
		t.Fatalf("old service: adopted %q, want thr-own", rs.threadID)
	}
	if full := counter.full.Load(); full != 1 {
		t.Fatalf("old service: full reads = %d, want exactly 1", full)
	}

	counter, rs = adoptFixture(t)
	rs.token = "not-the-token"
	rs.adoptActualThread(context.Background())
	if rs.threadID != "thr-env" {
		t.Fatalf("auth failure changed the thread to %q", rs.threadID)
	}
	if full := counter.full.Load(); full != 0 {
		t.Fatalf("auth failure fell back to the whole history (%d reads)", full)
	}
}
