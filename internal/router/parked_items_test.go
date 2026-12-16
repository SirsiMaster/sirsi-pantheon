package router

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// --- fixtures -------------------------------------------------------------

func parkedRoot(t *testing.T, agent, script string) string {
	t.Helper()
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	t.Cleanup(func() { SetLoadAvgFn(nil) })
	hermeticDispatchDir(t)
	root := wakeTestRoot(t, AgentConfig{
		ID: agent, Type: "worker", Cwd: t.TempDir(), Workstream: "test",
		Wake:     WakeConfig{Mechanism: "launchagent"},
		Consumer: ConsumerConfig{Command: []string{script, "--agent", consumerAgentPlaceholder}, Prompt: "work " + consumerAgentPlaceholder},
	})
	t.Setenv(routercfg.StoreWakeEnv, "1")
	return root
}

func withStore(t *testing.T, root string, fn func(st routerstore.Store)) {
	t.Helper()
	f, err := dispatch.OpenRoot(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = f.Close() }()
	fn(f.Store())
}

// seedItem sends one open item and optionally acknowledges it.
func seedItem(t *testing.T, root, agent, title string, ack bool) string {
	t.Helper()
	var id string
	withStore(t, root, func(st routerstore.Store) {
		var err error
		if id, err = st.Send("tester", agent, title, "", "do it"); err != nil {
			t.Fatalf("send: %v", err)
		}
		if ack {
			if err = st.AckItem(id); err != nil {
				t.Fatalf("ack: %v", err)
			}
		}
	})
	return id
}

// seedRow adds a task row with the SAME id as the item (the item<->row relation).
func seedRow(t *testing.T, root, agent, id, blockedBy, status string) {
	t.Helper()
	withStore(t, root, func(st routerstore.Store) {
		if err := st.AddTask(routerstore.Task{Agent: agent, TaskID: id, Subject: id, ResponsibleParty: agent, BlockedBy: blockedBy}); err != nil {
			t.Fatalf("add task: %v", err)
		}
		if status != "" {
			if _, err := st.UpdateTask(agent, id, routerstore.TaskUpdate{Status: status}); err != nil {
				t.Fatalf("task status %s: %v", status, err)
			}
		}
	})
}

// depths runs the loop's REAL computation: OpenItems -> laneLoad -> shown/dispatch.
func depths(t *testing.T, root, agent string) (shown, dispatchD int, tl TaskLoad) {
	t.Helper()
	items, err := OpenItems(root, agent)
	if err != nil {
		t.Fatalf("OpenItems: %v", err)
	}
	if tl, err = laneLoad(root, agent, items); err != nil {
		t.Fatalf("laneLoad: %v", err)
	}
	return shownDepth(len(items), tl), dispatchDepth(len(items), tl), tl
}

// --- each condition on its own (pure) ----------------------------------------

func TestParkedReasonEachConditionAlone(t *testing.T) {
	base := routerstore.TaskEligibility{Status: "pending", MaxAttempts: 3}
	mut := func(f func(e *routerstore.TaskEligibility)) routerstore.TaskEligibility {
		e := base
		f(&e)
		return e
	}
	cases := []struct {
		name string
		e    routerstore.TaskEligibility
		want string
	}{
		{"claimable row", base, ""},
		{"free-text blocked_by", mut(func(e *routerstore.TaskEligibility) { e.BlockedBy, e.BlockedByState = "x from Ra", "external-reason" }), "unresolved blocked_by"},
		{"blocked_by unfinished task", mut(func(e *routerstore.TaskEligibility) { e.BlockedBy, e.BlockedByState = "t", "task:pending" }), "unresolved blocked_by"},
		{"blocked_by missing task", mut(func(e *routerstore.TaskEligibility) { e.BlockedBy, e.BlockedByState = "t", "task:missing" }), "unresolved blocked_by"},
		{"blocked_by finished task", mut(func(e *routerstore.TaskEligibility) { e.BlockedBy, e.BlockedByState = "t", "task:done" }), ""},
		{"blocked_by state unknown (old service)", mut(func(e *routerstore.TaskEligibility) { e.BlockedBy = "t" }), ""},
		{"status blocked", mut(func(e *routerstore.TaskEligibility) { e.Status = "blocked" }), "status blocked"},
		{"attempts at ceiling", mut(func(e *routerstore.TaskEligibility) { e.Attempts = 3 }), "retry ceiling"},
		{"attempts below ceiling", mut(func(e *routerstore.TaskEligibility) { e.Attempts = 2 }), ""},
		{"ceiling unknown (old service)", mut(func(e *routerstore.TaskEligibility) { e.Attempts, e.MaxAttempts = 9, 0 }), ""},
		{"expired lease keeps counting", mut(func(e *routerstore.TaskEligibility) {
			e.LeaseHeld, e.LeaseExpired, e.Status, e.BlockedBy, e.BlockedByState = true, true, "blocked", "x", "external-reason"
		}), ""},
		{"live lease keeps counting", mut(func(e *routerstore.TaskEligibility) {
			e.LeaseHeld, e.BlockedBy, e.BlockedByState = true, "x", "external-reason"
		}), ""},
		{"done row", mut(func(e *routerstore.TaskEligibility) {
			e.Status, e.BlockedBy, e.BlockedByState = "done", "x", "external-reason"
		}), ""},
		{"canceled row", mut(func(e *routerstore.TaskEligibility) { e.Status = "canceled"; e.Attempts = 3 }), ""},
	}
	for _, c := range cases {
		if got := parkedReason(c.e); got != c.want {
			t.Errorf("%s: parkedReason = %q, want %q", c.name, got, c.want)
		}
	}
}

