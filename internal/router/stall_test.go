//go:build unix

package router

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"log"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// captureLog redirects the std logger (no timestamps) for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldW, oldF := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldF) })
	return &buf
}

// legacyInlineStall is a FROZEN copy of the stall logic that was inline in
// RunWakeLoop on origin/main at f8c427c1 (after #1652, #1558's merge base for
// this update), re-frozen from that code when #1558 was brought up to date: the
// incomplete-read reset and the stall block, copied verbatim from wake.go with
// only the surrounding locals turned into parameters (queueErr, shown, lastError)
// and the kill recorded. It is the reference noteIncompleteQueueRead +
// applyConsumerStall must stay equivalent to. Never edit it to make new code
// pass; if main's inline logic changes, re-freeze it from main instead.
func legacyInlineStall(agentID string, run *consumerRun, items []work.Item, tload TaskLoad,
	queueErr error, shown int, now time.Time, lastError *string, terminateConsumer func(int, string) error) {
	if run != nil && run.running() && queueErr != nil {
		// Time without a complete observation cannot count toward a stall.
		run.progressAt = time.Time{}
	}

	if run != nil && queueErr == nil && run.running() {
		run.observe(items, tload)
		mark := inboxMark(items) + taskMark(tload)
		switch {
		case run.progressAt.IsZero() || mark != run.progressMark:
			run.progressMark, run.progressAt = mark, now
		case !run.stalled && now.Sub(run.progressAt) >= wakeLoopConsumerStall:
			run.stalled = true
			*lastError = fmt.Sprintf("stale consumer pid %d terminated: no durable router action "+
				"(claim/acknowledge/close) in %s at inbox depth %d", run.pid, now.Sub(run.progressAt).Round(time.Second), shown)
			log.Printf("wake-loop %s: %s — last output: %s", agentID, *lastError, run.tail)
			if err := terminateConsumer(run.pid, run.startedAt); err != nil {
				log.Printf("wake-loop %s: terminate stale consumer pid %d: %v", agentID, run.pid, err)
			}
		}
	}
}

// RunWakeLoop's stall behavior is unchanged: the shared function and the frozen
// inline code produce identical run state, reason, kills and log bytes over a
// scripted sequence covering every branch.
func TestApplyConsumerStall_EquivalentToFrozenInlineCode(t *testing.T) {
	old := wakeLoopConsumerStall
	wakeLoopConsumerStall = time.Minute
	defer func() { wakeLoopConsumerStall = old }()

	t0 := time.Unix(1_800_000_000, 0)
	itemsA := []work.Item{{ID: "a"}, {ID: "b"}}
	itemsAcked := []work.Item{{ID: "a", AckedAt: "x"}, {ID: "b"}}
	itemsB := []work.Item{{ID: "b"}}
	type step struct {
		items []work.Item
		tl    TaskLoad
		lerr  error // the combined inbox+ledger read error (queueErr)
		at    time.Duration
		done  bool // the consumer has exited
	}
	boom := errors.New("boom")
	steps := []step{
		{itemsA, TaskLoad{}, nil, 0, false},                              // first sight: sets the mark
		{itemsA, TaskLoad{}, nil, 30 * time.Second, false},               // inside the window
		{itemsA, TaskLoad{}, boom, 5 * time.Minute, false},               // incomplete read: clock forgotten
		{itemsA, TaskLoad{}, nil, 6 * time.Minute, false},                // clock restarts; the gap must NOT count
		{itemsA, TaskLoad{}, nil, 6*time.Minute + 30*time.Second, false}, // inside the new window
		{itemsA, TaskLoad{}, nil, 7*time.Minute + 10*time.Second, false}, // stalled: one kill
		{itemsA, TaskLoad{}, nil, 10 * time.Minute, false},               // never a second kill
		{itemsAcked, TaskLoad{}, nil, 11 * time.Minute, false},           // a durable action resets
		{itemsB, TaskLoad{Leased: 1}, nil, 20 * time.Minute, false},      // another change
		{itemsB, TaskLoad{Leased: 1}, nil, 30 * time.Minute, true},       // exited: skipped
	}
	newRun := func() *consumerRun {
		return &consumerRun{pid: 4242, startedAt: "Mon Jan  1 00:00:00 2026", done: make(chan struct{})}
	}
	for _, killErr := range []error{nil, errors.New("no such process")} {
		var oldBuf, newBuf *bytes.Buffer
		var oldKills, newKills []string // "pid|recorded start": the identity must reach the kill
		oldRun, newRun2 := newRun(), newRun()
		var oldErr, newErr string
		for i, s := range steps {
			if s.done {
				close(oldRun.done)
				close(newRun2.done)
			}
			now := t0.Add(s.at)
			oldBuf = captureLog(t)
			legacyInlineStall("agent-x", oldRun, s.items, s.tl, s.lerr, 3, now, &oldErr,
				func(p int, st string) error { oldKills = append(oldKills, strconv.Itoa(p)+"|"+st); return killErr })
			oldLog := oldBuf.String()

			newBuf = captureLog(t)
			stallTerminateFn = func(p int, st string, _ bool) error {
				newKills = append(newKills, strconv.Itoa(p)+"|"+st)
				return killErr
			}
			noteIncompleteQueueRead(newRun2, s.lerr)
			if msg := applyConsumerStall("wake-loop agent-x", newRun2, s.items, s.tl, s.lerr, 3, now, wakeLoopConsumerStall, nil); msg != "" {
				newErr = msg
			}
			stallTerminateFn = terminateConsumer
			// The ONE deliberate divergence from the frozen code: a refused kill is
			// no longer reported as "terminated" (it names the error instead).
			wantErr, wantLog := oldErr, oldLog
			if killErr != nil {
				fix := func(x string) string {
					return strings.Replace(x, "terminated: no durable", "NOT terminated ("+killErr.Error()+"): no durable", 1)
				}
				wantErr, wantLog = fix(oldErr), fix(oldLog)
			}
			if newBuf.String() != wantLog {
				t.Fatalf("step %d: log bytes differ\n old %q\n new %q", i, oldLog, newBuf.String())
			}
			if wantErr != newErr || !reflect.DeepEqual(oldKills, newKills) ||
				oldRun.stalled != newRun2.stalled || oldRun.progressMark != newRun2.progressMark ||
				!oldRun.progressAt.Equal(newRun2.progressAt) || oldRun.acted != newRun2.acted {
				t.Fatalf("step %d: state differs\n old err=%q kills=%v run=%+v\n new err=%q kills=%v run=%+v",
					i, oldErr, oldKills, *oldRun, newErr, newKills, *newRun2)
			}
		}
		if len(newKills) != 1 || newErr == "" {
			t.Fatalf("script must exercise exactly one kill, got kills=%v err=%q", newKills, newErr)
		}
	}
}

