//go:build unix

package router

import (
	"bytes"
	"errors"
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

// legacyInlineStall is a FROZEN copy of the stall block that was inline in
// RunWakeLoop before rs-37 part B PR 3 (copied verbatim from wake.go, with only
// the surrounding locals turned into parameters and the kill recorded). It is
// the reference applyConsumerStall must stay equivalent to; do not edit it.
func legacyInlineStall(agentID string, run *consumerRun, items []work.Item, tload TaskLoad,
	lerr error, depth int, now time.Time, lastError *string, kill func(int) error) {
	if run != nil && lerr == nil && run.running() {
		run.observe(items, tload)
		mark := inboxMark(items) + taskMark(tload)
		switch {
		case run.progressAt.IsZero() || mark != run.progressMark:
			run.progressMark, run.progressAt = mark, now
		case !run.stalled && now.Sub(run.progressAt) >= wakeLoopConsumerStall:
			run.stalled = true
			*lastError = "stale consumer pid " + strconv.Itoa(run.pid) + " terminated: no durable router action " +
				"(claim/acknowledge/close) in " + now.Sub(run.progressAt).Round(time.Second).String() +
				" at inbox depth " + strconv.Itoa(depth)
			log.Printf("wake-loop %s: %s — last output: %s", agentID, *lastError, run.tail)
			if err := kill(run.pid); err != nil {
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
		lerr  error
		at    time.Duration
		done  bool // the consumer has exited
	}
	steps := []step{
		{itemsA, TaskLoad{}, nil, 0, false},                              // first sight: sets the mark
		{itemsA, TaskLoad{}, nil, 30 * time.Second, false},               // inside the window
		{itemsA, TaskLoad{}, errors.New("boom"), 5 * time.Minute, false}, // unreadable inbox: skipped
		{itemsA, TaskLoad{}, nil, 61 * time.Second, false},               // stalled: one kill
		{itemsA, TaskLoad{}, nil, 10 * time.Minute, false},               // never a second kill
		{itemsAcked, TaskLoad{}, nil, 11 * time.Minute, false},           // a durable action resets
		{itemsB, TaskLoad{Leased: 1}, nil, 20 * time.Minute, false},      // another change
		{itemsB, TaskLoad{Leased: 1}, nil, 30 * time.Minute, true},       // exited: skipped
	}
	newRun := func() *consumerRun { return &consumerRun{pid: 4242, done: make(chan struct{})} }
	for _, killErr := range []error{nil, errors.New("no such process")} {
		var oldKills, newKills []int
		oldRun, newRun2 := newRun(), newRun()
		var oldErr, newErr string
		for i, s := range steps {
			if s.done {
				close(oldRun.done)
				close(newRun2.done)
			}
			now := t0.Add(s.at)
			captureLog(t)
			legacyInlineStall("agent-x", oldRun, s.items, s.tl, s.lerr, 2, now, &oldErr,
				func(p int) error { oldKills = append(oldKills, p); return killErr })
			captureLog(t)
			stallTerminateFn = func(p int) error { newKills = append(newKills, p); return killErr }
			if msg := applyConsumerStall("wake-loop agent-x", newRun2, s.items, s.tl, s.lerr, 2, now, wakeLoopConsumerStall); msg != "" {
				newErr = msg
			}
			stallTerminateFn = terminateConsumer
			if (oldErr == "") != (newErr == "") || !reflect.DeepEqual(oldKills, newKills) ||
				oldRun.stalled != newRun2.stalled || oldRun.progressMark != newRun2.progressMark ||
				!oldRun.progressAt.Equal(newRun2.progressAt) || oldRun.acted != newRun2.acted {
				t.Fatalf("step %d: state differs\n old err=%q kills=%v run=%+v\n new err=%q kills=%v run=%+v",
					i, oldErr, oldKills, *oldRun, newErr, newKills, *newRun2)
			}
		}
		if len(newKills) != 1 || newErr == "" {
			t.Fatalf("script must exercise exactly one kill, got kills=%v err=%q", newKills, newErr)
		}
		if strings.Contains(newErr, " terminated") || (killErr == nil && !strings.Contains(newErr, "exit unverified")) || (killErr != nil && !strings.Contains(newErr, "request failed")) {
			t.Fatalf("stall outcome overstates termination: %q", newErr)
		}
	}
}

func TestApplyConsumerStall_NilRunNeverKills(t *testing.T) {
	called := false
	stallTerminateFn = func(int) error { called = true; return nil }
	defer func() { stallTerminateFn = terminateConsumer }()
	if msg := applyConsumerStall("x", nil, nil, TaskLoad{}, nil, 1, time.Now().Add(24*time.Hour), time.Nanosecond); msg != "" || called {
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
				informerStallFn = func(string, *consumerRun, []work.Item, TaskLoad, error, int, time.Time, time.Duration) string {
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
	stallTerminateFn = func(p int) error { killed = append(killed, p); return nil }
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

// Quarantine belongs to the lane and must not refresh or alter a session.
func TestInformerQuarantineLeavesSessionUntouched(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000011-q", "owner", "quar-agent", "open", "open", time.Now().UTC(), time.Time{})
	thr, err := RegisterThread(root, &Thread{ThreadID: NewThreadID(), AgentID: "quar-agent", Surface: "codex", PID: 1, Status: ThreadStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	before, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := *before.Threads[thr.ThreadID]
	parkedID := NewThreadID()
	parked := &Thread{ThreadID: parkedID, AgentID: "quar-agent", Surface: "codex", Status: ThreadStatusQuarantined, LastSeenAt: time.Now().UTC().Add(-time.Hour)}
	before.Threads[parkedID] = parked
	if err := SaveThreadRegistry(root, before); err != nil {
		t.Fatal(err)
	}
	before, err = LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	parkedSnapshot := *before.Threads[parkedID]
	lane := newInformerLane(root, "quar-agent", rc)
	lane.fruitless = wakeLoopFruitlessQuarantine
	lane.pass(time.Now())
	after, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snapshot, *after.Threads[thr.ThreadID]) {
		t.Fatalf("session changed: before=%+v after=%+v", snapshot, *after.Threads[thr.ThreadID])
	}
	if !reflect.DeepEqual(parkedSnapshot, *after.Threads[parkedID]) {
		t.Fatalf("parked session changed: before=%+v after=%+v", parkedSnapshot, *after.Threads[parkedID])
	}
	if !readInformerStatus(dir)["quar-agent"].Quarantined {
		t.Fatal("lane quarantine not recorded")
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("quarantined lane spawned %d consumers", n)
	}
	recordInformerQuarantine("quar-agent", false)
	if readInformerStatus(dir)["quar-agent"].Quarantined {
		t.Fatal("lane quarantine not cleared")
	}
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
	wake := funcDecl(parseRouterFile(t, "wake.go"), "RunWakeLoop")
	if pass == nil || wake == nil {
		t.Fatal("informerLane.pass or RunWakeLoop not found")
	}

	for _, c := range []struct {
		name   string
		fn     *ast.FuncDecl
		caller string
	}{{"informerLane.pass", pass, "informerStallFn"}, {"RunWakeLoop", wake, "applyConsumerStall"}} {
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
		if last, ok := call.Args[len(call.Args)-1].(*ast.Ident); !ok || last.Name != "wakeLoopConsumerStall" {
			t.Errorf("%s must pass wakeLoopConsumerStall as the threshold", c.name)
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

func TestAdoptedStallNeverSignalsWithoutOwnedHandle(t *testing.T) {
	oldState, oldStart, oldTerminate := getPIDStateFn(), getPIDStartFn(), stallTerminateFn
	defer func() { setPIDStateFn(oldState); setPIDStartFn(oldStart); stallTerminateFn = oldTerminate }()
	for _, tc := range []struct {
		name, recorded, live string
		state                PIDState
		wantSignal           bool
	}{
		{"missing marker signature", "", "live", PIDAlive, false},
		{"unreadable live signature", "known", "", PIDAlive, false},
		{"ambiguous time offset", "Mon Jan  2 15:04:05 2006", "Mon Jan  2 16:04:05 2006", PIDAlive, false},
		{"unknown process state", "known", "known", PIDUnknown, false},
		{"matching signature", "known", "known", PIDAlive, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPIDStateFn(func(int) PIDState { return tc.state })
			setPIDStartFn(func(int) string { return tc.live })
			signals := 0
			stallTerminateFn = func(int) error { signals++; return nil }
			run := &consumerRun{pid: 4242, startedAt: tc.recorded}
			now := time.Now()
			applyConsumerStall("fixture", run, nil, TaskLoad{}, nil, 1, now, time.Second)
			applyConsumerStall("fixture", run, nil, TaskLoad{}, nil, 1, now.Add(2*time.Second), time.Second)
			if (signals != 0) != tc.wantSignal {
				t.Fatalf("signals=%d wantSignal=%v", signals, tc.wantSignal)
			}
		})
	}
}

func TestUncertainOwnedStallNeverSignals(t *testing.T) {
	old := stallTerminateFn
	defer func() { stallTerminateFn = old }()
	signals := 0
	stallTerminateFn = func(int) error { signals++; return nil }
	run := &consumerRun{pid: 4242, done: make(chan struct{}), terminationUnsafe: true}
	now := time.Now()
	applyConsumerStall("fixture", run, nil, TaskLoad{}, nil, 1, now, time.Second)
	msg := applyConsumerStall("fixture", run, nil, TaskLoad{}, nil, 1, now.Add(2*time.Second), time.Second)
	if signals != 0 || !strings.Contains(msg, "not terminated") {
		t.Fatalf("uncertain run signaled or unreported: signals=%d message=%q", signals, msg)
	}
}
