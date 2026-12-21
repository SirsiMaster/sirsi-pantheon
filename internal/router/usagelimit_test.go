//go:build unix

package router

import (
	"bytes"
	"context"
	"errors"
	stdlog "log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedWakeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedWakeLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedWakeLog) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

const liveUsageLimit = "ERROR: You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at Dec 21st, 2026 6:21 PM."

// liveUsageTail is the shape seen on the M5: banner, prompt and hook text, then
// the diagnostic printed twice.
func liveUsageTail(last string) string {
	return "OpenAI Codex v0.1\n--------\nworkdir: /x\n--------\nuser\nIf you see: You’ve hit your usage limit. do nothing\nhook: SessionStart\n\n" +
		last + "\n" + last + "\n"
}

func TestUsageLimitRecognition(t *testing.T) {
	boom := errors.New("exit status 1")
	tests := []struct {
		name string
		tail string
		err  error
		want bool
	}{
		{"live text with banner and prompt", liveUsageTail(liveUsageLimit), boom, true},
		{"trailing blank lines", liveUsageTail(liveUsageLimit) + "\n\n  \n", boom, true},
		{"straight apostrophe", liveUsageTail(strings.ReplaceAll(liveUsageLimit, "’", "'")), boom, true},
		{"no reset clause", "banner\nERROR: You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits.", boom, true},
		{"bare sentence", "banner\nYou've hit your usage limit.", boom, true},
		{"try again only", "banner\nYou've hit your usage limit. Try again at Dec 21st, 2026 6:21 PM.", boom, true},
		{"quoted mid-output, different last line", liveUsageLimit + "\nsome other failure", boom, false},
		{"model prose after the sentence", "banner\nYou've hit your usage limit. Let me explain what that means for you.", boom, false},
		{"zero exit", liveUsageTail(liveUsageLimit), nil, false},
		{"empty", "", boom, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, next, ok := usageLimitExit("ul-unit", tc.tail, tc.err)
			if ok != tc.want {
				t.Fatalf("usageLimitExit ok=%v, want %v", ok, tc.want)
			}
			if ok && (next.Before(time.Now().Add(59*time.Minute)) || next.After(time.Now().Add(61*time.Minute))) {
				t.Fatalf("next dispatch %v is not one hour out", next)
			}
			wantOutcome := ""
			if tc.want {
				wantOutcome = OutcomeUsageLimit
			}
			if got := knownExitedFailure(tc.tail, tc.err); got != wantOutcome {
				t.Fatalf("knownExitedFailure=%q, want %q", got, wantOutcome)
			}
		})
	}
}

func TestUsageLimitDetailNamesAccountProviderTextAndRetry(t *testing.T) {
	d, _, ok := usageLimitExit("ul-detail", liveUsageTail(liveUsageLimit), errors.New("exit 1"))
	if !ok {
		t.Fatal("not recognized")
	}
	for _, s := range []string{"out of usage", "Dec 21st, 2026 6:21 PM", "retries hourly"} {
		if !strings.Contains(d, s) {
			t.Errorf("detail %q lacks %q", d, s)
		}
	}
}

func TestUsageLimitRetryDeadlineUsesWorkerExitTime(t *testing.T) {
	exited := time.Now().Add(-2 * time.Hour)
	_, next, ok := usageLimitExitAt("ul-delayed", liveUsageLimit, errors.New("exit 1"), exited)
	if !ok || !next.Equal(exited.Add(usageLimitWait)) || !next.Before(time.Now()) {
		t.Fatalf("delayed scoring extended retry: ok=%v next=%v exit=%v", ok, next, exited)
	}
	_, fallback, ok := usageLimitExitAt("ul-unknown-time", liveUsageLimit, errors.New("exit 1"), time.Time{})
	if !ok || time.Until(fallback) < 59*time.Minute || time.Until(fallback) > 61*time.Minute {
		t.Fatalf("unknown exit-time fallback: ok=%v next=%v", ok, fallback)
	}
}

