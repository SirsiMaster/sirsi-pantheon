//go:build unix

package router

import (
	"bytes"
	"context"
	"fmt"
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

type sharedLockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *sharedLockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *sharedLockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func sharedTestWait(path string) error {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := os.Stat(path); e == nil {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for fixture %s", filepath.Base(path))
}
func sharedTestSignal(path string) error { return os.WriteFile(path, []byte("ready"), 0600) }

// This drives the actual wake loop and informer pass in separate test processes,
// each launching the same real sleeping consumer. The negative-control wake
// adapter reproduces the former direct dispatch/marker behavior, not a second
// call to admitConsumer masquerading as the wake path.
func TestSharedAdmissionCausalProcesses(t *testing.T) {
	root := os.Getenv("SHARED_FIXTURE_ROOT")
	role := os.Getenv("SHARED_FIXTURE_ROLE")
	if role != "" {
		SetLoadAvgFn(func() (float64, bool) { return 0, true })
		setAttendedLiveFn(func(string, string) bool { return false })
		setLaneGrantFn(func(string, string) bool { return true })
		agent := "causal-agent"
		switch role {
		case "wake":
			negative := os.Getenv("SHARED_NEGATIVE") == "1"
			var owned *consumerRun
			wakeBeforeAdmit = func() {
				if e := sharedTestSignal(filepath.Join(root, "wake-ready")); e != nil {
					panic(e)
				}
				if e := sharedTestWait(filepath.Join(root, "wake-go")); e != nil {
					panic(e)
				}
				if !negative {
					consumerAdmissionLock = func(path string) (func(), error) {
						f, e := os.OpenFile(path, os.O_RDWR, 0)
						if e != nil {
							return nil, e
						}
						e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
						if e == nil {
							_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
							_ = f.Close()
							return nil, fmt.Errorf("fixture lock was not contended")
						}
						if e != syscall.EWOULDBLOCK && e != syscall.EAGAIN {
							_ = f.Close()
							return nil, e
						}
						_ = f.Close()
						if e = sharedTestSignal(filepath.Join(root, "wake-lock-contended")); e != nil {
							return nil, e
						}
						return lockConsumerAdmission(path)
					}
				}
				wakeConsumerAdmit = func(root, agent string, rc *ResolvedConsumer) (*consumerRun, bool, error) {
					var r *consumerRun
					var adopted bool
					var e error
					if negative {
						r, e = dispatchConsumer(rc)
						if e == nil {
							r.startedAt = getPIDStartFn()(r.pid)
							_ = writeConsumerPIDFile(root, agent, r.pid, r.startedAt)
						}
					} else {
						r, adopted, e = admitConsumer(root, agent, rc)
					}
					if e != nil {
						return r, adopted, e
					}
					if !adopted {
						owned = r
					}
					name := "wake-spawned"
					if adopted {
						name = "wake-adopted"
					}
					if e = sharedTestSignal(filepath.Join(root, name)); e != nil {
						return nil, false, e
					}
					if e = sharedTestWait(filepath.Join(root, "wake-finish")); e != nil {
						return nil, false, e
					}
					return r, adopted, nil
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			go func() {
				if sharedTestWait(filepath.Join(root, "stop")) == nil {
					cancel()
				}
			}()
			if e := RunWakeLoop(ctx, root, agent, 50*time.Millisecond); e != nil {
				t.Fatal(e)
			}
			if owned != nil {
				select {
				case <-owned.done:
				case <-time.After(8 * time.Second):
					t.Fatal("wake did not reap owned consumer")
				}
			}
		case "informer":
			admitAfterAdoptMiss = func() {
				if e := sharedTestSignal(filepath.Join(root, "informer-locked")); e != nil {
					panic(e)
				}
				if e := sharedTestWait(filepath.Join(root, "unlock")); e != nil {
					panic(e)
				}
			}
			rc := &ResolvedConsumer{Argv: []string{os.Getenv("SHARED_CONSUMER")}, Env: os.Environ(), Cwd: root}
			lane := newInformerLane(root, agent, rc)
			lane.pass(time.Now())
			if lane.run == nil || lane.run.done == nil {
				t.Fatal("informer did not own a consumer")
			}
			select {
			case <-lane.run.done:
			case <-time.After(8 * time.Second):
				t.Fatal("informer did not reap owned consumer")
			}
		default:
			t.Fatal("unknown role")
		}
		return
	}
	for _, negative := range []bool{false, true} {
		t.Run(strconv.FormatBool(negative), func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			t.Setenv("SIRSI_MAX_CONSUMERS", "50")
			t.Setenv("MAAT_RAILS_LOCK", filepath.Join(t.TempDir(), "absent"))
			dir := t.TempDir()
			log := filepath.Join(dir, "spawn.log")
			script := filepath.Join(dir, "consumer.sh")
			stopConsumer := filepath.Join(dir, "consumer-stop")
			body := fmt.Sprintf("#!/bin/sh\necho $$ >> %q\ni=0\nwhile [ ! -f %q ] && [ \"$i\" -lt 200 ]; do sleep 0.05; i=$((i+1)); done\n", log, stopConsumer)
			if e := os.WriteFile(script, []byte(body), 0700); e != nil {
				t.Fatal(e)
			}
			root := wakeTestRoot(t, AgentConfig{ID: "causal-agent", Type: "worker", Consumer: ConsumerConfig{Command: []string{script, consumerAgentPlaceholder}}})
			sendItem(t, root, "causal-agent", "fixture")
			var wakeOut, informerOut sharedLockedBuffer
			command := func(role string, output *sharedLockedBuffer) *exec.Cmd {
				c := exec.Command(os.Args[0], "-test.run=^TestSharedAdmissionCausalProcesses$")
				c.Env = append(os.Environ(), "SHARED_FIXTURE_ROOT="+root, "SHARED_FIXTURE_ROLE="+role, "SHARED_CONSUMER="+script)
				if negative {
					c.Env = append(c.Env, "SHARED_NEGATIVE=1")
				}
				c.Stdout = output
				c.Stderr = output
				return c
			}
			wake := command("wake", &wakeOut)
			if e := wake.Start(); e != nil {
				t.Fatal(e)
			}
			var informer *exec.Cmd
			wakeWaited, informerWaited := false, false
			reap := func(c *exec.Cmd) {
				if c == nil || c.Process == nil {
					return
				}
				done := make(chan struct{})
				go func() { _ = c.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(12 * time.Second):
					_ = c.Process.Kill()
					<-done
				}
			}
			t.Cleanup(func() {
				for _, p := range []string{"unlock", "wake-finish", "stop"} {
					_ = sharedTestSignal(filepath.Join(root, p))
				}
				_ = sharedTestSignal(stopConsumer)
				if !informerWaited {
					reap(informer)
				}
				if !wakeWaited {
					reap(wake)
				}
			})
			if e := sharedTestWait(filepath.Join(root, "wake-ready")); e != nil {
				t.Fatalf("%v wake=%s", e, wakeOut.String())
			}
			informer = command("informer", &informerOut)
			if e := informer.Start(); e != nil {
				t.Fatal(e)
			}
			if e := sharedTestWait(filepath.Join(root, "informer-locked")); e != nil {
				t.Fatalf("%v informer=%s", e, informerOut.String())
			}
			if e := sharedTestSignal(filepath.Join(root, "wake-go")); e != nil {
				t.Fatal(e)
			}
			if negative {
				if e := sharedTestWait(filepath.Join(root, "wake-spawned")); e != nil {
					t.Fatalf("negative wake did not spawn: %v %s", e, wakeOut.String())
				}
			} else {
				if e := sharedTestWait(filepath.Join(root, "wake-lock-contended")); e != nil {
					t.Fatalf("wake did not attempt contended lock: %v %s", e, wakeOut.String())
				}
				if got := len(consumerLines(t, log)); got != 0 {
					t.Fatalf("wake spawned while lock held: %d", got)
				}
			}
			if e := sharedTestSignal(filepath.Join(root, "unlock")); e != nil {
				t.Fatal(e)
			}
			if !negative {
				if e := sharedTestWait(filepath.Join(root, "wake-adopted")); e != nil {
					t.Fatalf("wake did not adopt: %v %s", e, wakeOut.String())
				}
			}
			want := 1
			if negative {
				want = 2
			}
			if got := len(mustAwaitConsumerLines(t, log, want)); got != want {
				t.Fatalf("spawn count=%d want=%d", got, want)
			}
			for _, p := range []string{"stop", "wake-finish"} {
				if e := sharedTestSignal(filepath.Join(root, p)); e != nil {
					t.Fatal(e)
				}
			}
			if e := sharedTestSignal(stopConsumer); e != nil {
				t.Fatal(e)
			}
			e := informer.Wait()
			informerWaited = true
			if e != nil {
				t.Fatalf("informer: %v %s", e, informerOut.String())
			}
			e = wake.Wait()
			wakeWaited = true
			if e != nil {
				t.Fatalf("wake: %v %s", e, wakeOut.String())
			}
			if got := len(consumerLines(t, log)); got != want {
				t.Fatalf("final spawn count=%d want=%d", got, want)
			}
		})
	}
}

func TestSharedAdmissionOwnedMarkerCleanup(t *testing.T) {
	root := t.TempDir()
	agent := "lane"
	unlock, e := lockConsumerAdmission(consumerAdmissionLockPath(root, agent))
	if e != nil {
		t.Fatal(e)
	}
	unlock()
	done := make(chan struct{})
	close(done)
	oldFile, e := writeOwnedConsumerPIDFile(root, agent, 101, "old")
	if e != nil {
		t.Fatal(e)
	}
	defer oldFile.Close()
	old := &consumerRun{pid: 101, startedAt: "old", markerFile: oldFile, done: done}
	newFile, e := writeOwnedConsumerPIDFile(root, agent, 101, "old")
	if e != nil {
		t.Fatal(e)
	}
	defer newFile.Close()
	if e = clearOwnedConsumerMarker(root, agent, old); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(consumerPIDFilePath(root, agent)); e != nil {
		t.Fatalf("different inode removed: %v", e)
	}
	current := &consumerRun{pid: 101, startedAt: "old", markerFile: newFile, done: done}
	if e = clearOwnedConsumerMarker(root, agent, current); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(consumerPIDFilePath(root, agent)); !os.IsNotExist(e) {
		t.Fatalf("matching marker remains: %v", e)
	}
}
func TestSharedAdmissionCleanupDoesNotCreateLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	f, e := os.CreateTemp(t.TempDir(), "owned")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	done := make(chan struct{})
	close(done)
	if e = clearOwnedConsumerMarker(root, "lane", &consumerRun{pid: 101, startedAt: "generation", markerFile: f, done: done}); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(root); !os.IsNotExist(e) {
		t.Fatalf("cleanup created directory: %v", e)
	}
}

// The permission cases run as a non-root account and keep an owned, real child
// alive throughout; no process is signaled through a numeric PID.
func TestSharedAdmissionLiveMarkerUncertainty(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-denial fixture requires non-root")
	}
	cmd := exec.Command("/bin/sleep", "30")
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	start := PIDStartTimeOf(pid)
	if start == "" {
		t.Fatal("fixture child start identity unavailable")
	}
	for _, tc := range []struct {
		name, body, want string
		mode             os.FileMode
	}{
		{"malformed", "not-a-pid\n" + start + "\n", "invalid identity", 0600},
		{"missing-start", fmt.Sprintf("%d\n", pid), "incomplete identity", 0600},
		{"unreadable", fmt.Sprintf("%d\n%s\n", pid, start), "read consumer marker", 0000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			p := consumerPIDFilePath(root, "lane")
			if e := os.WriteFile(p, []byte(tc.body), 0600); e != nil {
				t.Fatal(e)
			}
			if e := os.Chmod(p, tc.mode); e != nil {
				t.Fatal(e)
			}
			defer os.Chmod(p, 0600)
			sentinel := filepath.Join(t.TempDir(), "spawned")
			script := filepath.Join(t.TempDir(), "consumer.sh")
			if e := os.WriteFile(script, []byte("#!/bin/sh\necho spawned > "+strconv.Quote(sentinel)+"\n"), 0700); e != nil {
				t.Fatal(e)
			}
			rc := &ResolvedConsumer{Argv: []string{script}, Env: os.Environ(), Cwd: root}
			if _, _, e := admitConsumer(root, "lane", rc); e == nil || !strings.Contains(e.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, e)
			}
			if _, e := os.Stat(sentinel); !os.IsNotExist(e) {
				t.Fatalf("unexpected spawn: %v", e)
			}
			if e := cmd.Process.Signal(syscall.Signal(0)); e != nil {
				t.Fatalf("owned fixture child not alive: %v", e)
			}
			if _, e := os.Lstat(p); e != nil {
				t.Fatalf("uncertain marker removed: %v", e)
			}
		})
	}
}

