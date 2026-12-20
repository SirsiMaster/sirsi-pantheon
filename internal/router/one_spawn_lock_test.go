//go:build unix

package router

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// oneSpawnEnv builds a wake-loop-capable router root with every environmental
// dispatch gate open, so the only thing that can stop a second spawn is the
// admission lock itself.
func oneSpawnEnv(t *testing.T, cfg AgentConfig) string {
	t.Helper()
	root := wakeTestRoot(t, cfg) // also sandboxes HOME
	t.Setenv("MAAT_RAILS_LOCK", filepath.Join(t.TempDir(), "absent.lock"))
	t.Setenv("SIRSI_MAX_CONSUMERS", "50")
	oldLoad, oldAttended, oldGrant := getLoadAvgFn(), getAttendedLiveFn(), getLaneGrantFn()
	t.Cleanup(func() { SetLoadAvgFn(oldLoad); setAttendedLiveFn(oldAttended); setLaneGrantFn(oldGrant) })
	SetLoadAvgFn(func() (float64, bool) { return 0, true })
	setAttendedLiveFn(func(string, string) bool { return false })
	setLaneGrantFn(func(string, string) bool { return true })
	hermeticDispatchDir(t)
	return root
}

func workerCfg(agent string, rc *ResolvedConsumer) AgentConfig {
	return AgentConfig{ID: agent, Type: "worker",
		Consumer: ConsumerConfig{Command: []string{rc.Argv[0], consumerAgentPlaceholder}}}
}

// A REAL RunWakeLoop and a REAL informer lane racing for one agent produce exactly
// one consumer. Negative control: with the admission flock disabled through the
// seam the same race spawns two, proving the test is sensitive to the lock (and,
// before the wake loop routed through admitConsumer, that it spawned beside it).
func TestWakeLoopAndInformerRacingSpawnExactlyOnce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		lockDisabled bool
		want         int
	}{
		{"flock held", false, 1},
		{"negative control: flock disabled", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc, logPath := loggingConsumer(t)
			agent := "both-agent"
			root := oneSpawnEnv(t, workerCfg(agent, rc))
			sendItem(t, root, agent, "work")

			// Sequencing that makes the race land in the loop's DISPATCH path (not its
			// start-up adoption, which already takes the lock): the host reads
			// overloaded, so the wake loop's real gates are shut while the informer's
			// gate is stubbed open; the loop starts and finishes its start-up adoption;
			// then the informer enters admission and, from inside the adopt-miss
			// window, the host load drops so the loop's next tick dispatches.
			var calm atomic.Bool
			SetLoadAvgFn(func() (float64, bool) {
				if calm.Load() {
					return 0, true
				}
				return 1e6, true
			})
			oldGrace, oldHook, oldLock, oldGate := consumerKillGrace, admitAfterAdoptMiss, consumerAdmissionLock, informerGateFn
			consumerKillGrace = 200 * time.Millisecond
			admitAfterAdoptMiss = func() { calm.Store(true); time.Sleep(150 * time.Millisecond) }
			informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
			if tc.lockDisabled {
				consumerAdmissionLock = func(string) (func(), error) { return func() {}, nil }
			}

			ctx, cancel := context.WithCancel(context.Background())
			lane := newInformerLane(root, agent, rc)
			done := make(chan struct{})
			go func() { defer close(done); _ = RunWakeLoop(ctx, root, agent, 20*time.Millisecond) }()
			time.Sleep(300 * time.Millisecond) // loop started, adoption done, gates shut
			lane.pass(time.Now())
			got := spawnCount(logPath, tc.want)
			cancel()
			<-done
			// End the consumers (the test's own children) and let their exit-cleanup
			// goroutines finish BEFORE the seams they read are restored.
			for _, pid := range spawnPIDs(logPath) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			time.Sleep(300 * time.Millisecond)
			consumerAdmissionLock, admitAfterAdoptMiss, consumerKillGrace, informerGateFn = oldLock, oldHook, oldGrace, oldGate
			if got != tc.want {
				t.Fatalf("wake loop + informer racing on one lane spawned %d consumers, want %d", got, tc.want)
			}
		})
	}
}