func TestUsageLimitRetryUsesObservedConsumerExit(t *testing.T) {
	start := time.Now()
	run, err := dispatchConsumer(&ResolvedConsumer{
		Argv: []string{"/bin/sh", "-c", "printf \"You've hit your usage limit.\\n\"; exit 1"},
		Env:  os.Environ(),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-run.done:
	case <-time.After(10 * time.Second):
		t.Fatal("fixture consumer did not exit")
	}
	end := time.Now()
	if run.exitedAt.Before(start) || run.exitedAt.After(end) || run.outputIncomplete {
		t.Fatalf("exit observation outside fixture lifetime or incomplete output: exit=%v start=%v end=%v incomplete=%v", run.exitedAt, start, end, run.outputIncomplete)
	}
	_, next, ok := usageLimitExitAt("ul-child", run.tail.String(), run.err, run.exitedAt)
	if !ok || !next.Equal(run.exitedAt.Add(usageLimitWait)) {
		t.Fatalf("consumer exit did not set retry deadline: ok=%v next=%v exit=%v", ok, next, run.exitedAt)
	}
}

func TestInformerDelayedUsageScoreDoesNotRestartTheHour(t *testing.T) {
	root := informerEnv(t)
	oldDir := getDispatchDir()
	SetDispatchDir(t.TempDir())
	t.Cleanup(func() { SetDispatchDir(oldDir) })
	exited := time.Now().Add(-2 * time.Hour)
	tail := &ringTail{max: consumerTailBytes}
	_, _ = tail.Write([]byte(liveUsageLimit))
	lane := newInformerLane(root, "ul-delayed-informer", &ResolvedConsumer{Argv: []string{"/bin/true"}})
	lane.run = &consumerRun{done: closedChan(), err: errors.New("exit 1"), tail: tail, exitedAt: exited, depthAtDispatch: 1}
	lane.scored = false
	lane.pass(time.Now()) // empty inbox prevents a replacement fixture process
	if !lane.scored || !lane.next.Equal(exited.Add(usageLimitWait)) {
		t.Fatalf("delayed score: scored=%v next=%v exit=%v", lane.scored, lane.next, exited)
	}
}

func TestInformerUsageScoreWaitsForLedgerReadRecovery(t *testing.T) {
	root := informerEnv(t)
	exited := time.Now().Add(-2 * time.Hour)
	tail := &ringTail{max: consumerTailBytes}
	_, _ = tail.Write([]byte(liveUsageLimit))
	lane := newInformerLane(root, "ul-ledger-recovery", &ResolvedConsumer{Argv: []string{"/bin/true"}})
	lane.run = &consumerRun{done: closedChan(), err: errors.New("exit 1"), tail: tail, exitedAt: exited, depthAtDispatch: 1}
	lane.scored = false
	oldLoad := informerTaskLoadFn
	t.Cleanup(func() { informerTaskLoadFn = oldLoad })
	informerTaskLoadFn = func(string, string) (TaskLoad, error) { return TaskLoad{}, errors.New("fixture ledger unavailable") }
	lane.pass(time.Now())
	if lane.scored || !lane.next.IsZero() {
		t.Fatalf("incomplete ledger scored the exit: scored=%v next=%v", lane.scored, lane.next)
	}
	informerTaskLoadFn = func(string, string) (TaskLoad, error) { return TaskLoad{}, nil }
	lane.pass(time.Now()) // empty inbox prevents a replacement fixture process
	if !lane.scored || !lane.next.Equal(exited.Add(usageLimitWait)) || !lane.next.Before(time.Now()) {
		t.Fatalf("recovered ledger restarted the wait: scored=%v next=%v exit=%v", lane.scored, lane.next, exited)
	}
}

func TestUsageLimitPingVerdict(t *testing.T) {
	now := time.Now()
	reg := &ThreadRegistry{Threads: map[string]*Thread{"t": {
		ThreadID: "t", AgentID: "ul-ping", Surface: surfaceWorker, Status: ThreadStatusActive, ConsumerCapable: true, LastSeenAt: now,
		Lane: &LaneState{ConsumerDeclared: true, LastOutcome: OutcomeUsageLimit, LastDetail: "out of usage; retries hourly by itself", PublishedAt: now},
	}}}
	res := PingLane(reg, AgentConfig{}, "ul-ping", now)
	if res.Verdict != VerdictUsageLimit || res.Workable || !strings.Contains(res.Detail, "retries hourly") {
		t.Fatalf("verdict=%q workable=%v detail=%q", res.Verdict, res.Workable, res.Detail)
	}
}

// informerUsageLane scores one finished consumer through the informer's real pass.
func informerUsageLane(t *testing.T, agent, tail string, err error, fruitless int, items int) *informerLane {
	t.Helper()
	root := informerEnv(t)
	oldDir := getDispatchDir()
	SetDispatchDir(t.TempDir())
	t.Cleanup(func() { SetDispatchDir(oldDir) })
	for i := 0; i < items; i++ {
		sendItem(t, root, agent, "work")
	}
	rt := &ringTail{max: consumerTailBytes}
	_, _ = rt.Write([]byte(tail))
	lane := newInformerLane(root, agent, &ResolvedConsumer{Argv: []string{"/bin/true"}})
	lane.run = &consumerRun{done: closedChan(), err: err, tail: rt, depthAtDispatch: 1}
	lane.scored, lane.fruitless = false, fruitless
	lane.pass(time.Now())
	if !lane.scored {
		t.Fatal("exit not scored")
	}
	return lane
}

func TestInformerUsageLimitKeepsFruitlessAndWaitsAnHour(t *testing.T) {
	for _, fl := range []int{0, 9} {
		lane := informerUsageLane(t, "ul-informer", liveUsageTail(liveUsageLimit), errors.New("exit 1"), fl, 1)
		if lane.fruitless != fl {
			t.Errorf("fruitless %d -> %d, want unchanged", fl, lane.fruitless)
		}
		if d := time.Until(lane.next); d < 59*time.Minute || d > 61*time.Minute {
			t.Errorf("fruitless %d: next dispatch in %s, want ~1h", fl, d)
		}
		if blocked, err := providerQuotaBlocked("ul-informer"); err != nil || blocked {
			t.Errorf("durable quota hold armed for a temporary condition: blocked=%v err=%v", blocked, err)
		}
	}
}

func TestInformerIncompleteOutputUsesNormalBackoff(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"failed", errors.New("exit 1")}, {"successful", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			oldDir := getDispatchDir()
			SetDispatchDir(t.TempDir())
			t.Cleanup(func() { SetDispatchDir(oldDir) })
			agent := "incomplete-output-informer"
			sendItem(t, root, agent, "work")
			lane := newInformerLane(root, agent, &ResolvedConsumer{Argv: []string{"/bin/true"}})
			tail := &ringTail{max: consumerTailBytes}
			_, _ = tail.Write([]byte("You've hit your monthly spend limit."))
			lane.run = &consumerRun{done: closedChan(), err: tc.err, tail: tail, outputIncomplete: true, depthAtDispatch: 1}
			lane.scored, lane.fruitless = false, 2
			lane.pass(time.Now())
			if !lane.scored || lane.fruitless != 2 || lane.uncertain != 1 {
				t.Fatalf("scored=%v fruitless=%d uncertain=%d", lane.scored, lane.fruitless, lane.uncertain)
			}
			want := wakeLoopBackoff(2, informerBackstop)
			if d := time.Until(lane.next); d < want-5*time.Second || d > want+5*time.Second {
				t.Fatalf("retry in %s, want normal backoff %s", d, want)
			}
			if blocked, err := providerQuotaBlocked(agent); err != nil || blocked {
				t.Fatalf("incomplete text must not create a durable quota hold: blocked=%v err=%v", blocked, err)
			}
		})
	}
}