func TestApplyConsumerStall_NilRunNeverKills(t *testing.T) {
	called := false
	stallTerminateFn = func(int, string, bool) error { called = true; return nil }
	defer func() { stallTerminateFn = terminateConsumer }()
	if msg := applyConsumerStall("x", nil, nil, TaskLoad{}, nil, 1, time.Now().Add(24*time.Hour), time.Nanosecond, nil); msg != "" || called {
		t.Fatalf("nil run must be a no-op, got msg=%q called=%v", msg, called)
	}
}

// A consumer the informer started is killed once it stalls past the shared
// threshold. Negative control: with the shared stall function disabled through
// the seam the same state leaves the consumer alive.
func TestInformer_StalledConsumerIsKilled(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
		wantDead bool
	}{
		{"shared stall policy in place", false, true},
		{"negative control: stall function disabled", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			rc, logPath := loggingConsumer(t)
			writeItem(t, root, "20261207-000010-s", "owner", "stall-agent", "open", "open", time.Now().UTC(), time.Time{})
			oldStall, oldGrace, oldFn := wakeLoopConsumerStall, consumerKillGrace, informerStallFn
			wakeLoopConsumerStall, consumerKillGrace = time.Minute, 100*time.Millisecond
			defer func() { wakeLoopConsumerStall, consumerKillGrace, informerStallFn = oldStall, oldGrace, oldFn }()
			if tc.disabled {
				informerStallFn = func(string, *consumerRun, []work.Item, TaskLoad, error, int, time.Time, time.Duration, func(time.Time) (time.Time, error)) string {
					return ""
				}
			}
			buf := captureLog(t)

			lane := newInformerLane(root, "stall-agent", rc)
			now := time.Now()
			lane.pass(now) // spawns
			if spawnCount(logPath, 1) != 1 || lane.run == nil {
				t.Fatalf("expected one spawned consumer")
			}
			run := lane.run
			lane.pass(now.Add(time.Second))   // first sight of the inbox: sets the mark
			lane.pass(now.Add(2 * time.Hour)) // no durable action for > threshold

			select {
			case <-run.done:
				if !tc.wantDead {
					t.Fatalf("consumer was killed although the stall function was disabled")
				}
			case <-time.After(2 * time.Second):
				if tc.wantDead {
					t.Fatalf("stalled informer-started consumer pid %d was not killed", run.pid)
				}
			}
			stallLog := strings.Contains(buf.String(), "informer stall-agent: stale consumer pid")
			if stallLog != tc.wantDead {
				t.Fatalf("informer-prefixed stall log present=%v, want %v\n%s", stallLog, tc.wantDead, buf.String())
			}
		})
	}
}