func markerPID(t *testing.T, root, agent string) int {
	t.Helper()
	b, err := os.ReadFile(consumerPIDFilePath(root, agent))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]))
	return pid
}

// successorMarker plays another dispatcher that already published its own
// consumer's marker: a live child the test owns, recorded as the lane's marker.
func successorMarker(t *testing.T, root, agent string) int {
	t.Helper()
	succ := exec.Command("sleep", "30")
	if err := succ.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = succ.Process.Kill(); _ = succ.Wait() })
	if err := writeConsumerPIDFile(root, agent, succ.Process.Pid, getPIDStartFn()(succ.Process.Pid)); err != nil {
		t.Fatal(err)
	}
	return succ.Process.Pid
}

// The informer's exit cleanup must not delete a successor's marker.
func TestInformerExitCleanupSparesSuccessorMarker(t *testing.T) {
	root := informerEnv(t)
	agent := "cleanup-inf"
	writeItem(t, root, "20261219-000004-ci", "owner", agent, "open", "open", time.Now().UTC(), time.Time{})
	// The consumer lives until the test releases it. A fixed lifetime ("sleep 1")
	// made the first marker check race the consumer's own exit: under -race (or load)
	// lane.pass outlasts it, the exit cleanup legitimately removes the marker, and
	// the check reads pid 0.
	release := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	rc := admissionConsumer(t, "while [ ! -e "+release+" ]; do sleep 0.05; done")
	lane := newInformerLane(root, agent, rc)
	lane.pass(time.Now())
	if lane.run == nil || lane.run.done == nil {
		t.Fatal("informer did not spawn the consumer")
	}
	if got := markerPID(t, root, agent); got != lane.run.pid {
		t.Fatalf("marker names %d, want the spawned run %d", got, lane.run.pid)
	}
	succ := successorMarker(t, root, agent)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-lane.run.done
	time.Sleep(300 * time.Millisecond) // the exit-cleanup goroutine
	if got := markerPID(t, root, agent); got != succ {
		t.Fatalf("exit cleanup clobbered the successor's marker: marker pid %d, want %d", got, succ)
	}
}

// Same for the wake loop: a live successor's marker survives the old run's exit,
// and the loop adopts it instead of spawning a duplicate.
func TestWakeLoopExitCleanupSparesSuccessorMarker(t *testing.T) {
	agent := "cleanup-wake"
	logPath := filepath.Join(t.TempDir(), "fired.txt")
	script := recordingConsumer(t, logPath, time.Second)
	rc := &ResolvedConsumer{Argv: []string{script}}
	root := oneSpawnEnv(t, workerCfg(agent, rc))
	sendItem(t, root, agent, "work")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunWakeLoop(ctx, root, agent, 40*time.Millisecond) }()
	mustAwaitConsumerLines(t, logPath, 1)
	succ := successorMarker(t, root, agent)
	time.Sleep(2 * time.Second) // first consumer exits at ~1s, loop re-evaluates
	got, lines := markerPID(t, root, agent), len(consumerLines(t, logPath))
	cancel()
	<-done
	if got != succ {
		t.Fatalf("exit cleanup clobbered the successor's marker: marker pid %d, want %d", got, succ)
	}
	if lines != 1 {
		t.Fatalf("wake loop spawned %d consumers beside a live successor, want 1", lines)
	}
}

