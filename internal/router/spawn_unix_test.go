//go:build unix

package router

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeKill installs a signal seam that never touches a real process. Signal 0
// reports ESRCH once it has been probed goneAfter times (negative: never).
func fakeKill(t *testing.T, goneAfter int) func() []syscall.Signal {
	t.Helper()
	var mu sync.Mutex
	var sent []syscall.Signal
	probes := 0
	setKillFn(func(_ int, sig syscall.Signal) error {
		mu.Lock()
		defer mu.Unlock()
		if sig == 0 {
			probes++
			if goneAfter >= 0 && probes > goneAfter {
				return syscall.ESRCH
			}
			return nil
		}
		sent = append(sent, sig)
		return nil
	})
	t.Cleanup(func() { setKillFn(nil) })
	return func() []syscall.Signal {
		mu.Lock()
		defer mu.Unlock()
		return append([]syscall.Signal(nil), sent...)
	}
}

func fakeHolder(t *testing.T, state PIDState, start string) {
	t.Helper()
	setPIDStateFn(func(int) PIDState { return state })
	setPIDStartFn(func(int) string { return start })
	t.Cleanup(func() { setPIDStateFn(nil); setPIDStartFn(nil) })
}

func TestKillGroupAfterGrace(t *testing.T) {
	cases := []struct {
		name      string
		goneAfter int // probes before the group reads empty; -1 never
		state     PIDState
		holder    string // start time of whoever holds pid at expiry
		base      string // start time seen at SIGTERM
		wantKill  bool
	}{
		{"group exits during grace", 2, PIDAlive, "s", "s", false},
		{"pid reused by a different process", -1, PIDAlive, "other", "s", false},
		{"start unreadable while leader exists", -1, PIDAlive, "", "s", false},
		{"no baseline while leader exists", -1, PIDAlive, "s", "", false},
		{"same leader ignores SIGTERM", -1, PIDAlive, "s", "s", true},
		{"leader gone, children remain", -1, PIDGone, "", "s", true},
		{"leader gone at SIGTERM, children remain", -1, PIDGone, "", "", true},
		{"leader state unknown", -1, PIDUnknown, "s", "s", false},
		{"leader state unknown, no baseline", -1, PIDUnknown, "", "", false},
		{"leader defunct, children remain", -1, PIDDefunct, "", "s", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sent := fakeKill(t, tc.goneAfter)
			fakeHolder(t, tc.state, tc.holder)
			killGroupAfterGrace(4242, tc.base, false, 100*time.Millisecond)
			var killed bool
			for _, s := range sent() {
				killed = killed || s == syscall.SIGKILL
			}
			if killed != tc.wantKill {
				t.Fatalf("SIGKILL sent = %v, want %v (signals %v)", killed, tc.wantKill, sent())
			}
		})
	}
}

// An owned child needs no identity: unknown state, no baseline, still killed.
func TestKillGroupAfterGrace_OwnedIgnoresIdentity(t *testing.T) {
	for _, st := range []PIDState{PIDUnknown, PIDAlive, PIDGone} {
		sent := fakeKill(t, -1)
		fakeHolder(t, st, "")
		killGroupAfterGrace(4242, "", true, 100*time.Millisecond)
		var killed bool
		for _, s := range sent() {
			killed = killed || s == syscall.SIGKILL
		}
		if !killed {
			t.Fatalf("owned child not killed with state %q: %v", st, sent())
		}
	}
}

func TestTerminateConsumer_RefusesRecycledPID(t *testing.T) {
	sent := fakeKill(t, -1)
	fakeHolder(t, PIDAlive, "Mon Jan  1 00:00:00 2099")
	if err := terminateConsumer(4242, "Tue Feb  2 00:00:00 2088", false); err == nil {
		t.Fatal("expected an error for a pid now held by a different process")
	}
	if s := sent(); len(s) != 0 {
		t.Fatalf("signals sent to a recycled pid: %v", s)
	}
}

// startConsumerGroup runs script as a Setsid leader (its own process group),
// reaped by a Wait goroutine like dispatchConsumer. The group is killed on cleanup.
func startConsumerGroup(t *testing.T, script string) (pid int, done chan struct{}) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid = cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }) // the group this test created
	done = make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return pid, done
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if b, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(b)) != "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never written", path)
}

func waitGroupGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if syscall.Kill(-pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process group %d survived", pid)
}

func shortGrace(t *testing.T) {
	old := consumerKillGrace
	consumerKillGrace = 300 * time.Millisecond
	t.Cleanup(func() { consumerKillGrace = old })
}

func TestTerminateConsumer_KillsChildOfExitedLeader(t *testing.T) {
	shortGrace(t)
	ready := filepath.Join(t.TempDir(), "child.pid")
	// The leader exits at once; its child ignores SIGTERM and stays in the group.
	pid, done := startConsumerGroup(t, `sh -c 'trap "" TERM; echo $$ > `+ready+`; exec sleep 60' & exit 0`)
	<-done
	waitFile(t, ready)
	if err := terminateConsumer(pid, "", true); err != nil {
		t.Fatal(err)
	}
	waitGroupGone(t, pid)
}

func TestTerminateConsumer_KillsSIGTERMIgnoringLeader(t *testing.T) {
	shortGrace(t)
	ready := filepath.Join(t.TempDir(), "leader.pid")
	pid, done := startConsumerGroup(t, `trap "" TERM; echo $$ > `+ready+`; sleep 60`)
	waitFile(t, ready)
	if b, _ := os.ReadFile(ready); strings.TrimSpace(string(b)) != strconv.Itoa(pid) {
		t.Fatalf("leader pid %q != %d", b, pid)
	}
	if err := terminateConsumer(pid, PIDStartTimeOf(pid), true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM-ignoring leader was never killed")
	}
}