// --- through the real store and the loop's depth computation -------------------

func TestParkedItemsThroughRealDepthComputation(t *testing.T) {
	const agent = "parked-agent-a"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))

	parked := seedItem(t, root, agent, "parked: free-text blocker", true)
	seedRow(t, root, agent, parked, "Authorized installer from Ra", "")
	blockedStatus := seedItem(t, root, agent, "parked: status blocked", true)
	seedRow(t, root, agent, blockedStatus, "", "blocked")
	unacked := seedItem(t, root, agent, "unacknowledged, row blocked", false)
	seedRow(t, root, agent, unacked, "Authorized installer from Ra", "")
	noRow := seedItem(t, root, agent, "acknowledged, no row", true)
	_ = noRow
	live := seedItem(t, root, agent, "acknowledged, claimable row", true)
	seedRow(t, root, agent, live, "", "")

	shown, disp, tl := depths(t, root, agent)
	if tl.Parked != 2 {
		t.Fatalf("parked = %d, want 2 (free-text blocker + status blocked): %+v", tl.Parked, tl)
	}
	// 5 open items + 1 dispatchable task row (the claimable one) = 6 shown, as before;
	// dispatch drops only the 2 parked items. The parked rows are not dispatchable, so
	// nothing is subtracted twice and nothing is double counted.
	if shown != 6 || disp != 4 || tl.Dispatchable != 1 {
		t.Fatalf("shown=%d dispatch=%d dispatchable=%d, want 6/4/1", shown, disp, tl.Dispatchable)
	}
	if !strings.Contains(tl.ParkedWhy, "2 acknowledged item(s) parked") || !strings.Contains(tl.ParkedWhy, "unresolved blocked_by 1") || !strings.Contains(tl.ParkedWhy, "status blocked 1") {
		t.Fatalf("summary does not say how many and why: %q", tl.ParkedWhy)
	}

	// Blocker cleared: the item counts again with no new message.
	withStore(t, root, func(st routerstore.Store) {
		if _, err := st.UpdateTask(agent, parked, routerstore.TaskUpdate{BlockedBySet: true}); err != nil {
			t.Fatal(err)
		}
	})
	shown2, disp2, tl2 := depths(t, root, agent)
	if tl2.Parked != 1 || shown2 != shown+1 || disp2 != disp+1+1 {
		// shown gains the now-claimable row (+1 dispatchable); dispatch gains it plus the unparked item.
		t.Fatalf("after clearing: parked=%d shown=%d dispatch=%d (was %d/%d)", tl2.Parked, shown2, disp2, shown, disp)
	}
}

func TestAllItemsParkedMeansZeroDispatchButShownUnchanged(t *testing.T) {
	const agent = "parked-agent-b"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	id := seedItem(t, root, agent, "only item", true)
	seedRow(t, root, agent, id, "waiting on owner", "")
	shown, disp, _ := depths(t, root, agent)
	if shown != 1 || disp != 0 {
		t.Fatalf("shown=%d dispatch=%d, want 1/0 (item stays visible, nothing to dispatch)", shown, disp)
	}
	if status, d, _ := wakeLoopInboxState(shown, nil); status != ThreadStatusActive || d != 1 {
		t.Fatalf("heartbeat status/depth changed: %s %d", status, d)
	}
}