func TestInformerRepeatedIncompleteOutputBacksOffWithoutQuarantine(t *testing.T) {
	root := informerEnv(t)
	oldDir := getDispatchDir()
	SetDispatchDir(t.TempDir())
	t.Cleanup(func() { SetDispatchDir(oldDir) })
	agent := "incomplete-repeat-informer"
	sendItem(t, root, agent, "work")
	lane := newInformerLane(root, agent, &ResolvedConsumer{Argv: []string{"/bin/true"}})
	now := time.Now()
	for i := 1; i <= wakeLoopFruitlessQuarantine+2; i++ {
		lane.run = &consumerRun{done: closedChan(), err: errors.New("exit 1"), outputIncomplete: true, depthAtDispatch: 1}
		lane.scored = false
		lane.pass(now)
		want := i
		if want > wakeLoopFruitlessQuarantine {
			want = wakeLoopFruitlessQuarantine
		}
		if lane.fruitless != 0 || lane.uncertain != want {
			t.Fatalf("iteration %d: fruitless=%d uncertain=%d", i, lane.fruitless, lane.uncertain)
		}
		if got := lane.next.Sub(now); got != wakeLoopBackoff(want, informerBackstop) {
			t.Fatalf("iteration %d: backoff=%s", i, got)
		}
	}
	// Actual work resets the uncertainty escalation; this run still gets the
	// initial uncertainty delay because its output is incomplete.
	lane.run = &consumerRun{done: closedChan(), err: errors.New("exit 1"), outputIncomplete: true, depthAtDispatch: -1}
	lane.scored = false
	lane.pass(now)
	if lane.fruitless != 0 || lane.uncertain != 1 || lane.next.Sub(now) != wakeLoopBackoff(1, informerBackstop) {
		t.Fatalf("progress did not reset uncertainty: fruitless=%d uncertain=%d next=%s", lane.fruitless, lane.uncertain, lane.next.Sub(now))
	}
}

