package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// The session hooks (`thread reconcile` at start, `thread suspend --self` at end) and the short commands lanes
// run in between must not list the whole thread history. These run the real command handlers against a
// counting store behind the real service handler.

type hookCmdFixture struct {
	counter *threadReadCounter
	inner   routerstore.Store
	root    string // .agents/idea-router
	history []string
}

func newHookCmdFixture(t *testing.T) *hookCmdFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", "")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("SIRSI_SUPERVISOR", "")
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

	repo := t.TempDir()
	root := filepath.Join(repo, ".agents", "idea-router")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	old, _ := os.Getwd()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	JsonOutput = false
	f := &hookCmdFixture{counter: counter, inner: inner, root: root}
	reg := func(th *router.Thread) {
		t.Helper()
		if _, err := router.RegisterThread(root, th); err != nil {
			t.Fatalf("seed %s: %v", th.ThreadID, err)
		}
	}
	reg(&router.Thread{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", SessionID: "s1", Status: router.ThreadStatusActive})
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("thr-hist-%02d", i)
		reg(&router.Thread{ThreadID: id, AgentID: fmt.Sprintf("lane-h%d", i%4), Surface: "claude", SessionID: fmt.Sprintf("h%d", i), Status: router.ThreadStatusClosed})
		f.history = append(f.history, id)
	}
	counter.full.Store(0)
	counter.live.Store(0)
	return f
}

func (f *hookCmdFixture) wantNoFullRead(t *testing.T, name string) {
	t.Helper()
	t.Logf("READS %-30s full=%d live=%d", name, f.counter.full.Load(), f.counter.live.Load())
	if n := f.counter.full.Load(); n != 0 {
		t.Fatalf("%s listed the whole thread history %d times, want 0", name, n)
	}
}

func (f *hookCmdFixture) historyIntact(t *testing.T) {
	t.Helper()
	for _, id := range f.history {
		rec, err := f.inner.GetThreadRecord(id)
		if err != nil || rec.Status != string(router.ThreadStatusClosed) {
			t.Fatalf("terminal row %s changed or lost: %+v %v", id, rec, err)
		}
	}
}

func TestSessionHookCommandsDoNotListThreadHistory(t *testing.T) {
	t.Run("suspend --thread", func(t *testing.T) {
		f := newHookCmdFixture(t)
		threadSuspendID, threadSuspendSelf, threadSuspendNoSync, threadSuspendPrompt = "thr-live", false, true, "session ended"
		t.Cleanup(func() { threadSuspendID, threadSuspendNoSync, threadSuspendPrompt = "", false, "" })
		if err := threadSuspendCmd.RunE(threadSuspendCmd, nil); err != nil {
			t.Fatal(err)
		}
		f.wantNoFullRead(t, "thread suspend --thread")
		rec, err := f.inner.GetThreadRecord("thr-live")
		if err != nil || rec.Status != string(router.ThreadStatusSuspended) {
			t.Fatalf("thread not suspended: %+v %v", rec, err)
		}
		f.historyIntact(t)
	})
	t.Run("close", func(t *testing.T) {
		f := newHookCmdFixture(t)
		threadCloseID = "thr-live"
		t.Cleanup(func() { threadCloseID = "" })
		if err := threadCloseCmd.RunE(threadCloseCmd, nil); err != nil {
			t.Fatal(err)
		}
		f.wantNoFullRead(t, "thread close")
		if rec, _ := f.inner.GetThreadRecord("thr-live"); rec.Status != string(router.ThreadStatusClosed) {
			t.Fatalf("thread not closed: %+v", rec)
		}
		f.historyIntact(t)
	})
	t.Run("reconcile --agent (no dirty exits)", func(t *testing.T) {
		f := newHookCmdFixture(t)
		threadReconcileAgent = "lane-a"
		t.Cleanup(func() { threadReconcileAgent = "" })
		if err := threadReconcileCmd.RunE(threadReconcileCmd, nil); err != nil {
			t.Fatal(err)
		}
		// The sweeps read the live set; the reconcile pass itself mints successors from reaped rows, so it
		// reads the live rows plus the last ReconcileReapedLookback of terminal ones, never the whole history.
		t.Logf("READS %-30s full=%d live=%d since=%d", "thread reconcile", f.counter.full.Load(), f.counter.live.Load(), f.counter.since.Load())
		if n := f.counter.full.Load(); n != 0 {
			t.Fatalf("reconcile listed the whole thread history %d times, want 0", n)
		}
		if n := f.counter.since.Load(); n != 1 {
			t.Fatalf("reconcile made %d windowed reads, want exactly 1", n)
		}
		f.historyIntact(t)
	})
	t.Run("resolveCurrentAgent sole-live-thread fallback", func(t *testing.T) {
		f := newHookCmdFixture(t)
		resolveCurrentAgent(f.root, "")
		f.wantNoFullRead(t, "resolveCurrentAgent")
		if f.counter.live.Load() == 0 {
			t.Fatal("fallback never read the live set")
		}
	})
	t.Run("resolveSelfThreadID", func(t *testing.T) {
		f := newHookCmdFixture(t)
		// The anchor lookup is process-specific; the registry read behind it is what is bounded.
		_, _ = resolveSelfThreadID(f.root)
		f.wantNoFullRead(t, "resolveSelfThreadID")
	})
	t.Run("gemma worker role readback", func(t *testing.T) {
		f := newHookCmdFixture(t)
		if _, err := router.RegisterThread(f.root, &router.Thread{ThreadID: "thr-w", AgentID: gemmaWorkerAgent, Surface: "worker", AnswerRole: true}); err != nil {
			t.Fatal(err)
		}
		f.counter.full.Store(0)
		if err := gemmaWorkerVerifyStampedAnswerRole(f.root, "thr-w"); err != nil {
			t.Fatal(err)
		}
		if err := gemmaWorkerVerifyStampedAnswerRole(f.root, "thr-live"); err == nil {
			t.Fatal("a thread without the worker identity must still be refused")
		}
		if err := gemmaWorkerVerifyStampedAnswerRole(f.root, "thr-absent"); err == nil {
			t.Fatal("an absent thread must still be refused")
		}
		f.wantNoFullRead(t, "gemma role readback")
	})
}
