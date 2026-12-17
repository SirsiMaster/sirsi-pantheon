package router

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
)

// onePassRoot is parkedRoot with the lane's consumer flagged one-pass or not.
func onePassRoot(t *testing.T, agent, script string, onePass bool) string {
	t.Helper()
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	t.Cleanup(func() { SetLoadAvgFn(nil) })
	hermeticDispatchDir(t)
	root := wakeTestRoot(t, AgentConfig{
		ID: agent, Type: "worker", Cwd: t.TempDir(), Workstream: "test",
		Wake:     WakeConfig{Mechanism: "launchagent"},
		Consumer: ConsumerConfig{Command: []string{script, "--agent", consumerAgentPlaceholder}, Prompt: "work " + consumerAgentPlaceholder, OnePass: onePass},
	})
	t.Setenv(routercfg.StoreWakeEnv, "1")
	return root
}

// dispatchesFor runs the real wake loop briefly and returns how many workers it started.
func dispatchesFor(t *testing.T, root, agent, log string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := RunWakeLoop(ctx, root, agent, 40*time.Millisecond); err != nil {
		t.Fatalf("RunWakeLoop: %v", err)
	}
	return len(awaitConsumerLines(t, log, 1))
}

func TestOnePassLaneDispatch(t *testing.T) {
	cases := []struct {
		name    string
		onePass bool
		items   int
		tasks   int
		want    bool
	}{
		// names stay shell-safe: t.TempDir() embeds them in the consumer script path
		{"onepass_empty_inbox_one_ledger_task_no_worker", true, 0, 1, false},
		{"onepass_one_inbox_item_worker", true, 1, 0, true},
		{"onepass_inbox_item_and_ledger_task_worker", true, 1, 1, true},
		{"loop_lane_one_ledger_task_worker_unchanged", false, 0, 1, true},
	}
	for i, c := range cases {
		agent := "onepass-agent-" + string(rune('a'+i))
		t.Run(c.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "fired.txt")
			root := onePassRoot(t, agent, recordingConsumer(t, log, 0), c.onePass)
			for n := 0; n < c.items; n++ {
				seedItem(t, root, agent, "item", false)
			}
			for n := 0; n < c.tasks; n++ {
				seedTask(t, root, agent, "t"+string(rune('1'+n)), "self", "")
			}
			got := dispatchesFor(t, root, agent, log)
			if c.want && got == 0 {
				t.Fatal("expected a worker to be started")
			}
			if !c.want && got != 0 {
				t.Fatalf("expected no worker, got %d starts", got)
			}
		})
	}
}

// The depth is the SAME definition at dispatch and at exit, so a worker that
// closes its item is progress, and one that leaves it is not, with the ledger
// task present throughout.
func TestOnePassProgressComparesLikeWithLike(t *testing.T) {
	rc := &ResolvedConsumer{OnePass: true}
	tl := TaskLoad{Dispatchable: 1}
	at := dispatchDepth(1, dispatchLoad(tl, rc)) // inbox item + ledger task
	if at != 1 {
		t.Fatalf("one-pass depth at dispatch = %d, want 1 (ledger task excluded)", at)
	}
	if after := dispatchDepth(0, dispatchLoad(tl, rc)); !madeProgress(at, after) {
		t.Fatalf("worker closed its item (depth %d -> %d): must score as progress", at, after)
	}
	if after := dispatchDepth(1, dispatchLoad(tl, rc)); madeProgress(at, after) {
		t.Fatal("item left open: must not score as progress")
	}
	// The shown depth keeps the ledger task visible, and the loop lane still counts it.
	if shownDepth(0, tl) != 1 || dispatchDepth(0, dispatchLoad(tl, &ResolvedConsumer{})) != 1 || dispatchDepth(0, dispatchLoad(tl, nil)) != 1 {
		t.Fatal("shown depth and loop-lane depth must still include the ledger task")
	}
	if dispatchLoad(tl, rc).Leased != tl.Leased || taskMark(dispatchLoad(tl, rc)) == taskMark(TaskLoad{}) {
		t.Log("taskMark deliberately uses the full load at its call site")
	}
}

// A one-pass flag does not enter the quarantine fingerprint: adding it never by
// itself releases a quarantined lane (the changed prompt/argv would).
func TestOnePassFlagDoesNotChangeQuarantineFingerprint(t *testing.T) {
	a := &ResolvedConsumer{Argv: []string{"x", "y"}, Cwd: "/w"}
	b := &ResolvedConsumer{Argv: []string{"x", "y"}, Cwd: "/w", OnePass: true}
	if consumerFingerprint(a, "t") != consumerFingerprint(b, "t") {
		t.Fatal("OnePass must not alter the consumer fingerprint")
	}
}

// ADR-079 D3: a prompt containing "ONE-PASS job" and consumer.one_pass always agree.
func TestOnePassFlagAgreesWithPrompt(t *testing.T) {
	raw, err := os.ReadFile("../../.agents/idea-router/agents.json")
	if err != nil {
		t.Fatalf("read agent registry: %v", err)
	}
	var reg Registry
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatalf("parse agent registry: %v", err)
	}
	for id, cfg := range reg.Agents {
		has := strings.Contains(cfg.Consumer.Prompt, "ONE-PASS job")
		if has != cfg.Consumer.OnePass {
			t.Errorf("%s: prompt carries ONE-PASS job = %v but consumer.one_pass = %v; set both or neither",
				id, has, cfg.Consumer.OnePass)
		}
	}
	for id := range onePassLanes {
		if !reg.Agents[id].Consumer.OnePass {
			t.Errorf("%s: listed one-pass lane lacks consumer.one_pass", id)
		}
	}
}