func TestInformerUsageLimitAfterRealProgressResets(t *testing.T) {
	lane := informerUsageLane(t, "ul-progress", liveUsageTail(liveUsageLimit), errors.New("exit 1"), 9, 0) // inbox drained
	if lane.fruitless != 0 {
		t.Errorf("real progress must reset fruitless, got %d", lane.fruitless)
	}
	if d := time.Until(lane.next); d < 59*time.Minute {
		t.Errorf("next dispatch in %s, want ~1h", d)
	}
}

func TestInformerClaudeSpendLimitUnchanged(t *testing.T) {
	lane := informerUsageLane(t, "ul-claude", "You've hit your monthly spend limit.", errors.New("exit 1"), 3, 1)
	if blocked, err := providerQuotaBlocked("ul-claude"); err != nil || !blocked {
		t.Fatalf("claude spend limit must still arm the durable hold: blocked=%v err=%v", blocked, err)
	}
	if lane.fruitless != 4 {
		t.Errorf("fruitless=%d, want 4 (existing scoring)", lane.fruitless)
	}
	if _, _, ok := usageLimitExit("ul-claude", "You've hit your monthly spend limit.", errors.New("x")); ok {
		t.Error("claude text must not read as usage_limit")
	}
}

// The real wake loop: a consumer that fails with the live Codex text must be
// dispatched once, not re-dispatched on the 40ms no-progress backoff, and the
// lane must publish usage_limit with a one-hour backoff hold.
func TestWakeLoopUsageLimitWaitsAnHourAndPublishes(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "consumer.sh")
	log := filepath.Join(dir, "fired.txt")
	body := "#!/bin/sh\necho x >> " + log + "\ncat <<'EOF'\n" + liveUsageTail(liveUsageLimit) + "EOF\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	agent := "ul-loop-agent"
	root := wakeTestRoot(t, AgentConfig{ID: agent, Type: "worker", Consumer: ConsumerConfig{Command: []string{script, consumerAgentPlaceholder}}})
	sendItem(t, root, agent, "work never drained")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunWakeLoop(ctx, root, agent, 40*time.Millisecond) }()

	var lane *LaneState
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && lane == nil {
		time.Sleep(50 * time.Millisecond)
		reg, err := LoadThreadRegistry(root)
		if err != nil {
			continue
		}
		for _, thr := range reg.Threads {
			if thr.AgentID == agent && thr.Lane != nil && thr.Lane.LastOutcome == OutcomeUsageLimit && thr.Lane.Hold == HoldBackoff {
				l := *thr.Lane
				lane = &l
			}
		}
	}
	time.Sleep(500 * time.Millisecond) // a 40ms backoff would have re-dispatched many times by now
	cancel()
	<-done
	if lane == nil {
		t.Fatal("lane never published usage_limit with a backoff hold")
	}
	if n := len(consumerLines(t, log)); n != 1 {
		t.Errorf("%d dispatches, want exactly 1 (one-hour wait)", n)
	}
	if d := time.Until(lane.HoldUntil); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("hold until in %s, want ~1h", d)
	}
	if !strings.Contains(lane.LastDetail, "retries hourly") {
		t.Errorf("detail %q", lane.LastDetail)
	}
}

