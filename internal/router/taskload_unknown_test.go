//go:build unix

package router

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestLaneReadErrorPreservesUnknownTaskState(t *testing.T) {
	want := errors.New("ledger unavailable")
	err := laneReadError(nil, want)
	if !errors.Is(err, want) {
		t.Fatalf("task failure lost: %v", err)
	}
	status, depth, detail := wakeLoopInboxState(4, err)
	if status != ThreadStatusBlocked || depth != -1 || !strings.Contains(detail, "ledger unavailable") {
		t.Fatalf("unknown observation reported as %s depth %d: %s", status, depth, detail)
	}
	if laneReadError(nil, nil) != nil {
		t.Fatal("healthy observation marked unavailable")
	}
}

func TestWakeLoopDoesNotStopConsumerDuringTaskReadFailure(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)
	oldStall := wakeLoopConsumerStall
	wakeLoopConsumerStall = 150 * time.Millisecond
	t.Cleanup(func() { wakeLoopConsumerStall = oldStall })
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "consumer.pid")
	script := filepath.Join(dir, "consumer.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"$$\" > \""+pidPath+"\"\nexec sleep 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	root := wakeTestRoot(t, AgentConfig{ID: "unknown-running", Type: "worker", Consumer: ConsumerConfig{
		Command: []string{script, "--agent", consumerAgentPlaceholder}, Prompt: "work " + consumerAgentPlaceholder,
	}})
	sendItem(t, root, "unknown-running", "work")
	var available atomic.Bool
	available.Store(true)
	failedRead := make(chan struct{}, 1)
	loader := func(string, string) (TaskLoad, error) {
		if !available.Load() {
			select {
			case failedRead <- struct{}{}:
			default:
			}
			return TaskLoad{}, errors.New("ledger unavailable")
		}
		return TaskLoad{}, nil
	}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), laneTaskLoaderKey{}, loader))
	done := make(chan error, 1)
	go func() { done <- RunWakeLoop(ctx, root, "unknown-running", 20*time.Millisecond) }()
	t.Cleanup(func() { cancel(); <-done })
	var raw []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ = os.ReadFile(pidPath)
		if len(raw) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatalf("fixture consumer did not start: %q", raw)
	}
	available.Store(false)
	select {
	case <-failedRead:
	case <-time.After(3 * time.Second):
		t.Fatal("task read did not fail")
	}
	time.Sleep(400 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("consumer stopped while task state was unknown: %v", err)
	}
}

func TestWakeLoopUpgradeScoresExitAfterTaskReadRecovers(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	script := filepath.Join(dir, "consumer.sh")
	contents := "#!/bin/sh\necho start >> \"" + started + "\"\nwhile [ ! -e \"" + release + "\" ]; do sleep 0.05; done\n"
	if err := os.WriteFile(script, []byte(contents), 0700); err != nil {
		t.Fatal(err)
	}
	root := wakeTestRoot(t, AgentConfig{ID: "upgrade-unknown", Type: "worker", Consumer: ConsumerConfig{
		Command: []string{script, "--agent", consumerAgentPlaceholder}, Prompt: "work " + consumerAgentPlaceholder,
	}})
	sendItem(t, root, "upgrade-unknown", "work")
	var available, replaced atomic.Bool
	available.Store(true)
	failedRead := make(chan struct{}, 1)
	loader := func(string, string) (TaskLoad, error) {
		if !available.Load() {
			select {
			case failedRead <- struct{}{}:
			default:
			}
			return TaskLoad{}, errors.New("ledger unavailable")
		}
		return TaskLoad{}, nil
	}
	ctx := context.WithValue(context.Background(), laneTaskLoaderKey{}, loader)
	ctx = context.WithValue(ctx, wakeImageReplacementKey{}, func() bool { return replaced.Load() })
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	errCh := make(chan error, 1)
	go func() { defer close(done); errCh <- RunWakeLoop(ctx, root, "upgrade-unknown", 20*time.Millisecond) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(started); len(b) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b, _ := os.ReadFile(started); len(b) == 0 {
		t.Fatal("fixture consumer did not start")
	}
	available.Store(false)
	replaced.Store(true)
	select {
	case <-failedRead:
	case <-time.After(3 * time.Second):
		t.Fatal("task read did not fail")
	}
	if err := os.WriteFile(release, []byte("exit"), 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("controller yielded before the exit could be scored")
	default:
	}
	available.Store(true)
	select {
	case <-done:
		if err := <-errCh; err != nil {
			t.Fatalf("wake loop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("retired controller did not score and yield after recovery")
	}
	if got := consumerLines(t, started); len(got) != 1 {
		t.Fatalf("retired controller dispatched %d consumers", len(got))
	}
}

func TestWakeLoopHoldsDispatchUntilTaskReadRecovers(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)
	logPath := filepath.Join(t.TempDir(), "fired.txt")
	script := recordingConsumer(t, logPath, 0)
	root := wakeTestRoot(t, AgentConfig{ID: "unknown-agent", Type: "worker", Consumer: ConsumerConfig{
		Command: []string{script, "--agent", consumerAgentPlaceholder}, Prompt: "work " + consumerAgentPlaceholder,
	}})
	sendItem(t, root, "unknown-agent", "work")
	var available atomic.Bool
	observed := make(chan struct{}, 1)
	loader := func(string, string) (TaskLoad, error) {
		select {
		case observed <- struct{}{}:
		default:
		}
		if !available.Load() {
			return TaskLoad{}, errors.New("ledger unavailable")
		}
		return TaskLoad{}, nil
	}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), laneTaskLoaderKey{}, loader))
	done := make(chan error, 1)
	go func() { done <- RunWakeLoop(ctx, root, "unknown-agent", 30*time.Millisecond) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-observed:
	case <-time.After(3 * time.Second):
		t.Fatal("wake loop did not observe the task ledger")
	}
	time.Sleep(180 * time.Millisecond)
	if got := consumerLines(t, logPath); len(got) != 0 {
		t.Fatalf("dispatched while task state was unknown: %v", got)
	}
	available.Store(true)
	if got := awaitConsumerLines(t, logPath, 1); len(got) == 0 {
		t.Fatal("dispatch did not resume after task read recovered")
	}
}

func TestInformerDefersExitScoringUntilTaskReadRecovers(t *testing.T) {
	root := informerEnv(t)
	writeItem(t, root, "20261212-unknown-ledger", "owner", "observer", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "observer", nil)
	lane.run = &consumerRun{done: closedChan(), depthAtDispatch: 1}
	lane.scored = false
	unavailable := true
	oldLoad := informerTaskLoadFn
	defer func() { informerTaskLoadFn = oldLoad }()
	informerTaskLoadFn = func(string, string) (TaskLoad, error) {
		if unavailable {
			return TaskLoad{}, errors.New("ledger unavailable")
		}
		return TaskLoad{}, nil
	}
	now := time.Now()
	lane.pass(now)
	if lane.scored || lane.fruitless != 0 || lane.run.acted {
		t.Fatalf("unknown ledger changed exit custody: scored=%v fruitless=%d acted=%v", lane.scored, lane.fruitless, lane.run.acted)
	}
	unavailable = false
	lane.pass(now.Add(time.Second))
	if !lane.scored || lane.fruitless != 1 {
		t.Fatalf("recovered read did not score unchanged work: scored=%v fruitless=%d", lane.scored, lane.fruitless)
	}
}
