//go:build unix

package router

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func admissionConsumer(t *testing.T, body string) *ResolvedConsumer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "consumer.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &ResolvedConsumer{Argv: []string{path}, Env: os.Environ(), Cwd: t.TempDir()}
}

// twoAdmissions races two admitConsumer callers for one agent and returns how
// many of them actually spawned (adopted == false).
func twoAdmissions(t *testing.T, lockDisabled bool) (spawns int) {
	t.Helper()
	root := t.TempDir()
	rc := admissionConsumer(t, "sleep 30")

	oldGrace := consumerKillGrace
	consumerKillGrace = 200 * time.Millisecond
	oldHook := admitAfterAdoptMiss
	// Widen the check-then-spawn window so the unlocked race is deterministic.
	admitAfterAdoptMiss = func() { time.Sleep(150 * time.Millisecond) }
	oldLock := consumerAdmissionLock
	if lockDisabled {
		consumerAdmissionLock = func(string) (func(), error) { return func() {}, nil }
	}
	defer func() {
		consumerAdmissionLock, admitAfterAdoptMiss, consumerKillGrace = oldLock, oldHook, oldGrace
	}()

	type res struct {
		run     *consumerRun
		adopted bool
		err     error
	}
	out := make([]res, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			r, a, e := admitConsumer(root, "race-agent", rc)
			out[i] = res{r, a, e}
		}(i)
	}
	close(start)
	wg.Wait()

	for _, r := range out {
		if r.err != nil {
			t.Fatalf("admitConsumer: %v", r.err)
		}
		if !r.adopted {
			spawns++
		}
		defer func(r res) {
			_ = terminateConsumer(r.run.pid)
			if r.run.done != nil {
				<-r.run.done
			}
		}(r)
	}
	return spawns
}

func TestAdmitConsumer_ConcurrentCallersSpawnExactlyOnce(t *testing.T) {
	if got := twoAdmissions(t, false); got != 1 {
		t.Fatalf("two concurrent admitConsumer callers spawned %d consumers, want exactly 1", got)
	}
}

// Negative control: with the flock disabled through the seam the same race
// produces two spawns, proving the test above is sensitive to the lock.
func TestAdmitConsumer_NegativeControl_NoLockSpawnsTwice(t *testing.T) {
	if got := twoAdmissions(t, true); got != 2 {
		t.Fatalf("with the flock disabled expected 2 spawns (the race), got %d — the exactly-once test cannot detect a missing lock", got)
	}
}

func pidGone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

func TestAdmitConsumer_MarkerWriteFailureRollsBackBeforeReleasingLock(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// Ignores SIGTERM (inherited by children), so only the SIGKILL after the
	// grace period can end it: the rollback window is real.
	rc := admissionConsumer(t, "trap '' TERM\necho $$ > "+pidFile+"\nsleep 30")

	oldGrace := consumerKillGrace
	consumerKillGrace = 500 * time.Millisecond
	defer func() { consumerKillGrace = oldGrace }()

	// Hold admission (via the start-time prober, which runs just before the
	// marker write) until the child has installed its TERM trap, so the
	// rollback below really faces a TERM-ignoring process.
	setPIDStartFn(func(int) string {
		for i := 0; i < 1000; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Introduce the write failure only after the pre-spawn absence check;
		// an already-invalid marker must now be rejected before spawning.
		if err := os.Mkdir(consumerPIDFilePath(root, "rb-agent"), 0o755); err != nil {
			return ""
		}
		return "start-sig"
	})
	defer setPIDStartFn(nil)

	admitErr := make(chan error, 1)
	go func() {
		_, _, err := admitConsumer(root, "rb-agent", rc)
		admitErr <- err
	}()

	var pid int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil {
				pid = p
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		select {
		case e := <-admitErr:
			t.Fatalf("early admit: %v", e)
		default:
		}
		t.Fatal("consumer never started")
	}

	// A second admission must block on the lock for the whole rollback, and
	// when it finally gets the lock the child must be dead.
	gotLock := make(chan bool, 1)
	go func() {
		unlock, err := consumerAdmissionLock(consumerAdmissionLockPath(root, "rb-agent"))
		if err != nil {
			gotLock <- false
			return
		}
		defer unlock()
		gotLock <- pidGone(pid)
	}()

	time.Sleep(150 * time.Millisecond) // inside the grace window: TERM ignored, still alive
	if pidGone(pid) {
		t.Fatal("test premise broken: child died before SIGKILL grace elapsed")
	}
	select {
	case <-gotLock:
		t.Fatal("second caller acquired the admission lock while the rolled-back child was still alive")
	default:
	}

	select {
	case err := <-admitErr:
		if err == nil || !strings.Contains(err.Error(), "publish consumer marker") {
			t.Fatalf("want marker publish error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("admitConsumer did not return")
	}
	select {
	case deadAtAcquire := <-gotLock:
		if !deadAtAcquire {
			t.Fatal("lock was released while the child was still alive")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second caller never acquired the lock after rollback")
	}
}

func TestWriteConsumerPIDFile_ReturnsError(t *testing.T) {
	root := t.TempDir()
	if err := writeConsumerPIDFile(root, "ok", 4242, "t"); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if err := os.Mkdir(consumerPIDFilePath(root, "bad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeConsumerPIDFile(root, "bad", 4242, "t"); err == nil {
		t.Fatal("expected an error when the marker path is unwritable")
	}
}
