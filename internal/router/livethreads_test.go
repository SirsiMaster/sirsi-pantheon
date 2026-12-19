package router

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// threadListCounter counts the two registry reads a service call can make.
type threadListCounter struct {
	routerstore.Store
	full, live, since atomic.Int32
	sinceErr          error        // when set, ListThreadsSince fails with it (an old or broken service)
	headers, hdrRows  atomic.Int32 // ListSinceHeaders calls and the rows they returned
}

func (c *threadListCounter) ListSinceHeaders(ctx context.Context, since string) ([]routerstore.Item, error) {
	c.headers.Add(1)
	rows, err := c.Store.ListSinceHeaders(ctx, since)
	c.hdrRows.Add(int32(len(rows)))
	return rows, err
}

func (c *threadListCounter) ListThreadsSince(since string) ([]routerstore.ThreadRecord, error) {
	c.since.Add(1)
	if c.sinceErr != nil {
		return nil, c.sinceErr
	}
	return c.Store.ListThreadsSince(since)
}

func (c *threadListCounter) ListThreads() ([]routerstore.ThreadRecord, error) {
	c.full.Add(1)
	return c.Store.ListThreads()
}

func (c *threadListCounter) ListNonTerminalThreads() ([]routerstore.ThreadRecord, error) {
	c.live.Add(1)
	return c.Store.ListNonTerminalThreads()
}

// liveThreadFixture serves a registry holding one fresh attended session plus closed and reaped history,
// and points this process at it.
func liveThreadFixture(t *testing.T) (*threadListCounter, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", "")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inner.Close() })
	counter := &threadListCounter{Store: inner}
	h, err := routerstore.Handler(counter, routerstore.ServerOptions{Token: "fixture-admin", MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv("SIRSI_ROUTER_URL", srv.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-admin")
	root := t.TempDir()
	now := time.Now().UTC()
	for _, th := range []*Thread{
		{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", Status: ThreadStatusActive, SessionID: "s1", StartedAt: now, LastSeenAt: now},
		{ThreadID: "thr-closed", AgentID: "lane-a", Surface: "claude", Status: ThreadStatusClosed, SessionID: "s2", StartedAt: now, LastSeenAt: now},
		{ThreadID: "thr-reaped", AgentID: "lane-b", Surface: "claude", Status: ThreadStatusReaped, SessionID: "s3", StartedAt: now, LastSeenAt: now},
	} {
		if _, err := RegisterThread(root, th); err != nil {
			t.Fatalf("seed %s: %v", th.ThreadID, err)
		}
	}
	counter.full.Store(0)
	counter.live.Store(0)
	return counter, root
}

// Each periodic reader must fetch the live registry only: zero whole-history ListThreads calls, same answer.
func TestPeriodicThreadReadersSkipTerminalHistory(t *testing.T) {
	counter, root := liveThreadFixture(t)

	if !AttendedSessionLive(root, "lane-a") {
		t.Fatal("AttendedSessionLive: lane-a has a fresh attended session")
	}
	if AttendedSessionLive(root, "lane-b") {
		t.Fatal("AttendedSessionLive: lane-b only has a reaped record")
	}
	if got := RunCensus(root, nil); len(got) != 0 {
		t.Fatalf("RunCensus: %v", got)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("periodic readers listed the whole thread history %d times, want 0", n)
	}
	if counter.live.Load() == 0 {
		t.Fatal("periodic readers never used the live-thread read")
	}
}

func TestLiveThreadRegistryIsReadOnlyAndOmitsTerminal(t *testing.T) {
	counter, root := liveThreadFixture(t)
	reg, err := LoadLiveThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Threads["thr-live"] == nil || reg.Threads["thr-closed"] != nil || reg.Threads["thr-reaped"] != nil {
		t.Fatalf("live registry has the wrong rows: %v", reg.Threads)
	}
	// Saving it would delete every absent terminal row; it must refuse.
	if err := SaveThreadRegistry(root, reg); err == nil {
		t.Fatal("a live-only registry must not be savable")
	}
	// The full loader still returns the history for the callers that need it.
	full, err := LoadThreadRegistry(root)
	if err != nil || full.Threads["thr-closed"] == nil {
		t.Fatalf("LoadThreadRegistry lost history: %v", err)
	}
	if counter.full.Load() == 0 {
		t.Fatal("LoadThreadRegistry no longer reads the full history")
	}
}