func TestSharedAdmissionIdentityAndRemovalUncertainty(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-denial fixture requires non-root")
	}
	root := t.TempDir()
	agent := "lane"
	unlock, e := lockConsumerAdmission(consumerAdmissionLockPath(root, agent))
	if e != nil {
		t.Fatal(e)
	}
	unlock()
	p := consumerPIDFilePath(root, agent)
	if e := writeConsumerPIDFile(root, agent, 4242, "identity"); e != nil {
		t.Fatal(e)
	}
	oldState, oldStart := getPIDStateFn(), getPIDStartFn()
	defer setPIDStateFn(oldState)
	defer setPIDStartFn(oldStart)
	setPIDStateFn(func(int) PIDState { return PIDUnknown })
	if _, e := adoptRunningConsumer(root, agent); e == nil || !strings.Contains(e.Error(), "uncertain") {
		t.Fatalf("unknown PID state: %v", e)
	}
	setPIDStateFn(func(int) PIDState { return PIDAlive })
	setPIDStartFn(func(int) string { return "" })
	if _, e := adoptRunningConsumer(root, agent); e == nil || !strings.Contains(e.Error(), "identity unavailable") {
		t.Fatalf("unknown start: %v", e)
	}
	setPIDStartFn(func(int) string { return "different-identity" })
	if _, e := adoptRunningConsumer(root, agent); e == nil || !strings.Contains(e.Error(), "identity mismatch") {
		t.Fatalf("mismatched identity: %v", e)
	}
	setPIDStateFn(func(int) PIDState { return PIDGone })
	if e := os.Chmod(root, 0500); e != nil {
		t.Fatal(e)
	}
	defer os.Chmod(root, 0700)
	if _, e := adoptRunningConsumer(root, agent); e == nil || !strings.Contains(e.Error(), "remove stale") {
		t.Fatalf("stale removal failure: %v", e)
	}
	if _, e := os.Stat(p); e != nil {
		t.Fatalf("failed removal lost marker: %v", e)
	}
}