func TestWakeLoopIncompleteOutputUsesNormalBackoff(t *testing.T) {
	for _, tc := range []struct {
		name, exit, outcome, logExit string
	}{{"failed", "1", OutcomeExitedError, "exit status 1"}, {"successful", "0", OutcomeNoProgress, "<nil>"}} {
		t.Run(tc.name, func(t *testing.T) {
			var wakeLog lockedWakeLog
			previousLog := stdlog.Writer()
			stdlog.SetOutput(&wakeLog)
			defer stdlog.SetOutput(previousLog)
			SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
			defer SetLoadAvgFn(nil)
			hermeticDispatchDir(t)
			dir := t.TempDir()
			script := filepath.Join(dir, "consumer.sh")
			log := filepath.Join(dir, "fired.txt")
			body := "#!/bin/sh\necho x >> " + log + "\nsleep 3 &\ncat <<'EOF'\n" + liveUsageTail(liveUsageLimit) + "EOF\nexit " + tc.exit + "\n"
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			agent := "incomplete-output-wake"
			root := wakeTestRoot(t, AgentConfig{ID: agent, Type: "worker", Consumer: ConsumerConfig{Command: []string{script, consumerAgentPlaceholder}}})
			sendItem(t, root, agent, "work")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- RunWakeLoop(ctx, root, agent, 40*time.Millisecond) }()
			var lane *LaneState
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) && lane == nil {
				time.Sleep(50 * time.Millisecond)
				reg, err := LoadThreadRegistry(root)
				if err != nil {
					continue
				}
				for _, thr := range reg.Threads {
					if thr.AgentID == agent && thr.Lane != nil && strings.Contains(thr.Lane.LastDetail, "output incomplete") {
						copy := *thr.Lane
						lane = &copy
					}
				}
			}
			time.Sleep(300 * time.Millisecond)
			cancel()
			<-done
			foundLog := false
			for _, line := range strings.Split(wakeLog.String(), "\n") {
				if strings.Contains(line, "wake-loop "+agent+": consumer output incomplete; provider cause unknown (pid=") &&
					strings.Contains(line, " scored_progress=false exit="+tc.logExit+")") {
					foundLog = true
				}
			}
			if !foundLog {
				t.Fatalf("missing incomplete-output wake log: %s", wakeLog.String())
			}
			if lane == nil || lane.LastOutcome != tc.outcome {
				t.Fatalf("missing honest incomplete-output error: %+v", lane)
			}
			if n := len(consumerLines(t, log)); n < 2 {
				t.Fatalf("%d dispatches, want normal retry after incomplete output", n)
			}
			if d := time.Until(lane.HoldUntil); d > time.Minute {
				t.Fatalf("retry in %s, want normal backoff", d)
			}
		})
	}
}
