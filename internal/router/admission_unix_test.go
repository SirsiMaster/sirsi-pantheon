//go:build unix

package router

import (
	"errors"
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
			_ = terminateConsumer(r.run.pid, r.run.startedAt, r.run.done != nil)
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
	// A directory where the marker file belongs makes the pidfile write fail.
	if err := os.Mkdir(consumerPIDFilePath(root, "rb-agent"), 0o755); err != nil {
		t.Fatal(err)
	}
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

// All contenders see the same free capacity at the advisory gate. The
// post-adoption hook widens the race on the pre-fix path as a control.
func TestSlotBurst(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		occupied, contenders int
	}{
		{"one remaining", 2, 2}, {"empty host", 0, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SIRSI_MAX_CONSUMERS", "3")
			root := t.TempDir()
			for i := 0; i < tc.occupied; i++ {
				writeMarker(t, root, "old-"+strconv.Itoa(i), os.Getpid())
			}
			rc := admissionConsumer(t, "exec sleep 30")
			old := admitAfterAdoptMiss
			admitAfterAdoptMiss = func() { time.Sleep(25 * time.Millisecond) }
			defer func() { admitAfterAdoptMiss = old }()
			ready := make(chan struct{})
			results := make(chan *consumerRun, tc.contenders)
			for i := 0; i < tc.contenders; i++ {
				go func() {
					<-ready
					result, adopted, err := admitConsumer(root, "job-"+strconv.Itoa(i), rc)
					if adopted {
						t.Error("unexpected adoption across lanes")
					}
					if err != nil && !errors.Is(err, errSlotsBusy) {
						t.Error(err)
					}
					results <- result
				}()
			}
			close(ready)
			count := tc.occupied
			for i := 0; i < tc.contenders; i++ {
				if r := <-results; r != nil {
					count++
					defer stopSlotWorker(t, r)
				}
			}
			if count != 3 {
				t.Fatalf("admitted %d, want 3", count)
			}
		})
	}
}

func stopSlotWorker(t *testing.T, run *consumerRun) {
	t.Helper()
	if err := terminateConsumer(run.pid, run.startedAt, true); err != nil {
		t.Error(err)
	}
	select {
	case <-run.done:
	case <-time.After(5 * time.Second):
		t.Error("worker did not exit")
	}
}

