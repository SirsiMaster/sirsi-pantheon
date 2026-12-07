package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// fakeBus is an in-memory probeBus. replies is how many reply items each probe
// send produces (0 = no echo, 2 = a duplicate).
type fakeBus struct {
	mu         sync.Mutex
	items      map[string]*work.Item
	n          int
	replies    int
	failSendAt int // 1-based send index that errors; 0 = never
	failClose  bool
	sends      int
}

func newFakeBus(replies int) *fakeBus {
	return &fakeBus{items: map[string]*work.Item{}, replies: replies}
}

func (b *fakeBus) add(from, to, title, body string) string {
	b.n++
	id := fmt.Sprintf("it-%d", b.n)
	b.items[id] = &work.Item{ID: id, From: from, To: to, Title: title, Instructions: body, Status: "open"}
	return id
}

func (b *fakeBus) Send(from, to, title, body string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sends++
	if b.failSendAt != 0 && b.sends == b.failSendAt {
		return "", errors.New("boom")
	}
	id := b.add(from, to, title, body)
	if strings.HasPrefix(title, probeTitlePrefix) {
		for i := 0; i < b.replies; i++ {
			b.add(to, from, strings.Replace(title, probeTitlePrefix, probeReplyPrefix, 1), body)
		}
	}
	return id, nil
}
func (b *fakeBus) Inbox(agent string) ([]work.Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []work.Item
	for i := 1; i <= b.n; i++ {
		if it := b.items[fmt.Sprintf("it-%d", i)]; it.To == agent && it.Status == "open" {
			out = append(out, *it)
		}
	}
	return out, nil
}
func (b *fakeBus) Wait(context.Context, string, time.Duration) ([]work.Item, error) {
	time.Sleep(5 * time.Millisecond)
	return nil, nil
}

// Close mirrors the real rule: only the item's recipient may close it
// (dispatch.Facade.CloseItem: item.To != actor needs capability close:any, which
// probe actors do not hold).
func (b *fakeBus) Close(actor, id, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failClose {
		return errors.New("close refused")
	}
	if it, ok := b.items[id]; !ok || it.To != actor {
		return fmt.Errorf("actor %q is not the recipient of %s", actor, id)
	}
	b.items[id].Status = "closed"
	return nil
}
func (b *fakeBus) Get(id string) (work.Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return work.Item{}, errors.New("not found")
	}
	return *it, nil
}
func (b *fakeBus) open() (n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.Status == "open" {
			n++
		}
	}
	return n
}

func fastOpts(count int) runOpts {
	return runOpts{From: "ra", To: "ra-probe", Count: count, Timeout: 60 * time.Millisecond, Poll: time.Millisecond, Settle: time.Millisecond}
}

func TestProbeStatsEdges(t *testing.T) {
	ms := time.Millisecond
	for _, tc := range []struct {
		name          string
		in            []time.Duration
		n             int
		p50, p95, max float64
	}{
		{"empty", nil, 0, 0, 0, 0},
		{"n=1", []time.Duration{7 * ms}, 1, 7, 7, 7},
		{"n=2", []time.Duration{9 * ms, 3 * ms}, 2, 3, 9, 9},
		{"n=4 unsorted", []time.Duration{4 * ms, 1 * ms, 3 * ms, 2 * ms}, 4, 2, 4, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := probeStats(tc.in)
			if s.N != tc.n || s.P50ms != tc.p50 || s.P95ms != tc.p95 || s.Maxms != tc.max {
				t.Fatalf("got %+v", s)
			}
		})
	}
}

func TestParseProbeTitle(t *testing.T) {
	for _, tc := range []struct {
		title string
		reply bool
		run   string
		seq   int
		ok    bool
	}{
		{"probe:abc:12", false, "abc", 12, true},
		{"probe-reply:abc:3", true, "abc", 3, true},
		{"probe:abc", false, "", 0, false},
		{"probe:abc:x", false, "", 0, false},
		{"probe:abc:0", false, "", 0, false},
		{"RESPONSE: probe:abc:1", false, "", 0, false},
		{"review canon", false, "", 0, false},
	} {
		reply, run, seq, ok := parseProbeTitle(tc.title)
		if reply != tc.reply || run != tc.run || seq != tc.seq || ok != tc.ok {
			t.Errorf("%q -> %v %q %d %v", tc.title, reply, run, seq, ok)
		}
	}
}