// An expired lease on the row is not a reason a new run cannot change: it counts.
func TestExpiredLeaseRowStillCounts(t *testing.T) {
	const agent = "parked-agent-c"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	id := seedItem(t, root, agent, "stale lease", true)
	seedRow(t, root, agent, id, "", "")
	withStore(t, root, func(st routerstore.Store) {
		if _, err := st.ClaimTask(agent, id, "w", "thr-0000000000000001", time.Millisecond); err != nil {
			t.Fatalf("claim: %v", err)
		}
		// The row is ALSO blocked: only the (expired) lease keeps the item counting.
		if _, err := st.UpdateTask(agent, id, routerstore.TaskUpdate{BlockedBy: "a free-text blocker", BlockedBySet: true}); err != nil {
			t.Fatalf("block leased row: %v", err)
		}
	})
	time.Sleep(20 * time.Millisecond)
	_, disp, tl := depths(t, root, agent)
	if tl.Parked != 0 || disp < 1 {
		t.Fatalf("a row with an (expired) lease must keep counting: parked=%d dispatch=%d", tl.Parked, disp)
	}
}

// --- failed reads ----------------------------------------------------------------

type flakyReader struct {
	inner routerstore.Store
	fail  map[string]bool
}

func (f flakyReader) TaskEligibility(agent, id string) (routerstore.TaskEligibility, error) {
	if f.fail[id] {
		return routerstore.TaskEligibility{}, errors.New("service unavailable")
	}
	return f.inner.TaskEligibility(agent, id)
}

func TestFailedRowReadStaysUnknownAndCounts(t *testing.T) {
	const agent = "parked-agent-d"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	a := seedItem(t, root, agent, "readable", true)
	seedRow(t, root, agent, a, "waiting", "")
	b := seedItem(t, root, agent, "unreadable", true)
	seedRow(t, root, agent, b, "waiting", "")
	var tl TaskLoad
	withStore(t, root, func(st routerstore.Store) {
		parkItems(flakyReader{st, map[string]bool{b: true}}, agent, []string{a, b}, &tl)
	})
	if tl.Parked != 1 || tl.ParkUnknown != 1 {
		t.Fatalf("parked=%d unknown=%d, want 1/1 (a failed read is never parked)", tl.Parked, tl.ParkUnknown)
	}
	if !strings.Contains(tl.ParkedWhy, "1 row read(s) failed and still count") {
		t.Fatalf("summary hides the failed read: %q", tl.ParkedWhy)
	}
	if dispatchDepth(2, tl) != 1 { // b still counts
		t.Fatalf("dispatch depth = %d, want 1", dispatchDepth(2, tl))
	}
	if drainReadErr(nil, tl) == nil {
		t.Fatal("a tick with an unreadable row must be unknown to the drain rule")
	}
}

// --- drain rule ------------------------------------------------------------------

// The drain rule observes DISPATCH depth. Quarantined on a stuck item that is now
// parked, the lane must see zero and then earn ONE trial when real work arrives;
// on the shown depth it could never arm while the parked item sits there.
func TestDrainRuleObservesDispatchDepth(t *testing.T) {
	const agent = "parked-agent-e"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	stuck := seedItem(t, root, agent, "stuck item", true)
	seedRow(t, root, agent, stuck, "waiting on owner", "")

	s := quarantined()
	tick := func() bool {
		items, err := OpenItems(root, agent)
		if err != nil {
			t.Fatal(err)
		}
		tl, err := laneLoad(root, agent, items)
		if err != nil {
			t.Fatal(err)
		}
		d := dispatchDepth(len(items), tl)
		if s.drain.observe(s.fruitless, d, drainReadErr(nil, tl)) {
			s.fruitless = wakeLoopFruitlessQuarantine - 1
			s.trials++
		}
		return s.fruitless < wakeLoopFruitlessQuarantine && d > 0
	}
	for i := 0; i < 2; i++ {
		if tick() {
			t.Fatal("only a parked item: nothing to dispatch")
		}
	}
	if !s.drain.drained {
		t.Fatal("dispatch depth 0 behind a parked item must arm the drain")
	}
	seedItem(t, root, agent, "new real work", false)
	if !tick() || s.trials != 1 {
		t.Fatalf("new work after the parked drain must earn exactly one trial (trials=%d)", s.trials)
	}
	// The same drain on the SHOWN depth never arms: it stays 1 while the item sits.
	var shownDrain drainTrial
	if shownDrain.observe(wakeLoopFruitlessQuarantine, 1, nil) || shownDrain.drained {
		t.Fatal("control: the shown depth cannot arm the drain")
	}
}

