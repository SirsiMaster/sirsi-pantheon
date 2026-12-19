package router

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// The short-lived commands lanes run around a session (register, heartbeat, close, suspend, reconcile, the
// sweeps, wake-loop start) used to list the whole thread history (~7 MB, ~10 MB on the spool) once or
// several times per run. These tests pin the read count of each against a counting store behind the real
// handler, and prove the terminal history is never altered by a command that stopped reading it.

type hookFixture struct {
	counter *threadListCounter
	inner   routerstore.Store
	root    string
	history map[string]routerstore.ThreadRecord // every terminal row as seeded
	liveRow routerstore.ThreadRecord            // the untouched live row
}

func seedHookRow(t *testing.T, inner routerstore.Store, th *Thread) {
	t.Helper()
	if th.StartedAt.IsZero() {
		th.StartedAt = th.LastSeenAt
	}
	if th.MachineID == "" {
		th.MachineID = MachineID()
	}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := inner.UpsertThreadCAS(recs[0])
	if err != nil || !ok {
		t.Fatalf("seed %s: applied=%v err=%v", th.ThreadID, ok, err)
	}
}

// newHookFixture serves one fresh live thread (thr-live), one phantom-PID active row gone quiet for 2h
// (thr-phantom, which the dead-PID sweep reaps), and 40 closed/reaped history rows.
func newHookFixture(t *testing.T, extra ...*Thread) *hookFixture {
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

	now := time.Now().UTC()
	seedHookRow(t, inner, &Thread{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", Status: ThreadStatusActive, SessionID: "s1", LastSeenAt: now})
	seedHookRow(t, inner, &Thread{ThreadID: "thr-phantom", AgentID: "lane-x", Surface: "claude", Status: ThreadStatusActive, LastSeenAt: now.Add(-2 * time.Hour)}) // no session id: not an attended registration, so the sweep may reap it
	for i := 0; i < 40; i++ {
		st := ThreadStatusClosed
		if i%2 == 1 {
			st = ThreadStatusReaped
		}
		// Recent enough that no compaction pass would drop them (TerminalRetention is 3 days).
		seedHookRow(t, inner, &Thread{ThreadID: fmt.Sprintf("thr-hist-%02d", i), AgentID: fmt.Sprintf("lane-h%d", i%5), Surface: "claude", Status: st, SessionID: fmt.Sprintf("h%d", i), LastSeenAt: now.Add(-time.Duration(i+1) * time.Minute)})
	}
	for _, th := range extra {
		seedHookRow(t, inner, th)
	}
	f := &hookFixture{counter: counter, inner: inner, root: t.TempDir(), history: map[string]routerstore.ThreadRecord{}}
	all, err := inner.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.Status == string(ThreadStatusClosed) || r.Status == string(ThreadStatusReaped) {
			f.history[r.ThreadID] = r
		}
		if r.ThreadID == "thr-live" {
			f.liveRow = r
		}
	}
	counter.full.Store(0)
	counter.live.Store(0)
	return f
}

// historyIntact fails if any seeded terminal row was deleted or rewritten.
func (f *hookFixture) historyIntact(t *testing.T) {
	t.Helper()
	for id, before := range f.history {
		got, err := f.inner.GetThreadRecord(id)
		if err != nil {
			t.Fatalf("terminal row %s lost: %v", id, err)
		}
		if got.Status != before.Status || got.LastSeenAt != before.LastSeenAt || !bytes.Equal(got.Payload, before.Payload) {
			t.Fatalf("terminal row %s was rewritten", id)
		}
	}
}

func (f *hookFixture) status(t *testing.T, id string) string {
	t.Helper()
	r, err := f.inner.GetThreadRecord(id)
	if err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return r.Status
}

func (f *hookFixture) wantFull(t *testing.T, name string, want int) {
	t.Helper()
	got := int(f.counter.full.Load())
	t.Logf("READS %-28s full=%d live=%d (bound %d)", name, got, f.counter.live.Load(), want)
	if got > want {
		t.Fatalf("%s listed the whole thread history %d times, want at most %d", name, got, want)
	}
}

func TestHookReadCounts(t *testing.T) {
	t.Run("register_unpinned_new_session", func(t *testing.T) {
		f := newHookFixture(t)
		// Unpinned registration is the session/PID reuse scan, which adopts only live rows: no history read.
		// (Compaction of old terminal rows moved to the daily thread-compaction duty.)
		out, err := RegisterThread(f.root, &Thread{AgentID: "lane-n", Surface: "claude", SessionID: "sess-new"})
		if err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "register unpinned", 0)
		if out.ThreadID == "" || f.status(t, out.ThreadID) != "active" {
			t.Fatalf("registration did not persist: %+v", out)
		}
		f.historyIntact(t)
	})
	t.Run("register_pinned", func(t *testing.T) {
		f := newHookFixture(t)
		if _, err := RegisterThread(f.root, &Thread{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "register pinned", 0)
		// A pinned id for another lane is still refused on the one-row path.
		if _, err := RegisterThread(f.root, &Thread{ThreadID: "thr-live", AgentID: "lane-b", Surface: "claude", SessionID: "s1"}); err == nil {
			t.Fatal("cross-lane adoption of a pinned thread must be refused")
		}
		// A new pinned id is created.
		if _, err := RegisterThread(f.root, &Thread{ThreadID: "thr-fresh", AgentID: "lane-n", Surface: "claude", SessionID: "sn"}); err != nil {
			t.Fatal(err)
		}
		if f.status(t, "thr-fresh") != "active" {
			t.Fatal("new pinned thread not persisted")
		}
		f.wantFull(t, "register pinned (+new id)", 0)
		f.historyIntact(t)
	})
	t.Run("heartbeat_close_suspend", func(t *testing.T) {
		f := newHookFixture(t)
		if _, err := Heartbeat(f.root, "thr-live", HeartbeatUpdate{}); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "heartbeat", 0)
		if _, err := SuspendThread(f.root, "thr-live", &SuspendPayload{ResumePrompt: "session ended"}); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "suspend", 0)
		if f.status(t, "thr-live") != "suspended" {
			t.Fatal("suspend did not persist")
		}
		if _, err := CloseThread(f.root, "thr-phantom"); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "close", 0)
		if f.status(t, "thr-phantom") != "closed" {
			t.Fatal("close did not persist")
		}
		f.historyIntact(t)
	})
	t.Run("sweeps_reap_dead_and_stray", func(t *testing.T) {
		pid := os.Getpid()
		f := newHookFixture(t,
			&Thread{ThreadID: "thr-anchor", AgentID: "lane-w", Surface: "worker", Status: ThreadStatusActive, PID: pid, StartTime: PIDStartTimeOf(pid), LastSeenAt: time.Now().UTC()},
			&Thread{ThreadID: "thr-sibling", AgentID: "lane-w", Surface: "worker", Status: ThreadStatusActive, LastSeenAt: time.Now().UTC().Add(-time.Second)}, // fresh phantom: not dead, but superseded by the live anchor
		)
		dead, err := ReapDeadThreads(f.root)
		if err != nil || len(dead) != 1 || dead[0].ThreadID != "thr-phantom" {
			t.Fatalf("ReapDeadThreads = %v, %v; want only thr-phantom", dead, err)
		}
		stray, err := ReapStrayThreads(f.root)
		if err != nil || len(stray) != 1 || stray[0].ThreadID != "thr-sibling" {
			t.Fatalf("ReapStrayThreads = %v, %v; want only thr-sibling", stray, err)
		}
		f.wantFull(t, "reap dead + stray", 0)
		if f.counter.live.Load() == 0 {
			t.Fatal("sweeps never used the live read")
		}
		if f.status(t, "thr-phantom") != "reaped" || f.status(t, "thr-sibling") != "closed" {
			t.Fatal("sweep results were not persisted")
		}
		if got, _ := f.inner.GetThreadRecord("thr-live"); !bytes.Equal(got.Payload, f.liveRow.Payload) {
			t.Fatal("an unrelated live row was rewritten by the sweeps")
		}
		if f.status(t, "thr-anchor") != "active" {
			t.Fatal("the live anchor must survive")
		}
		f.historyIntact(t)
	})
	t.Run("reconcile_flow", func(t *testing.T) {
		// A reaped row inside the 24h lookback with no successor, and one that already has a successor.
		now := time.Now().UTC()
		f := newHookFixture(t,
			&Thread{ThreadID: "thr-reaped-new", AgentID: "lane-x", Surface: "claude", Status: ThreadStatusReaped, LastSeenAt: now.Add(-time.Hour)},
			&Thread{ThreadID: "thr-reaped-done", AgentID: "lane-x", Surface: "claude", Status: ThreadStatusReaped, LastSeenAt: now.Add(-time.Hour)},
			&Thread{ThreadID: "thr-successor", AgentID: "lane-x", Surface: "claude", Status: ThreadStatusActive, ReapedFrom: "thr-reaped-done", LastSeenAt: now},
		)
		for _, f2 := range []func(string) ([]ReapedThread, error){ReapDeadThreads, ReapStrayThreads} { // what `thread reconcile` runs first
			if _, err := f2(f.root); err != nil {
				t.Fatal(err)
			}
		}
		reg, err := LoadThreadRegistrySince(f.root, time.Now().Add(-ReconcileReapedLookback)) // reconcile mints successors from recent reaped rows
		if err != nil {
			t.Fatal(err)
		}
		retro := func(*Thread) (*SuspendPayload, bool) { return &SuspendPayload{}, true }
		outcomes := ReconcileExits(reg, "", "lane-x", time.Now().UTC(), DefaultThreadStaleAfter, retro)
		minted := map[string]bool{}
		for _, o := range outcomes {
			if o.Action == ReconcileMintedSuccessor {
				minted[o.ThreadID] = true
			}
		}
		// thr-phantom was reaped by the sweep just above, so it also needs a successor; thr-reaped-done must not.
		if len(minted) != 2 || !minted["thr-reaped-new"] || !minted["thr-phantom"] || minted["thr-reaped-done"] {
			t.Fatalf("reconcile minted for %v, want thr-reaped-new and thr-phantom only", minted)
		}
		if err := SaveThreadRegistry(f.root, reg); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "reconcile (sweeps+load)", 0)
		f.historyIntact(t)
	})
	t.Run("wake_loop_start_writes", func(t *testing.T) {
		pid := os.Getpid()
		f := newHookFixture(t, &Thread{ThreadID: "thr-wake", AgentID: "lane-w", Surface: "worker", WakeMechanism: WakeLaunchAgent, Status: ThreadStatusActive, PID: pid, StartTime: PIDStartTimeOf(pid), LastSeenAt: time.Now().UTC().Add(-time.Minute)})
		adopted, err := adoptWorkerThread(f.root, "lane-w", pid)
		if err != nil || adopted == nil || adopted.ThreadID != "thr-wake" {
			t.Fatalf("adoptWorkerThread = %+v, %v", adopted, err)
		}
		f.wantFull(t, "adoptWorkerThread", 0)
		if err := setThreadConsumerCapable(f.root, "thr-wake", true); err != nil {
			t.Fatal(err)
		}
		if err := setThreadAnswerRole(f.root, "thr-wake", true); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "setThreadFields x2", 0)
		rec, err := f.inner.GetThreadRecord("thr-wake")
		if err != nil || !strings.Contains(string(rec.Payload), `"consumer_capable":true`) || !strings.Contains(string(rec.Payload), `"answer_role":true`) {
			t.Fatalf("fields not persisted: %s %v", rec.Payload, err)
		}
		if err := setThreadConsumerCapable(f.root, "thr-nope", true); err == nil {
			t.Fatal("an unknown thread must still error")
		}
		f.historyIntact(t)
	})
	t.Run("supervisor_duties", func(t *testing.T) {
		f := newHookFixture(t)
		if err := RunStaleThreadReconcileDuty(f.root, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "stale-thread-reconcile duty", 0)
		if f.status(t, "thr-phantom") != "reaped" {
			t.Fatal("duty did not reap the dead phantom")
		}
		changes, err := QuarantineThreads(f.root, "", time.Minute, "t", "r", false)
		if err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "quarantine sweep", 0)
		_ = changes
		if f.status(t, "thr-live") != "active" {
			t.Fatal("a fresh row must not be quarantined")
		}
		f.historyIntact(t)
	})
	t.Run("quarantine_parks_and_single_refusals", func(t *testing.T) {
		// Fresh heartbeat is irrelevant here: a quiet live row (PID 0) is parked, history untouched.
		f := newHookFixture(t)
		changes, err := QuarantineThreads(f.root, "", time.Minute, "t", "r", false)
		if err != nil {
			t.Fatal(err)
		}
		parked := map[string]bool{}
		for _, c := range changes {
			if c.Action == QuarantineActionQuarantined {
				parked[c.ThreadID] = true
			}
		}
		if !parked["thr-phantom"] || f.status(t, "thr-phantom") != "quarantined" {
			t.Fatalf("quiet live row not parked: %v", parked)
		}
		f.wantFull(t, "quarantine park", 0)
		_, err = QuarantineThreads(f.root, "thr-hist-00", time.Minute, "t", "r", true)
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("a terminal target must be refused by name, got %v", err)
		}
		_, err = QuarantineThreads(f.root, "thr-missing", time.Minute, "t", "r", true)
		if err == nil || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("an unknown target must be refused, got %v", err)
		}
		f.wantFull(t, "quarantine single refusals", 0)
		f.historyIntact(t)
	})
	t.Run("resident_consumer_check", func(t *testing.T) {
		f := newHookFixture(t, &Thread{ThreadID: "thr-res", AgentID: "lane-r", Surface: "worker", Status: ThreadStatusActive, ConsumerCapable: true, LastSeenAt: time.Now().UTC()})
		if ok, why := residentConsumerThread(f.root, "lane-r", time.Now()); !ok {
			t.Fatalf("a fresh consumer-capable resident must be credited: %s", why)
		}
		if ok, _ := residentConsumerThread(f.root, "lane-h0", time.Now()); ok {
			t.Fatal("a lane with only terminal rows must not be credited")
		}
		f.wantFull(t, "residentConsumerThread", 0)
	})
}