// The informer only ever signals the consumer in l.run. A lane with no run, and
// an unrelated live process group, are untouched however stale the clock.
func TestInformer_NeverKillsAPidItDidNotStart(t *testing.T) {
	root := informerEnv(t)
	other := exec.Command("sleep", "30")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-other.Process.Pid, syscall.SIGKILL); _ = other.Wait() }()

	oldStall := wakeLoopConsumerStall
	wakeLoopConsumerStall = time.Nanosecond
	defer func() { wakeLoopConsumerStall = oldStall }()
	var killed []int
	stallTerminateFn = func(p int, _ string, _ bool) error { killed = append(killed, p); return nil }
	defer func() { stallTerminateFn = terminateConsumer }()

	// No consumer configured -> the lane never starts one and l.run stays nil.
	lane := newInformerLane(root, "foreign-agent", nil)
	now := time.Now()
	for i := 0; i < 3; i++ {
		lane.pass(now.Add(time.Duration(i) * time.Hour))
	}
	if lane.run != nil || len(killed) != 0 {
		t.Fatalf("informer signaled something it did not start: run=%v kills=%v", lane.run, killed)
	}
	if err := syscall.Kill(other.Process.Pid, 0); err != nil {
		t.Fatalf("unrelated process died: %v", err)
	}
}

// The informer owns no thread record, so a quarantine is LOGGED ONLY: it must
// change neither an attended session's thread nor a wake loop's worker thread
// for the same agent (status, last_error and last_seen_at all untouched), log the
// gate's QUARANTINED line once per episode, and spawn nothing. Publishing to
// either thread (a heartbeat) fails this test; it would also refresh last_seen_at
// of a dead one. Regression for the #1558 review (2026-12-17).
func TestInformer_QuarantineIsLogOnlyAndTouchesNoThread(t *testing.T) {
	informerEnv(t)
	surface := ""
	for _, s := range []string{"claude", "claude-code", "codex"} {
		if IsAttendedSurface(s) {
			surface = s
			break
		}
	}
	if surface == "" {
		t.Fatal("no attended surface to register")
	}
	worker := attendedThread("quar-agent", surfaceWorker, 30*time.Second)
	worker.ThreadID, worker.WakeMechanism, worker.PID = "thr-worker", WakeLaunchAgent, 1
	session := attendedThread("quar-agent", surface, 2*time.Second) // the freshest: the old lookup's pick
	session.ThreadID, session.SessionID = "thr-attended-session", "sess-1"
	root := writeThreads(t, worker, session)
	snap := func() map[string]Thread {
		reg, err := LoadThreadRegistry(root)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Thread{}
		for id, th := range reg.Threads {
			out[id] = *th
		}
		return out
	}
	before := snap()

	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261217-000099-q", "owner", "quar-agent", "open", "open", time.Now().UTC(), time.Time{})
	buf := captureLog(t)
	lane := newInformerLane(root, "quar-agent", rc)
	lane.fruitless = wakeLoopFruitlessQuarantine
	lane.pass(time.Now())
	lane.pass(time.Now())

	after := snap()
	if len(after) != len(before) {
		t.Fatalf("thread count changed: %d -> %d", len(before), len(after))
	}
	for id, b := range before {
		a := after[id]
		if a.Status != b.Status || a.LastError != b.LastError || !a.LastSeenAt.Equal(b.LastSeenAt) {
			t.Errorf("%s was written by the informer: status %q->%q last_error %q->%q last_seen %v->%v",
				id, b.Status, a.Status, b.LastError, a.LastError, b.LastSeenAt, a.LastSeenAt)
		}
	}
	if n := strings.Count(buf.String(), "QUARANTINED after"); n != 1 {
		t.Fatalf("quarantine logged %d times, want once per episode\n%s", n, buf.String())
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("a quarantined lane spawned %d consumers", n)
	}
}

