package main

import (
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

type threadReadCounter struct {
	routerstore.Store
	full, live, since atomic.Int32
}

func (c *threadReadCounter) ListThreadsSince(since string) ([]routerstore.ThreadRecord, error) {
	c.since.Add(1)
	return c.Store.ListThreadsSince(since)
}

func (c *threadReadCounter) ListThreads() ([]routerstore.ThreadRecord, error) {
	c.full.Add(1)
	return c.Store.ListThreads()
}

func (c *threadReadCounter) ListNonTerminalThreads() ([]routerstore.ThreadRecord, error) {
	c.live.Add(1)
	return c.Store.ListNonTerminalThreads()
}

// Plain `thread list` (the menu bar polls it) must not pull the whole thread history; --all still lists it.
func TestThreadListReadsLiveRegistryUnlessAll(t *testing.T) {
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
	counter := &threadReadCounter{Store: inner}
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
	for _, th := range []*router.Thread{
		{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", Status: router.ThreadStatusActive, SessionID: "s1", StartedAt: now, LastSeenAt: now},
		{ThreadID: "thr-closed", AgentID: "lane-a", Surface: "claude", Status: router.ThreadStatusClosed, SessionID: "s2", StartedAt: now, LastSeenAt: now},
		{ThreadID: "thr-reaped", AgentID: "lane-b", Surface: "claude", Status: router.ThreadStatusReaped, SessionID: "s3", StartedAt: now, LastSeenAt: now},
	} {
		if _, err := router.RegisterThread(root, th); err != nil {
			t.Fatalf("seed %s: %v", th.ThreadID, err)
		}
	}
	counter.full.Store(0)
	counter.live.Store(0)

	reg, err := loadThreadListRegistry(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("plain thread list made %d ListThreads calls, want 0", n)
	}
	if len(reg.Threads) != 1 || reg.Threads["thr-live"] == nil {
		t.Fatalf("plain thread list rows = %v, want only thr-live", reg.Threads)
	}

	all, err := loadThreadListRegistry(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if all.Threads["thr-closed"] == nil || all.Threads["thr-reaped"] == nil || all.Threads["thr-live"] == nil {
		t.Fatalf("--all must still list terminal rows, got %v", all.Threads)
	}
}
