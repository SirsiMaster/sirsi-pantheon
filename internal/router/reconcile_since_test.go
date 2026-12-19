package router

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// reconcileVerdicts runs ReconcileExits on a freshly loaded registry and returns thread→action plus every
// pre-existing row's resulting status. Successor ids are random, so only the minted action is compared.
func reconcileVerdicts(t *testing.T, reg *ThreadRegistry, host, agent string, now time.Time) (map[string]ReconcileAction, map[string]ThreadStatus) {
	t.Helper()
	before := map[string]bool{}
	for id := range reg.Threads {
		before[id] = true
	}
	retro := func(*Thread) (*SuspendPayload, bool) { return &SuspendPayload{}, true }
	acts := map[string]ReconcileAction{}
	for _, o := range ReconcileExits(reg, host, agent, now, DefaultThreadStaleAfter, retro) {
		acts[o.ThreadID] = o.Action
	}
	status := map[string]ThreadStatus{}
	for id, th := range reg.Threads {
		if before[id] {
			status[id] = th.Status
		}
	}
	return acts, status
}

// The windowed read must give `thread reconcile` the same verdicts as the whole-history read: a recently
// reaped row mints a successor, an old reaped row (outside ReconcileReapedLookback) does not, a reaped row
// that already has a successor does not, and quarantined, duplicate-live, wrong-host and dead-PID rows heal
// or are skipped identically. It also lists no history: 0 ListThreads, 1 ListThreadsSince.
func TestReconcileVerdictsMatchTheFullRead(t *testing.T) {
	now := time.Now().UTC()
	mk := func(id, status string, age time.Duration, f func(*Thread)) *Thread {
		th := &Thread{ThreadID: id, AgentID: "lane-x", Surface: "claude", Status: ThreadStatus(status), LastSeenAt: now.Add(-age)}
		if f != nil {
			f(th)
		}
		return th
	}
	f := newHookFixture(t,
		mk("thr-r-new", "reaped", time.Hour, nil),                            // recent, no successor: mints
		mk("thr-r-old", "reaped", 3*24*time.Hour, nil),                       // outside the window: no mint, in both reads
		mk("thr-r-edge", "reaped", ReconcileReapedLookback+time.Minute, nil), // just outside
		mk("thr-r-done", "reaped", 2*time.Hour, nil),                         // already has a successor
		mk("thr-succ", "active", 0, func(th *Thread) { th.ReapedFrom = "thr-r-done" }),
		mk("thr-quar", "quarantined", 5*time.Hour, nil),                                   // parked: skipped
		mk("thr-dup-1", "active", 3*time.Hour, func(th *Thread) { th.SessionID = "dup" }), // duplicate live session
		mk("thr-dup-2", "active", 3*time.Hour, func(th *Thread) { th.SessionID = "dup" }),
		mk("thr-gone", "active", 3*time.Hour, func(th *Thread) { th.PID = 2147480000 }),   // process gone: healed
		mk("thr-other", "reaped", time.Hour, func(th *Thread) { th.Host = "other-host" }), // another machine's row
		mk("thr-notyou", "reaped", time.Hour, func(th *Thread) { th.AgentID = "lane-y" }), // session/agent mismatch
	)
	for _, tc := range []struct{ host, agent string }{{"", "lane-x"}, {"this-host", "lane-x"}, {"", ""}} {
		full, err := LoadThreadRegistry(f.root)
		if err != nil {
			t.Fatal(err)
		}
		win, err := LoadThreadRegistrySince(f.root, now.Add(-ReconcileReapedLookback))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := full.Threads["thr-r-old"]; !ok {
			t.Fatal("setup: the full read must carry the old reaped row")
		}
		if _, ok := win.Threads["thr-r-old"]; ok {
			t.Fatal("the windowed read must not carry a reaped row outside the window")
		}
		if _, ok := win.Threads["thr-hist-39"]; ok && now.Sub(win.Threads["thr-hist-39"].LastSeenAt) > ReconcileReapedLookback {
			t.Fatal("the windowed read carried old history")
		}
		fa, fs := reconcileVerdicts(t, full, tc.host, tc.agent, now)
		wa, ws := reconcileVerdicts(t, win, tc.host, tc.agent, now)
		if !reflect.DeepEqual(fa, wa) {
			t.Fatalf("host=%q agent=%q: actions differ\n full: %v\n since: %v", tc.host, tc.agent, fa, wa)
		}
		for id, st := range ws { // every row the window carries ends in the state the full read gives it
			if fs[id] != st {
				t.Fatalf("host=%q agent=%q: %s ends %s with the window, %s with the full read", tc.host, tc.agent, id, st, fs[id])
			}
		}
		if tc.agent == "lane-x" && tc.host == "" {
			if fa["thr-r-new"] != ReconcileMintedSuccessor {
				t.Fatalf("recently reaped row did not mint: %v", fa)
			}
			for _, id := range []string{"thr-r-old", "thr-r-edge", "thr-r-done", "thr-quar", "thr-notyou"} {
				if _, hit := fa[id]; hit {
					t.Fatalf("%s must not be acted on: %v", id, fa)
				}
			}
		}
	}
	if n := f.counter.since.Load(); n != 3 {
		t.Fatalf("windowed reads = %d, want 3", n)
	}
}

// Reconcile's read is one windowed call and no history read; an old service falls back to today's full read
// on the unknown-method error alone — any other failure is returned and reads nothing wider.
func TestLoadThreadRegistrySinceFallsBackOnlyOnUnknownMethod(t *testing.T) {
	f := newHookFixture(t)
	since := time.Now().Add(-ReconcileReapedLookback)
	reg, err := LoadThreadRegistrySince(f.root, since)
	if err != nil {
		t.Fatal(err)
	}
	if f.counter.full.Load() != 0 || f.counter.since.Load() != 1 {
		t.Fatalf("full=%d since=%d, want 0 and 1", f.counter.full.Load(), f.counter.since.Load())
	}
	if len(reg.Threads) == 0 {
		t.Fatal("empty registry")
	}
	if err := SaveThreadRegistry(f.root, reg); err != nil {
		t.Fatalf("a windowed registry must stay savable: %v", err)
	}
	f.historyIntact(t)

	f.counter.sinceErr = errors.New("no such store method: ListThreadsSince")
	f.counter.full.Store(0)
	old, err := LoadThreadRegistrySince(f.root, since)
	if err != nil {
		t.Fatalf("old service must fall back: %v", err)
	}
	if f.counter.full.Load() != 1 || len(old.Threads) < len(reg.Threads) {
		t.Fatalf("fallback full=%d rows=%d (windowed %d)", f.counter.full.Load(), len(old.Threads), len(reg.Threads))
	}

	f.counter.sinceErr = errors.New("router unreachable: connection refused")
	f.counter.full.Store(0)
	if _, err := LoadThreadRegistrySince(f.root, since); err == nil {
		t.Fatal("a network error must be returned, not retried wider")
	}
	if n := f.counter.full.Load(); n != 0 {
		t.Fatalf("a non-unknown-method error read the whole history %d times", n)
	}
}