func TestSlotStartFailureAndReservedCapacity(t *testing.T) {
	t.Setenv("SIRSI_MAX_CONSUMERS", "1")
	root := t.TempDir()
	fail := admissionConsumer(t, "exit 0")
	fail.Cwd = filepath.Join(root, "missing")
	if _, _, err := admitConsumer(root, "missing", fail); err == nil {
		t.Fatal("invalid working directory admitted")
	}
	if got := runningConsumersExcept(root, ""); got != 0 {
		t.Fatalf("failed start leaked %d slots", got)
	}
	writeMarker(t, root, "existing", os.Getpid())
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(`{"agents":{"one":{"id":"one","consumer":{"reserved_slot":true}},"two":{"id":"two","consumer":{"reserved_slot":true}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	rc := admissionConsumer(t, "exec sleep 30")
	run, _, err := admitConsumer(root, "one", rc)
	if err != nil {
		t.Fatal(err)
	}
	defer stopSlotWorker(t, run)
	for _, id := range []string{"two", "ordinary"} {
		if other, _, err := admitConsumer(root, id, rc); !errors.Is(err, errSlotsBusy) {
			if other != nil {
				stopSlotWorker(t, other)
			}
			t.Fatalf("exceeded shared reserve: %s: %v", id, err)
		}
	}
}

func TestSlotTimeout(t *testing.T) {
	root := t.TempDir()
	unlock, err := lockConsumerAdmission(filepath.Join(root, "wake-host.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	_, _, err = admitConsumer(root, "wait", admissionConsumer(t, "exit 1"))
	if !errors.Is(err, errSlotsBusy) || !errors.Is(err, syscall.EWOULDBLOCK) || time.Since(start) > 4*time.Second {
		t.Fatalf("expected bounded refusal, got %v", err)
	}
}

// Model a dispatcher disappearing before PID publication. The helper exits
// without Go defers, leaving the same files the next process sees on restart.
func TestSlotCrash(t *testing.T) {
	if root := os.Getenv("TEST_DISPATCH_CRASH_DIR"); root != "" {
		setPIDStartFn(func(pid int) string { os.Exit(71); return "" })
		_, _, err := admitConsumer(root, "first", &ResolvedConsumer{Argv: []string{"/bin/sh", "-c", `echo ready > ready; exec sleep 3`}, Cwd: root, Env: os.Environ(), scopedStore: true})
		t.Fatalf("expected dispatcher exit: %v", err)
	}
	t.Setenv("SIRSI_MAX_CONSUMERS", "1")
	root := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestSlotCrash$")
	child.Env = append(os.Environ(), "TEST_DISPATCH_CRASH_DIR="+root)
	if err := child.Run(); err == nil || child.ProcessState == nil || child.ProcessState.ExitCode() != 71 {
		t.Fatalf("expected simulated dispatcher crash, got %v", err)
	}
	until := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("detached worker never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	files, err := filepath.Glob(filepath.Join(root, "*.pid.pending-*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one crash receipt: %v %v", files, err)
	}
	ageReservation(t, files[0])
	if got := runningConsumersExcept(root, ""); got != 1 {
		t.Fatalf("live orphan counted %d times", got)
	}
	for _, id := range []string{"first", "other"} {
		if _, _, err := admitConsumer(root, id, admissionConsumer(t, "exit 1")); !errors.Is(err, errSlotsBusy) {
			t.Fatalf("unprotected orphan for %s: %v", id, err)
		}
	}
	deadline := time.Now().Add(6 * time.Second)
	for runningConsumersExcept(root, "") > 0 && time.Now().Before(deadline) {
		time.Sleep(40 * time.Millisecond)
	}
	slot, err := reserveConsumerSlot(root, "next", 1)
	if err != nil {
		t.Fatal(err)
	}
	slot.close()
	if _, err = os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatalf("orphan receipt remains: %v", err)
	}
}

func ageReservation(t *testing.T, path string) {
	t.Helper()
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
}

func TestSlotReservationWithoutChild(t *testing.T) {
	root := t.TempDir()
	slot, err := reserveConsumerSlot(root, "old", 1)
	if err != nil {
		t.Fatal(err)
	}
	path := slot.file.Name()
	if err := slot.file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveConsumerSlot(root, "new", 1); !errors.Is(err, errSlotsBusy) {
		t.Fatalf("lost fresh reservation: %v", err)
	}
	ageReservation(t, path)
	next, err := reserveConsumerSlot(root, "new", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer next.close()
	ageReservation(t, next.file.Name())
	if _, err := reserveConsumerSlot(root, "last", 1); !errors.Is(err, errSlotsBusy) {
		t.Fatalf("reclaimed inherited lock: %v", err)
	}
}

// A legacy caller takes only the lane lock. Its completed publication
// must be adopted even if that worker fills the final host slot.
func TestSlotLegacyPublisher(t *testing.T) {
	t.Setenv("SIRSI_MAX_CONSUMERS", "1")
	root := t.TempDir()
	unlock, err := lockConsumerAdmission(consumerAdmissionLockPath(root, "legacy"))
	if err != nil {
		t.Fatal(err)
	}
	rc := admissionConsumer(t, "exec sleep 30")
	outcome := make(chan error, 1)
	go func() {
		run, adopted, e := admitConsumer(root, "legacy", rc)
		if e == nil && (!adopted || run.pid != os.Getpid()) {
			e = errors.New("missed the legacy worker")
		}
		outcome <- e
	}()
	writeMarker(t, root, "legacy", os.Getpid())
	unlock()
	if err := <-outcome; err != nil {
		t.Fatal(err)
	}
	if run, _, err := admitConsumer(root, "another", rc); !errors.Is(err, errSlotsBusy) {
		if run != nil {
			stopSlotWorker(t, run)
		}
		t.Fatalf("ignored legacy marker: %v", err)
	}
}

func TestSlotDamagedFilesHoldOneEach(t *testing.T) {
	t.Setenv("SIRSI_MAX_CONSUMERS", "3")
	root := t.TempDir()
	path := consumerPIDFilePath(root, "unfinished") + ".pending-broken"
	if err := os.WriteFile(path, []byte("garbage"), 0600); err != nil {
		t.Fatal(err)
	}
	recent := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(path, recent, recent); err != nil {
		t.Fatal(err)
	}
	// Even a privileged test process cannot read a directory as a PID.
	if err := os.Mkdir(consumerPIDFilePath(root, "broken"), 0700); err != nil {
		t.Fatal(err)
	}
	if n, err := countConsumerSlots(root, "", true); err != nil || n != 2 {
		t.Fatalf("expected two occupied slots: %d %v", n, err)
	}
	run, _, err := admitConsumer(root, "free", admissionConsumer(t, "exec sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	defer stopSlotWorker(t, run)
	if n, err := countConsumerSlots(root, "", true); err != nil || n != 3 {
		t.Fatalf("expected full host: %d %v", n, err)
	}
	ageReservation(t, path)
	if n, err := countConsumerSlots(root, "", true); err != nil || n != 2 {
		t.Fatalf("expected one stale slot reclaimed: %d %v", n, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired receipt remains: %v", err)
	}
}

func TestSlotTimeoutRetriesNextTick(t *testing.T) {
	root := informerEnv(t)
	rc, path := loggingConsumer(t)
	const id = "slot-waiter"
	now := time.Now()
	writeItem(t, root, "20261207-000004-w", "owner", id, "open", "open", now.UTC(), time.Time{})
	l := newInformerLane(root, id, rc)
	release, err := lockConsumerAdmission(filepath.Join(root, "wake-host.lock"))
	if err != nil {
		t.Fatal(err)
	}
	l.pass(now)
	release()
	if !l.next.IsZero() || l.run != nil || l.fruitless != 0 || spawnCount(path, 0) != 0 {
		t.Fatal("busy admission charged a failed start")
	}
	l.pass(time.Now())
	if spawnCount(path, 1) != 1 {
		t.Fatal("did not start at next tick")
	}
}

// Empty means the launcher never recorded a process. A nonempty, unreadable
// PID could belong to a started worker, so keep that one slot for an hour.
func TestSlotPendingRecoverySameAgent(t *testing.T) {
	t.Setenv("SIRSI_MAX_CONSUMERS", "2")
	for _, tc := range []struct {
		name, body string
		age        time.Duration
		busy       bool
	}{
		{"empty", "", 6 * time.Second, false},
		{"fresh", "", 0, true},
		{"malformed", "broken", time.Minute, true},
		{"expired", "broken", 61 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			pending := consumerPIDFilePath(root, "resume") + ".pending-orphan"
			if err := os.WriteFile(pending, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().Add(-tc.age)
			if err := os.Chtimes(pending, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			rc := admissionConsumer(t, "exec sleep 30")
			run, _, err := admitConsumer(root, "resume", rc)
			if run != nil {
				defer stopSlotWorker(t, run)
			}
			if tc.busy {
				if !errors.Is(err, errSlotsBusy) || run != nil {
					t.Fatalf("reservation lost: %v", err)
				}
				other, _, err := admitConsumer(root, "other", rc)
				if err != nil {
					t.Fatal(err)
				}
				defer stopSlotWorker(t, other)
			} else if err != nil || run == nil {
				t.Fatalf("expired reservation held same agent: %v", err)
			}
		})
	}
}
