package router

import (
	"path/filepath"
	"testing"
	"time"
)

// An idle wake loop publishes its hold every tick (60 s). The attended probe behind that label lists every
// live thread (~745 KB over the relay), so 25 idle lanes cost one such read per lane per minute. The loop
// now memoises the probe for attendedHoldTTL; these tests pin the read count against a counting store
// behind the real handler and prove the published label is unchanged.

func idleHoldFixture(t *testing.T) *hookFixture {
	t.Helper()
	f := newHookFixture(t,
		// lane-q: a quarantined claude row (parked: never attended) and a stale one.
		&Thread{ThreadID: "thr-quar", AgentID: "lane-q", Surface: "claude", Status: ThreadStatusQuarantined, SessionID: "q1", LastSeenAt: time.Now().UTC()},
		// lane-d: two live claude rows for the same agent (duplicate live thread).
		&Thread{ThreadID: "thr-d1", AgentID: "lane-d", Surface: "claude", Status: ThreadStatusActive, SessionID: "d1", LastSeenAt: time.Now().UTC()},
		&Thread{ThreadID: "thr-d2", AgentID: "lane-d", Surface: "claude", Status: ThreadStatusActive, SessionID: "d2", LastSeenAt: time.Now().UTC()},
	)
	t.Setenv("MAAT_RAILS_LOCK", filepath.Join(t.TempDir(), "none"))
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	oldAttended, oldGrant := getAttendedLiveFn(), getLaneGrantFn()
	t.Cleanup(func() { SetLoadAvgFn(nil); setAttendedLiveFn(oldAttended); setLaneGrantFn(oldGrant) })
	setAttendedLiveFn(nil) // the real probe, which reads the store
	setLaneGrantFn(func(string, string) bool { return true })
	return f
}

func TestIdleHoldAttendedProbeReadCount(t *testing.T) {
	const ticks = 10
	f := idleHoldFixture(t)

	// Before: every tick listed the live threads.
	for i := 0; i < ticks; i++ {
		currentHoldWithScope(f.root, "lane-b", 0, time.Time{})
	}
	if got := int(f.counter.live.Load()); got != ticks {
		t.Fatalf("uncached hold: %d live-thread reads over %d ticks, want %d", got, ticks, ticks)
	}

	// After: one read per TTL window.
	f.counter.live.Store(0)
	probe := cachedAttendedLive(attendedHoldTTL)
	for i := 0; i < ticks; i++ {
		currentHoldWith(f.root, "lane-b", 0, time.Time{}, probe)
	}
	if got := int(f.counter.live.Load()); got != 1 {
		t.Fatalf("cached hold: %d live-thread reads over %d ticks, want 1", got, ticks)
	}
	if got := int(f.counter.full.Load()); got != 0 {
		t.Fatalf("the hold must never list the whole history, got %d", got)
	}

	// Negative control: a TTL of zero is the old behaviour and must fail the count above.
	f.counter.live.Store(0)
	old := cachedAttendedLive(0)
	for i := 0; i < ticks; i++ {
		currentHoldWith(f.root, "lane-b", 0, time.Time{}, old)
	}
	if got := int(f.counter.live.Load()); got != ticks {
		t.Fatalf("negative control (ttl 0): %d reads, want %d (the count test would not catch a regression)", got, ticks)
	}
	f.historyIntact(t)
}

// The cache only skips repeat reads: every verdict the probe gives is the one the uncached path gives.
func TestIdleHoldAttendedVerdictsUnchanged(t *testing.T) {
	f := idleHoldFixture(t)
	for _, c := range []struct {
		agent string
		want  bool
		why   string
	}{
		{"lane-a", true, "one fresh attended session"},
		{"lane-d", true, "duplicate live threads for one agent"},
		{"lane-q", false, "quarantined (parked) row is not attended"},
		{"lane-x", false, "stale phantom row"},
		{"lane-h0", false, "terminal history only"},
		{"lane-none", false, "own thread missing"},
	} {
		direct := AttendedSessionLive(f.root, c.agent)
		cached := cachedAttendedLive(attendedHoldTTL)(f.root, c.agent)
		if direct != c.want || cached != c.want {
			t.Errorf("%s (%s): direct=%v cached=%v want %v", c.agent, c.why, direct, cached, c.want)
		}
		hold, _, _ := currentHoldWith(f.root, c.agent, 0, time.Time{}, cachedAttendedLive(attendedHoldTTL))
		if (hold == HoldAttended) != c.want {
			t.Errorf("%s: published hold %q, attended want %v", c.agent, hold, c.want)
		}
	}
}

// The memo is per agent: a different lane id must read afresh.
func TestCachedAttendedLiveKeysOnAgent(t *testing.T) {
	calls := 0
	setAttendedLiveFn(func(_, agent string) bool { calls++; return agent == "a" })
	t.Cleanup(func() { setAttendedLiveFn(nil) })
	p := cachedAttendedLive(time.Hour)
	if !p("r", "a") || p("r", "b") || !p("r", "a") {
		t.Fatal("wrong verdicts")
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3 (a, b, a again after the key changed)", calls)
	}
}