func TestSharedAdmissionStartupLockFailure(t *testing.T) {
	old := consumerAdmissionLock
	calls := 0
	consumerAdmissionLock = func(string) (func(), error) { calls++; return nil, fmt.Errorf("fixture lock unavailable") }
	defer func() { consumerAdmissionLock = old }()
	rc := admissionConsumer(t, "exit 0")
	root := wakeTestRoot(t, AgentConfig{ID: "lock-agent", Type: "worker", Consumer: ConsumerConfig{Command: []string{rc.Argv[0], consumerAgentPlaceholder}}})
	sendItem(t, root, "lock-agent", "fixture")
	if r, e := adoptRunningConsumer(root, "lock-agent"); e == nil || r != nil {
		t.Fatalf("unlocked adoption: %+v %v", r, e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if e := RunWakeLoop(ctx, root, "lock-agent", time.Second); e != nil {
		t.Fatalf("wake hold should stop on cancellation: %v", e)
	}
	if calls > 3 {
		t.Fatalf("startup retried too quickly: %d", calls)
	}
	called := false
	lane := newInformerLane(root, "lock-agent", &ResolvedConsumer{})
	lane.adoptionRetry = 20 * time.Millisecond
	lane.loadTasks = func(string, string) (TaskLoad, error) { called = true; return TaskLoad{}, nil }
	events := make(chan struct{})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel2()
	lane.serve(ctx2, events)
	if called {
		t.Fatal("informer passed gates after startup lock failure")
	}
}

// oldMarkerReaderMatches follows the deployed SplitN(...,2) reader against a
// live fixture process. It is a compatibility control, not a mixed-writer test.
func oldMarkerReaderMatches(data []byte) bool {
	lines := strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)
	pid, e := strconv.Atoi(strings.TrimSpace(lines[0]))
	if e != nil || pid < minAgentPID {
		return false
	}
	start := ""
	if len(lines) > 1 {
		start = strings.TrimSpace(lines[1])
	}
	return !DeadByOSTruth(PIDStateOf(pid, start))
}
func TestSharedAdmissionEmptyStartOwnerExit(t *testing.T) {
	root := t.TempDir()
	released := filepath.Join(t.TempDir(), "release")
	rc := admissionConsumer(t, fmt.Sprintf("i=0; while [ ! -f %q ] && [ \"$i\" -lt 200 ]; do sleep 0.05; i=$((i+1)); done", released))
	oldStart := getPIDStartFn()
	setPIDStartFn(func(int) string { return "" })
	defer setPIDStartFn(oldStart)
	run, adopted, e := admitConsumer(root, "empty-start", rc)
	if e != nil || adopted || run == nil {
		t.Fatalf("spawn %+v %v %v", run, adopted, e)
	}
	t.Cleanup(func() {
		_ = sharedTestSignal(released)
		select {
		case <-run.done:
		case <-time.After(12 * time.Second):
			t.Error("owned fixture child did not exit")
		}
		_ = run.markerFile.Close()
	})
	if run.startedAt != "" || run.markerFile == nil {
		t.Fatalf("unexpected identity %+v", run)
	}
	data, e := os.ReadFile(consumerPIDFilePath(root, "empty-start"))
	if e != nil {
		t.Fatal(e)
	}
	if string(data) != strconv.Itoa(run.pid)+"\n\n" || !oldMarkerReaderMatches(data) {
		t.Fatalf("legacy reader rejects unknown-start live worker %q", data)
	}
	if n := runningConsumersExcept(root, "other"); n != 1 {
		t.Fatalf("legacy slot reader counted %d", n)
	}
	if e = clearOwnedConsumerMarker(root, "empty-start", run); e == nil {
		t.Fatal("live owner removed marker")
	}
	if _, _, e = admitConsumer(root, "empty-start", rc); e == nil {
		t.Fatal("unknown live identity allowed another spawn")
	}
	if e = sharedTestSignal(released); e != nil {
		t.Fatal(e)
	}
	select {
	case <-run.done:
	case <-time.After(8 * time.Second):
		t.Fatal("child not reaped")
	}
	first := make(chan struct{})
	continueRetry := make(chan struct{})
	done := make(chan error, 1)
	attempts := 0
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		done <- retryOwnedConsumerCleanup(ctx, 20*time.Millisecond, func() error {
			attempts++
			if attempts == 1 {
				close(first)
				<-continueRetry
				return fmt.Errorf("injected cleanup failure")
			}
			return clearOwnedConsumerMarker(root, "empty-start", run)
		})
	}()
	<-first
	if _, e = run.markerFile.Stat(); e != nil {
		t.Fatalf("owner lost marker custody during retry: %v", e)
	}
	if _, e = os.Stat(consumerPIDFilePath(root, "empty-start")); e != nil {
		t.Fatal("marker lost after first failure")
	}
	close(continueRetry)
	if e = <-done; e != nil || attempts != 2 {
		t.Fatalf("cleanup retry attempts=%d err=%v", attempts, e)
	}
	if _, e = os.Stat(consumerPIDFilePath(root, "empty-start")); !os.IsNotExist(e) {
		t.Fatalf("owned marker remains: %v", e)
	}
}