// A consumer ADOPTED from the durable marker (a previous process spawned it)
// carries the marker's start identity into the stall kill, so terminateConsumer
// can refuse a reused pid.
func TestInformer_AdoptedRunCarriesStartIdentityToTheKill(t *testing.T) {
	root := informerEnv(t)
	proc := exec.Command("sleep", "30")
	proc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Process.Kill(); _ = proc.Wait() }()
	start := PIDStartTimeOf(proc.Process.Pid)
	if start == "" {
		t.Skip("process start time unreadable on this host")
	}
	if err := writeConsumerPIDFile(root, "adopt-agent", proc.Process.Pid, start); err != nil {
		t.Fatal(err)
	}
	writeItem(t, root, "20261217-000098-a", "owner", "adopt-agent", "open", "open", time.Now().UTC(), time.Time{})

	oldStall := wakeLoopConsumerStall
	wakeLoopConsumerStall = 50 * time.Millisecond
	defer func() { wakeLoopConsumerStall = oldStall }()
	type kill struct {
		pid   int
		start string
	}
	kills := make(chan kill, 4)
	stallTerminateFn = func(p int, st string, _ bool) error { kills <- kill{p, st}; return nil }
	defer func() { stallTerminateFn = terminateConsumer }()

	lane := newInformerLane(root, "adopt-agent", nil)
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() { lane.serve(ctx, events); close(done) }() // adopts, then passes once: sets the mark
	time.Sleep(200 * time.Millisecond)
	events <- struct{}{} // second pass: no durable action within the threshold
	select {
	case k := <-kills:
		if k.pid != proc.Process.Pid || k.start != start || k.start == "" {
			t.Fatalf("kill got (%d, %q), want (%d, %q)", k.pid, k.start, proc.Process.Pid, start)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("adopted stalled consumer was never killed")
	}
	cancel()
	<-done
}

// Guard: the informer and the wake loop share the ONE stall function and neither
// carries its own copy of the policy or a direct kill.
func TestStallPolicyIsShared(t *testing.T) {
	inf := parseRouterFile(t, "informer.go")

	pinned := false
	for _, d := range inf.Decls {
		if gd, ok := d.(*ast.GenDecl); ok {
			for _, s := range gd.Specs {
				if vs, ok := s.(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "informerStallFn" && len(vs.Values) == 1 {
					if id, ok := vs.Values[0].(*ast.Ident); ok && id.Name == "applyConsumerStall" {
						pinned = true
					}
				}
			}
		}
	}
	if !pinned {
		t.Error("informerStallFn is not initialized to applyConsumerStall")
	}

	var pass *ast.FuncDecl
	for _, d := range inf.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && fd.Name.Name == "pass" {
			pass = fd
		}
	}
	wake := funcDecl(parseRouterFile(t, "wake.go"), "runWakeController")
	if pass == nil || wake == nil {
		t.Fatal("informerLane.pass or runWakeController not found")
	}

	for _, c := range []struct {
		name   string
		fn     *ast.FuncDecl
		caller string
	}{{"informerLane.pass", pass, "informerStallFn"}, {"runWakeController", wake, "applyConsumerStall"}} {
		var call *ast.CallExpr
		ast.Inspect(c.fn, func(n ast.Node) bool {
			if ce, ok := n.(*ast.CallExpr); ok {
				if id, ok := ce.Fun.(*ast.Ident); ok && id.Name == c.caller {
					call = ce
				}
			}
			return true
		})
		if call == nil {
			t.Errorf("%s does not call %s", c.name, c.caller)
			continue
		}
		if last, ok := call.Args[len(call.Args)-2].(*ast.Ident); !ok || last.Name != "wakeLoopConsumerStall" {
			t.Errorf("%s must pass wakeLoopConsumerStall as the threshold", c.name)
		}
		// Both callers forget the stall clock on an incomplete queue read.
		noted := false
		ast.Inspect(c.fn, func(n ast.Node) bool {
			if ce, ok := n.(*ast.CallExpr); ok {
				if id, ok := ce.Fun.(*ast.Ident); ok && id.Name == "noteIncompleteQueueRead" {
					noted = true
				}
			}
			return true
		})
		if !noted {
			t.Errorf("%s does not call noteIncompleteQueueRead", c.name)
		}
		// No copy of the policy and no direct kill in either caller.
		ast.Inspect(c.fn, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if x.Name == "terminateConsumer" || x.Name == "stallTerminateFn" || x.Name == "inboxMark" {
					t.Errorf("%s uses %s directly; the stall policy lives in applyConsumerStall only", c.name, x.Name)
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "stalled" || x.Sel.Name == "progressMark" || x.Sel.Name == "progressAt" {
					t.Errorf("%s touches run.%s; the stall policy lives in applyConsumerStall only", c.name, x.Sel.Name)
				}
			}
			return true
		})
	}
}