func TestCheckBurstCap(t *testing.T) {
	if err := checkBurst(40); err != nil {
		t.Fatal(err)
	}
	if err := checkBurst(41); err == nil {
		t.Fatal("41 accepted")
	}
	bus := newFakeBus(1)
	rep := runProbe(context.Background(), bus, runOpts{From: "ra", To: "ra-probe", Count: 41, Burst: true, Timeout: time.Second, Poll: time.Millisecond})
	if rep.Error == "" || bus.sends != 0 || !rep.failed() {
		t.Fatalf("burst 41 must be refused before any send: %+v sends=%d", rep, bus.sends)
	}
}

func TestScoreRunDuplicateAndLoss(t *testing.T) {
	rtts := map[int]time.Duration{1: time.Millisecond, 2: 2 * time.Millisecond}
	stats, loss, dups := scoreRun(4, rtts, map[int]int{1: 1, 2: 2})
	if loss != 2 || dups != 1 || stats.N != 2 {
		t.Fatalf("loss=%d dups=%d stats=%+v", loss, dups, stats)
	}
}

func TestRunSequentialClean(t *testing.T) {
	bus := newFakeBus(1)
	rep := runProbe(context.Background(), bus, fastOpts(5))
	if rep.failed() || rep.Received != 5 || rep.Sent != 5 || bus.open() != 0 {
		t.Fatalf("%+v open=%d", rep, bus.open())
	}
}

func TestRunDuplicateReplyCountedOnceAndFlagged(t *testing.T) {
	bus := newFakeBus(2)
	rep := runProbe(context.Background(), bus, fastOpts(3))
	if rep.Received != 3 || rep.Duplicates != 3 || rep.Loss != 0 || !rep.failed() {
		t.Fatalf("%+v", rep)
	}
}

func TestRunMissingReplyIsLoss(t *testing.T) {
	bus := newFakeBus(0)
	rep := runProbe(context.Background(), bus, fastOpts(3))
	if rep.Loss != 3 || rep.Received != 0 || !rep.failed() || rep.Leftover != 0 || bus.open() != 0 {
		t.Fatalf("%+v open=%d", rep, bus.open())
	}
}

func TestRunBurstClean(t *testing.T) {
	bus := newFakeBus(1)
	o := fastOpts(10)
	o.Burst = true
	rep := runProbe(context.Background(), bus, o)
	if rep.failed() || rep.Received != 10 || rep.SendRate <= 0 || bus.open() != 0 {
		t.Fatalf("%+v open=%d", rep, bus.open())
	}
}

func TestCleanupRunsOnSendError(t *testing.T) {
	bus := newFakeBus(0)
	bus.failSendAt = 2
	rep := runProbe(context.Background(), bus, fastOpts(5))
	if rep.SendErrors != 1 || rep.Sent != 1 || !rep.failed() {
		t.Fatalf("%+v", rep)
	}
	if rep.Leftover != 0 || bus.open() != 0 {
		t.Fatalf("item 1 not cleaned up: %+v open=%d", rep, bus.open())
	}
}

func TestCleanupRunsOnCancelAndReportsLeftover(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bus := newFakeBus(1)
	rep := runProbe(ctx, bus, fastOpts(3))
	if rep.Leftover != 0 || bus.open() != 0 {
		t.Fatalf("cancel left items: %+v open=%d", rep, bus.open())
	}
	// A close that is refused must show up as leftover, never be hidden.
	bus = newFakeBus(0)
	bus.failClose = true
	rep = runProbe(context.Background(), bus, fastOpts(2))
	if rep.Leftover != 2 || !rep.failed() {
		t.Fatalf("%+v", rep)
	}
}