func TestSharedAdmissionLegacyReaderLiveMarker(t *testing.T) {
	root := t.TempDir()
	released := filepath.Join(t.TempDir(), "release")
	rc := admissionConsumer(t, fmt.Sprintf("i=0; while [ ! -f %q ] && [ \"$i\" -lt 200 ]; do sleep 0.05; i=$((i+1)); done", released))
	run, adopted, e := admitConsumer(root, "live", rc)
	if e != nil || adopted {
		t.Fatalf("admit %v", e)
	}
	t.Cleanup(func() {
		_ = sharedTestSignal(released)
		select {
		case <-run.done:
		case <-time.After(12 * time.Second):
			t.Error("owned child did not exit")
		}
		_ = run.markerFile.Close()
	})
	if run.startedAt == "" {
		t.Fatal("fixture process start identity unavailable")
	}
	data, e := os.ReadFile(consumerPIDFilePath(root, "live"))
	if e != nil {
		t.Fatal(e)
	}
	if string(data) != strconv.Itoa(run.pid)+"\n"+run.startedAt+"\n" || !oldMarkerReaderMatches(data) {
		t.Fatalf("legacy reader rejects live marker %q", data)
	}
	if n := runningConsumersExcept(root, "other"); n != 1 {
		t.Fatalf("legacy slot reader counted %d", n)
	}
}

