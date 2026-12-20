//go:build unix

package router

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// threadConsumer records "<prompt>|<SIRSI_THREAD_ID>" per spawn in the returned args
// file, and its pid in the pids file (killed on cleanup), so a test can read exactly
// what the worker was told and what it inherited.
func threadConsumer(t *testing.T) (rc *ResolvedConsumer, pids, args string) {
	t.Helper()
	dir := t.TempDir()
	pids, args = dir+"/pids.log", dir+"/args.log"
	rc = admissionConsumer(t, "echo $$ >> "+pids+"\necho \"$1|$SIRSI_THREAD_ID\" >> "+args+"\nexec sleep 30")
	rc.Argv = append(rc.Argv, "Your worker thread id is {{thread}}")
	t.Cleanup(func() {
		for _, pid := range spawnPIDs(pids) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return rc, pids, args
}

func fakeThread(t *testing.T, id string, err error) {
	t.Helper()
	old := informerThreadFn
	informerThreadFn = func(string, string) (string, error) { return id, err }
	t.Cleanup(func() { informerThreadFn = old })
}

func spawnLines(logPath string) []string {
	b, _ := os.ReadFile(logPath)
	return strings.Fields(strings.ReplaceAll(string(b), "\n", " "))
}

// 1: a dispatch with a live thread hands the worker the id, in the prompt and in env.
func TestInformerThread_DispatchCarriesThreadID(t *testing.T) {
	root := informerEnv(t)
	rc, _, args := threadConsumer(t)
	fakeThread(t, "thr-live0001", nil)
	writeItem(t, root, "20261220-000001-a", "owner", "thr-agent", "open", "open", time.Now().UTC(), time.Time{})
	newInformerLane(root, "thr-agent", rc).pass(time.Now())
	if !waitFor(func() bool { return len(spawnLines(args)) > 0 }) {
		t.Fatal("no worker was spawned")
	}
	b, _ := os.ReadFile(args)
	if got, want := strings.TrimSpace(string(b)), "Your worker thread id is thr-live0001|thr-live0001"; got != want {
		t.Fatalf("worker saw %q, want %q", got, want)
	}
}

func waitFor(cond func() bool) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return cond()
}

// 2: the id changes between dispatches (a wake loop restart): the second worker
// gets the new id, and the stored template is never rewritten.
func TestInformerThread_SecondDispatchGetsNewID(t *testing.T) {
	root := informerEnv(t)
	rc, _, _ := threadConsumer(t)
	rc.Env = append(rc.Env, "KEEP=1")
	wantArgv, wantEnv := append([]string(nil), rc.Argv...), append([]string(nil), rc.Env...)
	lane := newInformerLane(root, "thr-agent2", rc)

	fakeThread(t, "thr-first", nil)
	a, ok := lane.consumerWithThread()
	if !ok || !strings.HasSuffix(a.Argv[1], "thr-first") || !containsEnv(a.Env, "SIRSI_THREAD_ID=thr-first") {
		t.Fatalf("first bind wrong: ok=%v argv=%v", ok, a.Argv)
	}
	fakeThread(t, "thr-second", nil)
	b, ok := lane.consumerWithThread()
	if !ok || !strings.HasSuffix(b.Argv[1], "thr-second") || !containsEnv(b.Env, "SIRSI_THREAD_ID=thr-second") {
		t.Fatalf("second bind kept the old id: ok=%v argv=%v env-has-first=%v", ok, b.Argv, containsEnv(b.Env, "SIRSI_THREAD_ID=thr-first"))
	}
	if strings.Join(lane.consumer.Argv, "\x00") != strings.Join(wantArgv, "\x00") ||
		strings.Join(lane.consumer.Env, "\x00") != strings.Join(wantEnv, "\x00") {
		t.Fatalf("template was mutated: argv=%v", lane.consumer.Argv)
	}
	if !strings.HasSuffix(a.Argv[1], "thr-first") {
		t.Fatalf("the first worker's argv was rewritten by the second bind: %v", a.Argv)
	}
}

func containsEnv(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// 3: no live thread: nothing is spawned, one HELD line over several passes; when a
// thread appears the next pass dispatches.
func TestInformerThread_NoThreadHoldsOnceThenDispatches(t *testing.T) {
	root := informerEnv(t)
	rc, logPath, args := threadConsumer(t)
	buf := captureLog(t)
	fakeThread(t, "", nil)
	writeItem(t, root, "20261220-000003-a", "owner", "thr-agent3", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "thr-agent3", rc)
	for i := 0; i < 4; i++ {
		lane.pass(time.Now())
	}
	if got := spawnCount(logPath, 0); got != 0 {
		t.Fatalf("spawned %d workers with no thread", got)
	}
	if n := strings.Count(buf.String(), "dispatch HELD: no live wake-loop thread"); n != 1 {
		t.Fatalf("HELD lines = %d, want 1:\n%s", n, buf.String())
	}
	fakeThread(t, "thr-arrived", nil)
	lane.pass(time.Now())
	if !waitFor(func() bool { return len(spawnLines(args)) > 0 }) {
		t.Fatal("no dispatch after the thread appeared")
	}
	if !strings.Contains(buf.String(), "wake-loop thread thr-arrived found") {
		t.Fatalf("no resume line:\n%s", buf.String())
	}
}

// 4: only this host's live wake-loop thread of this agent counts.
func TestNewestLiveWakeThread_HostAndLiveness(t *testing.T) {
	const me, agent = "machine-a", "lane-x"
	deadPID := 999999
	setPIDStateFn(func(pid int) PIDState {
		if pid == deadPID {
			return PIDGone
		}
		return PIDAlive
	})
	t.Cleanup(func() { setPIDStateFn(nil) })
	base := time.Now().Add(-time.Hour)
	mk := func(id string, mut func(*Thread)) *Thread {
		th := &Thread{ThreadID: id, AgentID: agent, Surface: surfaceWorker, WakeMechanism: WakeLaunchAgent,
			PID: os.Getpid(), MachineID: me, Status: ThreadStatusActive, StartedAt: base}
		mut(th)
		return th
	}
	threads := map[string]*Thread{
		"good":     mk("good", func(*Thread) {}),
		"older":    mk("older", func(th *Thread) { th.StartedAt = base.Add(-time.Hour) }),
		"foreign":  mk("foreign", func(th *Thread) { th.MachineID = "machine-b"; th.StartedAt = base.Add(time.Minute) }),
		"nomachid": mk("nomachid", func(th *Thread) { th.MachineID = ""; th.StartedAt = base.Add(time.Minute) }),
		"dead":     mk("dead", func(th *Thread) { th.PID = deadPID; th.StartedAt = base.Add(2 * time.Minute) }),
		"closed":   mk("closed", func(th *Thread) { th.Status = ThreadStatusClosed; th.StartedAt = base.Add(3 * time.Minute) }),
		"other":    mk("other", func(th *Thread) { th.AgentID = "lane-y"; th.StartedAt = base.Add(4 * time.Minute) }),
		"session":  mk("session", func(th *Thread) { th.Surface = "claude"; th.StartedAt = base.Add(5 * time.Minute) }),
	}
	if got := newestLiveWakeThread(threads, agent, me); got != "good" {
		t.Fatalf("picked %q, want good", got)
	}
	if got := newestLiveWakeThread(threads, agent, ""); got != "" {
		t.Fatalf("with no machine id picked %q, want none", got)
	}
	delete(threads, "good")
	delete(threads, "older")
	if got := newestLiveWakeThread(threads, agent, me); got != "" {
		t.Fatalf("only foreign/dead/closed/other threads left, picked %q", got)
	}
}

// The real resolver reads the registry: a thread registered here is found, and the
// lookup registers nothing.
func TestLiveWakeThreadOnThisHost_ReadsRegistry(t *testing.T) {
	root := informerEnv(t)
	thr, err := RegisterThread(root, &Thread{ThreadID: "thr-regd0001", AgentID: "reg-agent", Surface: surfaceWorker,
		WakeMechanism: WakeLaunchAgent, PID: os.Getpid(), Status: ThreadStatusActive})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	before, _ := LoadThreadRegistry(root)
	got, err := liveWakeThreadOnThisHost(root, "reg-agent")
	if err != nil || got != thr.ThreadID {
		t.Fatalf("got %q err=%v, want %q", got, err, thr.ThreadID)
	}
	if got, _ := liveWakeThreadOnThisHost(root, "no-such-agent"); got != "" {
		t.Fatalf("found %q for an agent with no thread", got)
	}
	after, _ := LoadThreadRegistry(root)
	if len(after.Threads) != len(before.Threads) || !after.Threads[thr.ThreadID].LastSeenAt.Equal(before.Threads[thr.ThreadID].LastSeenAt) {
		t.Fatal("the lookup modified the thread registry")
	}
}

// 5: a lookup error holds the lane; nothing is spawned.
func TestInformerThread_LookupErrorHolds(t *testing.T) {
	root := informerEnv(t)
	rc, logPath, _ := threadConsumer(t)
	buf := captureLog(t)
	fakeThread(t, "", errors.New("relay down"))
	writeItem(t, root, "20261220-000005-a", "owner", "thr-agent5", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "thr-agent5", rc)
	lane.pass(time.Now())
	lane.pass(time.Now())
	if got := spawnCount(logPath, 0); got != 0 {
		t.Fatalf("spawned %d workers after a lookup error", got)
	}
	if n := strings.Count(buf.String(), "dispatch HELD: wake-loop thread lookup failed: relay down"); n != 1 {
		t.Fatalf("HELD lines = %d, want 1:\n%s", n, buf.String())
	}
}

// A consumer that never asks for the thread keeps its old behavior when none exists.
func TestInformerThread_NoPlaceholderIsNotHeld(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	fakeThread(t, "", nil)
	writeItem(t, root, "20261220-000006-a", "owner", "thr-agent6", "open", "open", time.Now().UTC(), time.Time{})
	newInformerLane(root, "thr-agent6", rc).pass(time.Now())
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("spawns = %d, want 1", got)
	}
}