// With no live rows at all the sweeps fall back to the full read, so the one-time legacy import (which only
// happens when the store holds nothing) behaves as before.
func TestSweepWithEmptyLiveSetFallsBackToFullRead(t *testing.T) {
	counter, root := liveThreadFixture(t) // thr-live active + closed + reaped
	if _, err := CloseThread(root, "thr-live"); err != nil {
		t.Fatal(err)
	}
	counter.full.Store(0)
	if _, err := ReapDeadThreads(root); err != nil {
		t.Fatal(err)
	}
	if n := counter.full.Load(); n != 1 {
		t.Fatalf("sweep over an empty live set made %d full reads, want exactly 1 (fallback)", n)
	}
}

// A live-only registry still cannot be saved directly, and the sweep path saves only the rows it changed.
func TestSaveSweptRowsNeverDeletesUnloadedRows(t *testing.T) {
	f := newHookFixture(t)
	live, err := LoadLiveThreadRegistry(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(f.root, live); err == nil {
		t.Fatal("SaveThreadRegistry must keep refusing a live-only registry")
	}
	live.Threads["thr-phantom"].Status = ThreadStatusReaped
	live.Threads["thr-phantom"].LastSeenAt = time.Now().UTC()
	delete(live.Threads, "thr-live") // dropped from the map but not named: it must NOT be deleted
	if err := saveSweptRows(f.root, live, []string{"thr-phantom"}); err != nil {
		t.Fatal(err)
	}
	if f.status(t, "thr-phantom") != "reaped" || f.status(t, "thr-live") != "active" {
		t.Fatal("only the named row may change")
	}
	f.historyIntact(t)
}
