//go:build unix

package router

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Identity tests for terminateConsumer / killGroupAfterGrace: a signal may only
// reach a process group this process spawned, or one whose recorded start time
// is proven to still be the leader's. Every signal here goes through fakeKill;
// nothing touches a real process except the explicit owned-rollback test, which
// kills only a child it started itself.

// helpers — the only place the call shape is spelled.
func termAdopted(pid int, start string) error { return terminateConsumer(pid, start, false) }

func killAfterAdopted(pid int, base string, grace time.Duration) {
	killGroupAfterGrace(pid, base, false, grace)
}
func stubKill(err error) func(int, string, bool) error {
	return func(int, string, bool) error { return err }
}

func TestTerminateConsumer_AdoptedRefusals(t *testing.T) {
	cases := []struct {
		name   string
		start  string // recorded in the marker
		state  PIDState
		holder string // live start time ("" = unreadable)
	}{
		{"marker has no start time", "", PIDAlive, "Mon Jan  1 00:00:00 2099"},
		{"marker has no start time, live unreadable", "", PIDAlive, ""},
		{"recorded start but live start unreadable", "s", PIDAlive, ""},
		{"liveness unknown", "s", PIDUnknown, "s"},
		{"leader gone at signal time", "s", PIDGone, ""},
		{"leader defunct at signal time", "s", PIDDefunct, "s"},
		{"pid reused", "s", PIDAlive, "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sent := fakeKill(t, -1)
			fakeHolder(t, tc.state, tc.holder)
			err := termAdopted(4242, tc.start)
			time.Sleep(30 * time.Millisecond)
			if s := sent(); len(s) != 0 {
				t.Fatalf("signals sent without proof of identity: %v (err %v)", s, err)
			}
			if err == nil {
				t.Fatal("a refused kill must return an error")
			}
		})
	}
}

// Negative control: a proven identity still gets SIGTERM, then SIGKILL when the
// group survives the grace.
func TestTerminateConsumer_AdoptedProvenIdentityTermThenKill(t *testing.T) {
	shortGrace(t)
	sent := fakeKill(t, -1)
	fakeHolder(t, PIDAlive, "s")
	if err := termAdopted(4242, "s"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(sent()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	got := sent()
	if len(got) != 2 || got[0] != syscall.SIGTERM || got[1] != syscall.SIGKILL {
		t.Fatalf("want [SIGTERM SIGKILL], got %v", got)
	}
}

// (c): the check and the baseline used to be two separate reads, so a reuse
// between them made the stranger the baseline. The recorded start is the
// baseline now: a holder that differs at expiry is never signaled.
func TestTerminateConsumer_ReuseAfterCheckNeverBecomesBaseline(t *testing.T) {
	shortGrace(t)
	sent := fakeKill(t, -1)
	var reads atomic.Int32
	setPIDStateFn(func(int) PIDState { return PIDAlive })
	setPIDStartFn(func(int) string {
		if reads.Add(1) == 1 {
			return "recorded" // the identity check sees the real process…
		}
		return "stranger" // …every later read sees whoever reused the pid
	})
	t.Cleanup(func() { setPIDStateFn(nil); setPIDStartFn(nil) })
	if err := termAdopted(4242, "recorded"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * consumerKillGrace)
	for _, s := range sent() {
		if s == syscall.SIGKILL {
			t.Fatalf("SIGKILL reached a reused pid; signals %v", sent())
		}
	}
}

func TestKillGroupAfterGrace_AdoptedUnknownWithholds(t *testing.T) {
	sent := fakeKill(t, -1)
	fakeHolder(t, PIDUnknown, "s")
	killAfterAdopted(4242, "s", 100*time.Millisecond)
	for _, s := range sent() {
		if s == syscall.SIGKILL {
			t.Fatalf("SIGKILL sent while leader liveness was unknown: %v", sent())
		}
	}
}

// The stall policy must not report a kill that was refused as "terminated".
func TestApplyConsumerStall_RefusedKillIsNotReportedTerminated(t *testing.T) {
	stallTerminateFn = stubKill(os.ErrPermission)
	defer func() { stallTerminateFn = terminateConsumer }()
	logs := captureLog(t)
	run := &consumerRun{pid: 4242, startedAt: "s", done: nil}
	t0 := time.Unix(1_800_000_000, 0)
	setPIDStateFn(func(int) PIDState { return PIDAlive })
	setPIDStartFn(func(int) string { return "s" })
	defer func() { setPIDStateFn(nil); setPIDStartFn(nil) }()
	applyConsumerStall("t", run, nil, TaskLoad{}, nil, 1, t0, time.Minute, nil)
	msg := applyConsumerStall("t", run, nil, TaskLoad{}, nil, 1, t0.Add(2*time.Minute), time.Minute, nil)
	if !strings.Contains(msg, "NOT terminated") || strings.Contains(msg, "pid 4242 terminated") {
		t.Fatalf("lastError claims a kill that was refused: %q", msg)
	}
	if !strings.Contains(logs.String(), "NOT terminated") {
		t.Fatalf("refused kill not visible in the log: %q", logs.String())
	}
}

// Negative control for the owned path: the rollback in admitConsumer waits on
// run.done, so an unreadable start time must NOT stop the kill of our own child.
func TestAdmitConsumer_OwnedRollbackWithEmptyStartCompletes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(consumerPIDFilePath(root, "rb-empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	rc := admissionConsumer(t, "trap '' TERM\necho $$ > "+pidFile+"\nsleep 30")
	oldGrace := consumerKillGrace
	consumerKillGrace = 300 * time.Millisecond
	defer func() { consumerKillGrace = oldGrace }()
	setPIDStartFn(func(int) string {
		for i := 0; i < 1000; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return "" // start time unreadable
	})
	defer setPIDStartFn(nil)

	errc := make(chan error, 1)
	go func() {
		_, _, err := admitConsumer(root, "rb-empty", rc)
		errc <- err
	}()
	select {
	case err := <-errc:
		if err == nil || !strings.Contains(err.Error(), "publish consumer marker") {
			t.Fatalf("want marker publish error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("rollback hung: kill of an owned child was refused for want of a start time")
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid == 0 || !pidGone(pid) {
		t.Fatalf("child %d survived the rollback", pid)
	}
}
