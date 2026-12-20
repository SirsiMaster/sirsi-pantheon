//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// The only processes signaled here are children this test starts itself.

// startChild runs `sh -c 'sleep 60' <args...>`: a child whose command line
// carries args verbatim, so it can pose as (or differ from) a watch-router.
func startChild(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", append([]string{"-c", "sleep 8 & wait"}, args...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL); <-done })
	return cmd
}

// exited reports whether cmd stops running within the window (a SIGTERMed
// child is reaped by startChild's Wait goroutine, after which signal 0 fails).
func exited(cmd *exec.Cmd, within time.Duration) bool {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(cmd.Process.Pid, 0) != nil {
			return true
		}
	}
	return false
}

func writePidfile(t *testing.T, threadID string, pid int) string {
	t.Helper()
	pf := watcherPidfile(threadID)
	_ = os.Remove(pf)
	if err := os.WriteFile(pf, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(pf) })
	return pf
}

func watcherThread(tag string) string { return fmt.Sprintf("thr-%s-%d", tag, os.Getpid()) }

// Negative control: our own watch-router for exactly this thread still gets SIGTERM.
func TestKillRouterWatcher_SignalsOwnWatcherForThisThread(t *testing.T) {
	id := watcherThread("own")
	w := startChild(t, "sirsi", "thread", "watch-router", "--thread", id, "--agent", "a")
	pf := writePidfile(t, id, w.Process.Pid)
	killRouterWatcher(id)
	if !exited(w, 3*time.Second) {
		t.Fatal("matching watcher was not terminated")
	}
	if _, err := os.Stat(pf); !os.IsNotExist(err) {
		t.Fatal("pidfile should be removed after handling")
	}
}

func TestKillRouterWatcher_IgnoresStrangersAtTheRecordedPID(t *testing.T) {
	id := watcherThread("str")
	for name, args := range map[string][]string{
		"unrelated process":           {"vim", "notes.txt"},
		"watch-router other thread":   {"sirsi", "thread", "watch-router", "--thread", "thr-someone-else"},
		"thread id only a prefix":     {"sirsi", "thread", "watch-router", "--thread", id + "-longer"},
		"right thread, not a watcher": {"sirsi", "thread", "close", "--thread", id},
	} {
		t.Run(name, func(t *testing.T) {
			c := startChild(t, args...)
			writePidfile(t, id, c.Process.Pid)
			killRouterWatcher(id)
			if exited(c, 500*time.Millisecond) {
				t.Fatalf("signaled a process that is not this thread's watcher: %v", args)
			}
		})
	}
}

func TestKillRouterWatcher_RefusesSymlinkedPidfile(t *testing.T) {
	id := watcherThread("sym")
	w := startChild(t, "sirsi", "thread", "watch-router", "--thread", id)
	real := t.TempDir() + "/real.pid"
	if err := os.WriteFile(real, []byte(strconv.Itoa(w.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	pf := watcherPidfile(id)
	_ = os.Remove(pf)
	if err := os.Symlink(real, pf); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(pf) })
	killRouterWatcher(id)
	if exited(w, 500*time.Millisecond) {
		t.Fatal("followed a symlinked pidfile")
	}
}