// The exit cleanup must never CREATE anything: if the lock file vanishes (the
// router root is being torn down) there is nothing to release. A lock open with
// O_CREATE recreated it and made a concurrent RemoveAll fail "directory not empty".
func TestExitCleanupCreatesNothingWhenLockFileVanishes(t *testing.T) {
	root := t.TempDir()
	agent := "vanish"
	if err := writeConsumerPIDFile(root, agent, 4242, "sig"); err != nil {
		t.Fatal(err)
	}
	lockPath := consumerAdmissionLockPath(root, agent)
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The file vanishes between the cleanup's checks and its open of the lock.
	real := consumerAdmissionLockExisting
	vanishing := func(p string) (func(), error) { _ = os.Remove(p); return real(p) }
	releaseConsumerMarker(vanishing, root, agent, &consumerRun{pid: 4242, startedAt: "sig", done: closedChan()})
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("exit cleanup (re)created the lock file: stat err = %v", err)
	}
	if got := markerPID(t, root, agent); got != 4242 {
		t.Fatalf("with no lock to take the marker must be left in place, got pid %d", got)
	}
}

// The no-create lock primitive itself: missing file or directory is ErrNotExist
// and nothing is created; an existing file is locked normally.
func TestLockExistingConsumerAdmissionNeverCreates(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "gone", "x.lock")
	if _, err := lockExistingConsumerAdmission(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing lock: err = %v, want ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Fatalf("created the parent directory: %v", err)
	}
	present := filepath.Join(dir, "p.lock")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockExistingConsumerAdmission(present)
	if err != nil {
		t.Fatalf("existing lock: %v", err)
	}
	unlock()
}

// A closed event channel while ctx is live must not end the lane silently: the
// lane stays on its periodic backstop.
func TestInformerClosedEventChannelKeepsBackstop(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	oldBackstop := informerBackstop
	informerBackstop = 50 * time.Millisecond
	events := make(chan struct{})
	close(events)
	ctx, cancel := context.WithCancel(context.Background())
	lane := newInformerLane(root, "bs-agent", rc)
	done := make(chan struct{})
	go func() { defer close(done); lane.serve(ctx, events) }()
	time.Sleep(200 * time.Millisecond)
	writeItem(t, root, "20261219-000001-bs", "owner", "bs-agent", "open", "open", time.Now().UTC(), time.Time{})
	n := spawnCount(logPath, 1)
	select {
	case <-done:
		t.Error("lane returned while ctx was live")
	default:
	}
	cancel()
	<-done
	informerBackstop = oldBackstop
	if n != 1 {
		t.Fatalf("lane with a closed event channel spawned %d consumers for new work, want 1 (backstop)", n)
	}
}

// A subscribe error at start leaves the lane on the backstop, not unserved.
func TestServeInformerSubscribeErrorLeavesLaneOnBackstop(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	agent := "sub-err"
	writeItem(t, root, "20261219-000002-se", "owner", agent, "open", "open", time.Now().UTC(), time.Time{})
	cfg := AgentConfig{ID: agent, Type: "codex", Delivery: &DeliveryConfig{Informer: true},
		Consumer: ConsumerConfig{Command: []string{rc.Argv[0], agent}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(cfg), func(context.Context, string) (<-chan struct{}, error) {
			return nil, syscall.EACCES
		}, nil)
	}()
	n := spawnCount(logPath, 1)
	cancel()
	<-done
	if n != 1 {
		t.Fatalf("lane whose subscribe failed spawned %d consumers, want 1 (served on the backstop)", n)
	}
}

// With the lane-pin authority stale, a lane on the backstop (channel closed)
// still dispatches nothing.
func TestInformerStaleAuthorityNeverDispatchesOnBackstop(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261219-000003-sa", "owner", "stale-auth", "open", "open", time.Now().UTC(), time.Time{})
	oldBackstop := informerBackstop
	informerBackstop = 30 * time.Millisecond
	lane := newInformerLane(root, "stale-auth", rc)
	lane.auth = newLaneAuth("stale-auth")
	lane.auth.observe(nil, nil)                               // older service: held
	lane.auth.okAt = time.Now().Add(-2 * informerAttestFresh) // and any past grant is stale
	events := make(chan struct{})
	close(events)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	lane.serve(ctx, events)
	informerBackstop = oldBackstop
	if n := spawnCount(logPath, 1); n != 0 {
		t.Fatalf("%d consumers dispatched without a fresh lane-pin attestation", n)
	}
}