// A flaky parked-row read between the drain and new work neither fires a trial
// (the item "reappears" as dispatchable) nor erases the observed drain.
func TestDrainRuleIgnoresFlakyParkedRead(t *testing.T) {
	var d drainTrial
	f := wakeLoopFruitlessQuarantine
	flaky := TaskLoad{ParkUnknown: 1}
	d.observe(f, 0, drainReadErr(nil, TaskLoad{})) // armed on a clean zero
	if d.observe(f, 1, drainReadErr(nil, flaky)) {
		t.Fatal("0 -> 1 caused only by an unreadable row fired a trial")
	}
	if !d.drained {
		t.Fatal("a failed read erased the observed drain")
	}
	if !d.observe(f, 1, drainReadErr(nil, TaskLoad{})) {
		t.Fatal("clean read of real new work must fire the trial")
	}
	var e drainTrial
	e.observe(f, 0, drainReadErr(nil, flaky))
	if e.drained {
		t.Fatal("a zero seen on a flaky tick must not arm the drain")
	}
}

// --- progress scoring ------------------------------------------------------------

func TestClosingOrAcknowledgingAParkedItemStillScoresProgress(t *testing.T) {
	const agent = "parked-agent-f"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	pid := seedItem(t, root, agent, "parked", true)
	seedRow(t, root, agent, pid, "waiting", "")
	uid := seedItem(t, root, agent, "unacked", false)
	seedRow(t, root, agent, uid, "waiting", "")

	observe := func(r *consumerRun) {
		items, err := OpenItems(root, agent)
		if err != nil {
			t.Fatal(err)
		}
		tl, err := laneLoad(root, agent, items)
		if err != nil {
			t.Fatal(err)
		}
		r.observe(items, tl)
	}
	// Dispatch-time snapshot, then the consumer closes the parked item: no dispatch
	// depth drop is needed, the durable action itself is the progress.
	closed := &consumerRun{}
	observe(closed)
	withStore(t, root, func(st routerstore.Store) {
		if err := st.CloseItem(pid, "answered"); err != nil {
			t.Fatal(err)
		}
	})
	observe(closed)
	if !closed.acted {
		t.Fatal("closing a parked item must score as progress")
	}
	// Acknowledging a not-yet-acknowledged item is progress too.
	acked := &consumerRun{}
	observe(acked)
	withStore(t, root, func(st routerstore.Store) {
		if err := st.AckItem(uid); err != nil {
			t.Fatal(err)
		}
	})
	observe(acked)
	if !acked.acted {
		t.Fatal("acknowledging an item must score as progress")
	}
	// Nothing happened: not progress (parking did not make idle runs look busy).
	idle := &consumerRun{}
	observe(idle)
	observe(idle)
	if idle.acted {
		t.Fatal("a run that did nothing scored as progress")
	}
}

// --- the real loop ---------------------------------------------------------------

func runLoopFor(t *testing.T, root, agent string, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := RunWakeLoop(ctx, root, agent, 40*time.Millisecond); err != nil {
		t.Fatalf("RunWakeLoop: %v", err)
	}
}

// A lane whose only open item is acknowledged and parked starts no consumer; the
// same lane, blocker cleared, starts one without any new message.
func TestWakeLoopDoesNotDispatchForParkedItemUntilBlockerClears(t *testing.T) {
	const agent = "parked-agent-g"
	log := filepath.Join(t.TempDir(), "fired.txt")
	root := parkedRoot(t, agent, recordingConsumer(t, log, 0))
	id := seedItem(t, root, agent, "parked", true)
	seedRow(t, root, agent, id, "Authorized installer from Ra", "")

	runLoopFor(t, root, agent, 400*time.Millisecond)
	if n := len(awaitConsumerLines(t, log, 1)); n != 0 {
		t.Fatalf("a parked item started %d consumer(s)", n)
	}

	withStore(t, root, func(st routerstore.Store) {
		if _, err := st.UpdateTask(agent, id, routerstore.TaskUpdate{BlockedBySet: true}); err != nil {
			t.Fatal(err)
		}
	})
	runLoopFor(t, root, agent, 400*time.Millisecond)
	if n := len(awaitConsumerLines(t, log, 1)); n == 0 {
		t.Fatal("blocker cleared but the item still did not count toward dispatch")
	}
}

// Unacknowledged items always start a consumer even when their row is blocked:
// the recipient has not read them, so a run can still do something.
func TestWakeLoopStillDispatchesForUnacknowledgedItemWithBlockedRow(t *testing.T) {
	const agent = "parked-agent-h"
	log := filepath.Join(t.TempDir(), "fired.txt")
	root := parkedRoot(t, agent, recordingConsumer(t, log, 0))
	id := seedItem(t, root, agent, "unread", false)
	seedRow(t, root, agent, id, "Authorized installer from Ra", "")
	runLoopFor(t, root, agent, 400*time.Millisecond)
	if n := len(awaitConsumerLines(t, log, 1)); n == 0 {
		t.Fatal("an unacknowledged item must still dispatch")
	}
}
