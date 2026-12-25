package router

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
)

const askSecret = "SECRET-TRANSCRIPT-TEXT"

func askLine(msg string, at time.Time, block string) string {
	kind := "assistant"
	if msg == "" {
		kind = "user"
	}
	return `{"type":"` + kind + `","timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","message":{"id":"` + msg + `","content":[` + block + `]}}` + "\n"
}

func askCard(msg, id string, at time.Time) string {
	return askLine(msg, at, `{"type":"tool_use","id":"`+id+`","name":"AskUserQuestion","input":{"questions":[{"question":"`+askSecret+`","options":["`+askSecret+`"]}]}}`)
}

func askAnswer(id string, at time.Time) string {
	return askLine("", at, `{"type":"tool_result","tool_use_id":"`+id+`","content":"`+askSecret+`"}`)
}

func TestPendingAsk(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	card := askCard("m1", "card1", at)
	sidecar := strings.Replace(askCard("m9", "side", at), `{"type":"assistant"`, `{"isSidechain":true,"type":"assistant"`, 1)
	filler := func(n int) string { return `{"type":"x","pad":"` + strings.Repeat("a", n) + `"}` + "\n" }
	for name, tc := range map[string]struct{ body, want string }{
		"on screen": {card, "card1"},
		// Claude also logs request records that repeat the card without a time.
		"card repeated in a request record": {card + `{"type":"api-request-blob","message":{"content":[{"type":"tool_use","id":"card1","name":"AskUserQuestion"}]}}` + "\n", "card1"},
		"text in the same turn":             {card + askLine("m1", at, `{"type":"text","text":"x"}`), "card1"},
		"answered":                          {card + askAnswer("card1", at), ""},
		"newest is answered":                {card + askAnswer("card1", at) + askCard("m2", "card2", at) + askAnswer("card2", at), ""},
		"newest is open":                    {card + askAnswer("card1", at) + askCard("m2", "card2", at), "card2"},
		"conversation moved on":             {card + askLine("m2", at, `{"type":"text","text":"x"}`), ""},
		"subagent card":                     {sidecar, ""},
		"other format":                      {"AskUserQuestion tool_use\n[1,2]\n{\"role\":\"assistant\"}\n", ""},
		"half written last line":            {card[:len(card)-20], ""},
		"after a long history":              {filler(askTailBytes/2) + filler(askTailBytes/2) + card, "card1"},
		"card older than the tail":          {card + filler(askTailBytes), ""},
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, _ := pendingAsk(path); got != tc.want {
			t.Errorf("%s: card %q, want %q", name, got, tc.want)
		}
	}
	if got, _ := pendingAsk(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("missing transcript claimed %q", got)
	}
	if got, _ := pendingAsk(t.TempDir()); got != "" {
		t.Errorf("a directory claimed %q", got)
	}
}