func TestEchoIgnoresNonProbeItems(t *testing.T) {
	bus := newFakeBus(0)
	other := bus.add("someone", "ra-probe", "review canon-sync", "real work")
	spoof := bus.add("someone", "ra-probe", "RESPONSE: probe:r:1", "not a probe")
	p := bus.add("ra", "ra-probe", "probe:r1:1", "payload-1")
	n, err := runEcho(context.Background(), bus, echoOpts{Agent: "ra-probe", Max: 1, Idle: time.Second})
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if bus.items[other].Status != "open" || bus.items[spoof].Status != "open" || bus.items[p].Status != "closed" {
		t.Fatal("echo touched a non-probe item or left the probe open")
	}
	rep, _ := bus.Inbox("ra")
	if len(rep) != 1 || rep[0].Title != "probe-reply:r1:1" || rep[0].Instructions != "payload-1" {
		t.Fatalf("reply: %+v", rep)
	}
}

func TestEchoIdleTimeoutExits(t *testing.T) {
	bus := newFakeBus(0)
	bus.add("someone", "ra-probe", "unrelated", "x")
	n, err := runEcho(context.Background(), bus, echoOpts{Agent: "ra-probe", Idle: 50 * time.Millisecond})
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestCarrierNameNeverLeaksSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"https://tok:secret@router.example.run.app/x?token=abc": "https://router.example.run.app",
		"spool:///tmp/sp": "spool:///tmp/sp",
	} {
		if got := carrierName(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	if !strings.HasPrefix(carrierName(""), "unset") {
		t.Fatal("empty URL")
	}
}

func TestRunFloorCountsErrors(t *testing.T) {
	calls := 0
	rep := runFloor(func() (int, error) {
		calls++
		if calls == 3 {
			return 0, errors.New("401")
		}
		return 1, nil
	}, 5)
	if rep.N != 4 || rep.Errors != 1 || calls != 6 { // 1 warm-up + 5 timed
		t.Fatalf("%+v calls=%d", rep, calls)
	}
}

// ---- end to end over a local SQLite store ----------------------------------

func probeFacade(t *testing.T) *dispatch.Facade {
	t.Helper()
	t.Setenv("SIRSI_ROUTER_URL", "")
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "idea-router")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := `{"agents":{
"ra":{"id":"ra","type":"claude","repo":"/tmp","workstream":"ra","capabilities":["close:any"],"wake":{"mechanism":"none"}},
"ra-probe":{"id":"ra-probe","type":"service","repo":"/tmp","workstream":"router","wake":{"mechanism":"none"},"command":null,"consumer":{}}}}`
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(reg), 0o644); err != nil {
		t.Fatal(err)
	}
	f := dispatch.New(root, store)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestProbeEndToEndEchoAndNegativeControl(t *testing.T) {
	f := probeFacade(t)
	bus := facadeBus{f}
	o := runOpts{From: "ra", To: "ra-probe", Count: 5, Timeout: 5 * time.Second, Poll: 10 * time.Millisecond, Settle: 50 * time.Millisecond}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		n, eerr := runEcho(ctx, bus, echoOpts{Agent: "ra-probe", Idle: 10 * time.Second})
		if eerr != nil && ctx.Err() == nil {
			t.Errorf("echo: %v", eerr)
		}
		done <- n
	}()
	rep := runProbe(context.Background(), bus, o)
	stop()
	if n := <-done; n != 5 {
		t.Fatalf("echo handled %d; run: %+v", n, rep)
	}
	if rep.failed() || rep.Received != 5 || rep.Loss != 0 || rep.Duplicates != 0 || rep.Leftover != 0 {
		t.Fatalf("%+v", rep)
	}
	for _, a := range []string{"ra", "ra-probe"} {
		if left, _ := f.Inbox(a); len(left) != 0 {
			t.Fatalf("%s inbox not empty: %d", a, len(left))
		}
	}

	// Negative control: no echo running, so every probe is lost and the run fails.
	o.Count, o.Timeout = 3, 200*time.Millisecond
	neg := runProbe(context.Background(), bus, o)
	if neg.Loss != 3 || !neg.failed() || neg.Leftover != 0 {
		t.Fatalf("negative control: %+v", neg)
	}
	if left, _ := f.Inbox("ra-probe"); len(left) != 0 {
		t.Fatalf("negative control left %d items", len(left))
	}
}