func TestSharedAdmissionInformerLaneRetriesWithoutBlockingPeer(t *testing.T) {
	root := wakeTestRoot(t)
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	p := consumerPIDFilePath(root, "retry-lane")
	if e := os.WriteFile(p, []byte("invalid\n"), 0600); e != nil {
		t.Fatal(e)
	}
	a := newInformerLane(root, "retry-lane", nil)
	a.adoptionRetry = 20 * time.Millisecond
	b := newInformerLane(root, "peer-lane", nil)
	b.adoptionRetry = 20 * time.Millisecond
	aSeen, bSeen := make(chan struct{}, 1), make(chan struct{}, 1)
	a.loadTasks = func(string, string) (TaskLoad, error) {
		select {
		case aSeen <- struct{}{}:
		default:
		}
		return TaskLoad{}, nil
	}
	b.loadTasks = func(string, string) (TaskLoad, error) {
		select {
		case bSeen <- struct{}{}:
		default:
		}
		return TaskLoad{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneA, doneB := make(chan struct{}), make(chan struct{})
	eventsA, eventsB := make(chan struct{}), make(chan struct{})
	go func() { defer close(doneA); a.serve(ctx, eventsA) }()
	go func() { defer close(doneB); b.serve(ctx, eventsB) }()
	defer func() { cancel(); <-doneA; <-doneB }()
	select {
	case <-bSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("healthy peer never served")
	}
	select {
	case <-aSeen:
		t.Fatal("uncertain lane reached dispatch evaluation")
	case <-time.After(80 * time.Millisecond):
	}
	select {
	case eventsB <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("healthy peer stopped while other lane retried")
	}
	select {
	case <-bSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("healthy peer did not process another event")
	}
	if e := os.Remove(p); e != nil {
		t.Fatal(e)
	}
	select {
	case <-aSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("lane did not recover after marker repair")
	}
}
