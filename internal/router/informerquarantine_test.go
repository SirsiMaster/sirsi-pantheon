//go:build unix

package router

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// liveInformer makes the doctor see a live informer, so findings about the
// process do not mix into the finding under test.
func liveInformer(t *testing.T, dir string) {
	t.Helper()
	_ = os.MkdirAll(dir, 0o755)
	me := os.Getpid()
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(me)), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: me, Command: "sirsi router informer"})
}

func quarantineStatus(t *testing.T, agent string) (LanePushStatus, bool) {
	t.Helper()
	dir, err := informerSirsiDir()
	if err != nil {
		t.Fatal(err)
	}
	s, ok := readInformerStatus(dir)[agent]
	return s, ok
}

// rs-37 part C: entering quarantine is recorded once with a stable start time,
// shows in the doctor (and is not a push failure), and clears on recovery.
func TestInformerQuarantine_VisibleStableAndClearsOnRecovery(t *testing.T) {
	root := informerEnv(t)
	dir, _ := informerSirsiDir()
	liveInformer(t, dir)
	agent := "quar-vis"
	sendItem(t, root, agent, "work")
	reg := registryOf(informerCfg(agent, &DeliveryConfig{Informer: true}))
	rc, logPath := loggingConsumer(t)
	lane := newInformerLane(root, agent, rc)

	if _, ok := quarantineStatus(t, agent); ok {
		t.Fatal("record exists before any quarantine")
	}
	lane.fruitless = wakeLoopFruitlessQuarantine
	t0 := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	lane.pass(t0)
	s, ok := quarantineStatus(t, agent)
	if !ok || s.QuarantinedSince != t0.Format(time.RFC3339) {
		t.Fatalf("quarantine not recorded with its start time: %+v ok=%v", s, ok)
	}
	got := InformerFindings(reg)
	if len(got) != 1 || !strings.Contains(got[0], "QUARANTINED") || !strings.Contains(got[0], agent) ||
		!strings.Contains(got[0], t0.Format(time.RFC3339)) {
		t.Fatalf("doctor findings = %v, want one QUARANTINED finding naming the lane and start", got)
	}
	if strings.Contains(got[0], "UNREACHABLE") {
		t.Fatalf("a quarantine is not a push failure: %v", got)
	}

	// Stable across passes: same value, and the file is not rewritten.
	file := filepath.Join(dir, informerStatusFile)
	before, _ := os.ReadFile(file)
	lane.pass(t0.Add(30 * time.Minute))
	lane.pass(t0.Add(45 * time.Minute))
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) {
		t.Fatalf("status rewritten on a steady quarantine:\n%s\n%s", before, after)
	}

	// Recovery: the gate stops quarantining (here it closes on backoff, spawning
	// nothing) and the record is cleared.
	lane.fruitless, lane.next = 0, time.Now().Add(time.Hour)
	lane.pass(time.Now())
	if _, ok := quarantineStatus(t, agent); ok {
		t.Fatal("quarantine record survived recovery")
	}
	if g := InformerFindings(reg); len(g) != 0 {
		t.Fatalf("finding survived recovery: %v", g)
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("spawned %d consumers", n)
	}
}

// A quarantine never touches the push outcome, and a real push failure still
// reports as UNREACHABLE beside it.
func TestInformerQuarantine_LeavesPushOutcomeAlone(t *testing.T) {
	root := informerEnv(t)
	dir, _ := informerSirsiDir()
	liveInformer(t, dir)
	agent := "quar-push"
	sendItem(t, root, agent, "work")
	reg := registryOf(informerCfg(agent, &DeliveryConfig{Informer: true}))
	recordInformerPush(agent, os.ErrPermission)
	pushed, _ := quarantineStatus(t, agent)

	lane := newInformerLane(root, agent, &ResolvedConsumer{Argv: []string{"/bin/true"}})
	lane.fruitless = wakeLoopFruitlessQuarantine
	lane.pass(time.Now())

	s, _ := quarantineStatus(t, agent)
	if s.OK != pushed.OK || s.Failures != pushed.Failures || s.LastErr != pushed.LastErr || s.At != pushed.At || s.QuarantinedSince == "" {
		t.Fatalf("quarantine altered the push outcome: before %+v after %+v", pushed, s)
	}
	got := strings.Join(InformerFindings(reg), "\n")
	if !strings.Contains(got, "UNREACHABLE") || !strings.Contains(got, "QUARANTINED") {
		t.Fatalf("want both findings, got %q", got)
	}
}

// fruitless is in memory, so a fresh process starts unquarantined: a record left
// by a previous process must be cleared when the lane starts serving.
func TestInformerQuarantine_StaleRecordClearedOnRestart(t *testing.T) {
	root := informerEnv(t)
	agent := "quar-restart"
	setInformerQuarantine(agent, "2026-12-01T00:00:00Z")
	if _, ok := quarantineStatus(t, agent); !ok {
		t.Fatal("setup: record not written")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	newInformerLane(root, agent, &ResolvedConsumer{Argv: []string{"/bin/true"}}).serve(ctx, make(chan struct{}))
	if _, ok := quarantineStatus(t, agent); ok {
		t.Fatal("stale quarantine record survived an informer restart")
	}
}

// A lane that is not opted in stays silent whatever the status file says, and
// opted-in lanes report only themselves.
func TestInformerQuarantine_NonOptedInIsSilent(t *testing.T) {
	informerEnv(t)
	dir, _ := informerSirsiDir()
	liveInformer(t, dir)
	setInformerQuarantine("lane-a", "2026-12-01T00:00:00Z")
	if g := InformerFindings(registryOf(informerCfg("lane-a", nil))); len(g) != 0 {
		t.Fatalf("no opted-in lane must be silent, got %v", g)
	}
	g := InformerFindings(registryOf(informerCfg("lane-a", nil), informerCfg("lane-b", &DeliveryConfig{Informer: true})))
	if len(g) != 0 {
		t.Fatalf("a quarantined lane that is not opted in must not be reported, got %v", g)
	}
}
