package router

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// The per-condition cases (what parks, what does not) live at the store level in
// internal/routerstore/parked_items_test.go; these tests cover the loop's use.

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
func seedRow(t *testing.T, root, agent, id, blockedBy string) {
	t.Helper()
	withStore(t, root, func(st routerstore.Store) {
		if err := st.AddTask(routerstore.Task{Agent: agent, TaskID: id, Subject: id, ResponsibleParty: agent, BlockedBy: blockedBy}); err != nil {
			t.Fatalf("add task: %v", err)
		}
	})
}

// depths runs the loop's REAL computation: OpenItems + LaneTaskLoad -> shown/dispatch.
func depths(t *testing.T, root, agent string) (shown, dispatchD int, tl TaskLoad) {
	t.Helper()
	items, err := OpenItems(root, agent)
	if err != nil {
		t.Fatalf("OpenItems: %v", err)
	}
	if tl, err = LaneTaskLoad(root, agent); err != nil {
		t.Fatalf("LaneTaskLoad: %v", err)
	}
	return shownDepth(len(items), tl), dispatchDepth(len(items), tl), tl
}

func TestParkedItemsThroughRealDepthComputation(t *testing.T) {
	const agent = "parked-agent-a"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	parked := seedItem(t, root, agent, "parked", true)
	seedRow(t, root, agent, parked, "Authorized installer from Ra")
	unacked := seedItem(t, root, agent, "unacknowledged, row blocked", false)
	seedRow(t, root, agent, unacked, "Authorized installer from Ra")
	seedItem(t, root, agent, "acknowledged, no row", true)
	live := seedItem(t, root, agent, "acknowledged, claimable row", true)
	seedRow(t, root, agent, live, "")

	shown, disp, tl := depths(t, root, agent)
	// 4 open items + 1 dispatchable row = 5 shown (as before); dispatch drops only
	// the parked item. The parked row is not dispatchable, so no double count.
	if tl.Parked != 1 || tl.Dispatchable != 1 || shown != 5 || disp != 4 {
		t.Fatalf("parked=%d dispatchable=%d shown=%d dispatch=%d, want 1/1/5/4", tl.Parked, tl.Dispatchable, shown, disp)
	}

	// Blocker cleared: the item counts again with no new message.
	withStore(t, root, func(st routerstore.Store) {
		if _, err := st.UpdateTask(agent, parked, routerstore.TaskUpdate{BlockedBySet: true}); err != nil {
			t.Fatal(err)
		}
	})
	shown2, disp2, tl2 := depths(t, root, agent)
	if tl2.Parked != 0 || shown2 != 6 || disp2 != 6 {
		t.Fatalf("after clearing: parked=%d shown=%d dispatch=%d, want 0/6/6", tl2.Parked, shown2, disp2)
	}
}

func TestAllItemsParkedMeansZeroDispatchButShownUnchanged(t *testing.T) {
	const agent = "parked-agent-b"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	id := seedItem(t, root, agent, "only item", true)
	seedRow(t, root, agent, id, "waiting on owner")
	shown, disp, _ := depths(t, root, agent)
	if shown != 1 || disp != 0 {
		t.Fatalf("shown=%d dispatch=%d, want 1/0", shown, disp)
	}
	if status, d, _ := wakeLoopInboxState(shown, nil); status != ThreadStatusActive || d != 1 {
		t.Fatalf("heartbeat status/depth changed: %s %d", status, d)
	}
}

// Items and the parked count are two reads: the count can exceed the list. Depth
// must clamp, never go negative (negative means unknown), and an old service (0)
// is the previous behavior.
func TestDispatchDepthClampsAndOldServiceIsUnchanged(t *testing.T) {
	cases := []struct {
		items int
		tl    TaskLoad
		want  int
	}{
		{1, TaskLoad{Parked: 3}, 0},
		{0, TaskLoad{Parked: 2}, 0},
		{1, TaskLoad{Parked: 3, Dispatchable: 2}, 2},
		{3, TaskLoad{Parked: 1, Dispatchable: 1}, 3},
		{3, TaskLoad{}, 3}, // old service: field absent -> 0 -> every item counts
		{0, TaskLoad{Dispatchable: 2}, 2},
	}
	for _, c := range cases {
		if got := dispatchDepth(c.items, c.tl); got != c.want || got < 0 {
			t.Errorf("dispatchDepth(%d, %+v) = %d, want %d", c.items, c.tl, got, c.want)
		}
	}
}

// The drain rule observes DISPATCH depth, computed from the real store.
func TestDrainRuleObservesDispatchDepth(t *testing.T) {
	const agent = "parked-agent-e"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	stuck := seedItem(t, root, agent, "stuck item", true)
	seedRow(t, root, agent, stuck, "waiting on owner")

	s := quarantined()
	tick := func() bool {
		_, d, _ := depths(t, root, agent)
		if s.drain.observe(s.fruitless, d, nil) {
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
	// Control: the shown depth stays 1 while the item sits, so it can never arm.
	var shownDrain drainTrial
	if shownDrain.observe(wakeLoopFruitlessQuarantine, 1, nil) || shownDrain.drained {
		t.Fatal("the shown depth cannot arm the drain")
	}
}

// A failed RunnableFor is queueErr: unknown to the drain rule, never zero.
func TestDrainRuleIgnoresFailedRead(t *testing.T) {
	var d drainTrial
	f := wakeLoopFruitlessQuarantine
	d.observe(f, 0, nil) // armed on a clean zero
	if d.observe(f, 1, errReadFailed) {
		t.Fatal("a failed read fired a trial")
	}
	if !d.drained {
		t.Fatal("a failed read erased the observed drain")
	}
	var e drainTrial
	e.observe(f, 0, errReadFailed)
	if e.drained {
		t.Fatal("a zero seen on a failed read must not arm the drain")
	}
}

var errReadFailed = errors.New("ledger task read failed")

func TestClosingOrAcknowledgingAParkedItemStillScoresProgress(t *testing.T) {
	const agent = "parked-agent-f"
	root := parkedRoot(t, agent, recordingConsumer(t, filepath.Join(t.TempDir(), "x"), 0))
	pid := seedItem(t, root, agent, "parked", true)
	seedRow(t, root, agent, pid, "waiting")
	uid := seedItem(t, root, agent, "unacked", false)
	seedRow(t, root, agent, uid, "waiting")

	observe := func(r *consumerRun) {
		items, err := OpenItems(root, agent)
		if err != nil {
			t.Fatal(err)
		}
		tl, err := LaneTaskLoad(root, agent)
		if err != nil {
			t.Fatal(err)
		}
		r.observe(items, tl)
	}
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
	idle := &consumerRun{}
	observe(idle)
	observe(idle)
	if idle.acted {
		t.Fatal("a run that did nothing scored as progress")
	}
}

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
	seedRow(t, root, agent, id, "Authorized installer from Ra")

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

// An unacknowledged item always starts a consumer, even with a blocked row.
func TestWakeLoopStillDispatchesForUnacknowledgedItemWithBlockedRow(t *testing.T) {
	const agent = "parked-agent-h"
	log := filepath.Join(t.TempDir(), "fired.txt")
	root := parkedRoot(t, agent, recordingConsumer(t, log, 0))
	id := seedItem(t, root, agent, "unread", false)
	seedRow(t, root, agent, id, "Authorized installer from Ra")
	runLoopFor(t, root, agent, 400*time.Millisecond)
	if n := len(awaitConsumerLines(t, log, 1)); n == 0 {
		t.Fatal("an unacknowledged item must still dispatch")
	}
}