// askFixture is a store-backed router with two lanes and an empty transcript home.
func askFixture(t *testing.T) (root string, write func(session, body string), notices func() int) {
	t.Helper()
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "router.db"))
	lane := func(id string) string {
		return `"` + id + `":{"id":"` + id + `","type":"claude","repo":"/tmp","workstream":"w","wake":{"mechanism":"none"}}`
	}
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(`{"agents":{`+lane("lane-a")+`,`+lane(routerAuthority)+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	write = func(session, body string) {
		if err := os.WriteFile(filepath.Join(project, session+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notices = func() int {
		f, err := dispatch.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		items, err := f.Inbox(routerAuthority)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	return root, write, notices
}

// registerAsk writes one claude registration as is, without the
// one-record-per-session reuse that RegisterThread applies.
func registerAsk(t *testing.T, root, agent, session, machine string, status ThreadStatus) {
	t.Helper()
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	id := NewThreadID()
	reg.Threads[id] = &Thread{ThreadID: id, AgentID: agent, Surface: surfaceClaude, SessionID: session, MachineID: machine,
		Status: status, PID: 999999, StartTime: "long gone", LastSeenAt: time.Now().AddDate(0, -3, 0)}
	if err := SaveThreadRegistry(root, reg); err != nil {
		t.Fatal(err)
	}
}

func TestAskWatchNoticesOncePerCardAndLeaksNothing(t *testing.T) {
	root, write, notices := askFixture(t)
	now := time.Now().UTC()
	for _, agent := range []string{"lane-a", routerAuthority} {
		registerAsk(t, root, agent, "sess-"+agent, "", ThreadStatusActive)
	}
	binding := func(agent string) wakeLaneBinding {
		return wakeLaneBinding{root: root, thread: Thread{AgentID: agent}}
	}
	asked := now.Add(-10 * time.Minute).Truncate(time.Second)
	write("sess-lane-a", askCard("m1", "card1", asked))

	var w askWatch
	if got := w.look(binding("lane-a"), asked.Add(askWaitAfter)); !got.IsZero() || notices() != 0 {
		t.Fatalf("claimed at five minutes: %v, %d notices", got, notices())
	}
	w = askWatch{}
	if got := w.look(binding("lane-a"), now); !got.Equal(asked) || notices() != 1 {
		t.Fatalf("since %v want %v, %d notices", got, asked, notices())
	}
	restarted := askWatch{}
	if got := restarted.look(binding("lane-a"), now); !got.Equal(asked) || notices() != 1 {
		t.Fatalf("restarted loop: since %v, %d notices", got, notices())
	}
	write("sess-lane-a", askCard("m1", "card1", asked)+askAnswer("card1", now))
	if got := w.look(binding("lane-a"), now.Add(2*askCheckEvery)); !got.IsZero() {
		t.Fatalf("still waiting after the answer: %v", got)
	}
	// The receiving lane can itself be the one waiting.
	write("sess-"+routerAuthority, askCard("m1", "card3", asked))
	own := askWatch{}
	if got := own.look(binding(routerAuthority), now); got.IsZero() || notices() != 2 {
		t.Fatalf("authority lane: since %v, %d notices", got, notices())
	}

	// Nothing this wrote (store, stamps, registry) holds any transcript text.
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(askSecret)) {
			t.Errorf("transcript text in %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAskWatchGoesByTheTranscriptNotTheRegistration(t *testing.T) {
	root, write, notices := askFixture(t)
	now := time.Now().UTC()
	asked := now.Add(-10 * time.Minute).Truncate(time.Second)
	look := func() time.Time {
		var w askWatch
		return w.look(wakeLaneBinding{root: root, thread: Thread{AgentID: "lane-a"}}, now)
	}
	for _, s := range []string{"other-agent", "other-machine", "parked"} {
		write(s, askCard("m1", "card-"+s, asked))
	}
	write("day-old", askCard("m1", "card-day-old", now.Add(-25*time.Hour)))
	registerAsk(t, root, routerAuthority, "other-agent", "", ThreadStatusSuspended)
	registerAsk(t, root, "lane-a", "other-machine", "someone-else", ThreadStatusSuspended)
	registerAsk(t, root, "lane-a", "parked", "", ThreadStatusQuarantined)
	registerAsk(t, root, "lane-a", "parked", "", ThreadStatusSuspended)
	registerAsk(t, root, "lane-a", "day-old", "", ThreadStatusSuspended)
	if got := look(); !got.IsZero() || notices() != 0 {
		t.Fatalf("claimed %v with %d notices", got, notices())
	}
	write("resting", askCard("m1", "card-resting", asked))
	for _, status := range []ThreadStatus{ThreadStatusSuspended, ThreadStatusSuspended, ThreadStatusReaped, ThreadStatusClosed} {
		registerAsk(t, root, "lane-a", "resting", "", status)
	}
	if got := look(); !got.Equal(asked) || notices() != 1 {
		t.Fatalf("since %v want %v, %d notices", got, asked, notices())
	}
}

func TestWakeLoopPublishesAWaitingCard(t *testing.T) {
	root, write, notices := askFixture(t)
	asked := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	write("resting", askCard("m1", "card1", asked))
	registerAsk(t, root, "lane-a", "resting", "", ThreadStatusSuspended)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // one tick: register, look, heartbeat, close
	if err := RunWakeLoop(ctx, root, "lane-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	var got time.Time
	for _, thr := range reg.Threads {
		if thr.Surface == surfaceWorker && thr.Lane != nil {
			got = thr.Lane.AskedSince
		}
	}
	if !got.Equal(asked) || notices() != 1 {
		t.Fatalf("published %v want %v, %d notices", got, asked, notices())
	}
}

func TestWaitingLabelReachesPing(t *testing.T) {
	now := time.Now()
	since := now.Add(-time.Hour)
	reg := &Registry{Agents: map[string]AgentConfig{"lane-a": {ID: "lane-a", Type: "claude"}}}
	worker := &Thread{ThreadID: "t", AgentID: "lane-a", Surface: surfaceWorker, Status: ThreadStatusActive, LastSeenAt: now, Lane: &LaneState{AskedSince: since}}
	threads := &ThreadRegistry{Threads: map[string]*Thread{"t": worker}}
	want := "WAITING FOR AN ANSWER ON SCREEN since " + since.Local().Format("15:04")
	if got := ReachFromRuntime(reg, threads, now)["lane-a"].Waiting; got != want {
		t.Errorf("waiting %q want %q", got, want)
	}
	worker.LastSeenAt = now.Add(-2 * DefaultThreadStaleAfter)
	if got := ReachFromRuntime(reg, threads, now)["lane-a"].Waiting; got != "" {
		t.Errorf("a silent loop still claims %q", got)
	}
}
