package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// superviseArmedLane runs one supervisor pass over a wakeable lane with runnable
// work and one registered worker thread, and returns how many times the wake
// adapter was invoked plus the lane's wake events afterwards. Scope (A35): the
// supervisor's gate on the shared armed predicate; the predicate's own cases
// are WakePass's tests.
func superviseArmedLane(t *testing.T, thread *Thread, pid PIDState, age time.Duration) (int, []routerstore.WakeEvent) {
	t.Helper()
	lane := fmt.Sprintf("lane-armed-%d", armedLaneSeq.Add(1)) // the test store is shared across the package
	repoRoot := t.TempDir()
	routerRoot := filepath.Join(repoRoot, ".agents", "idea-router")
	if err := os.MkdirAll(filepath.Join(routerRoot, "items"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := Registry{Agents: map[string]AgentConfig{lane: {
		Type:       "worker",
		Command:    []string{"sh", "-c", "true"},
		Cwd:        repoRoot,
		Workstream: "pantheon",
		Wake:       WakeConfig{Mechanism: WakeCLISpawn, SessionMode: "headless"},
	}}}
	data, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(routerRoot, "agents.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Store().AddTask(routerstore.Task{Agent: lane, TaskID: "work", Subject: "runnable"}); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	now := time.Now().UTC().Truncate(time.Second)
	if thread != nil {
		thread.AgentID, thread.Repo, thread.Status = lane, repoRoot, ThreadStatusActive
		if _, err = RegisterThread(routerRoot, thread); err != nil {
			t.Fatal(err)
		}
		if age > 0 { // RegisterThread stamps "now"; back-date the heartbeat
			tr, lerr := LoadThreadRegistry(routerRoot)
			if lerr != nil {
				t.Fatal(lerr)
			}
			tr.Threads[thread.ThreadID].LastSeenAt = now.Add(-age)
			if err = SaveThreadRegistry(routerRoot, tr); err != nil {
				t.Fatal(err)
			}
		}
	}

	oldPID := getPIDStateFn()
	setPIDStateFn(func(int) PIDState { return pid })
	defer setPIDStateFn(oldPID)
	oldInvoke := getWakeInvoke()
	invoked := 0
	setWakeInvoke(func(AgentConfig, string) error { invoked++; return nil })
	defer setWakeInvoke(oldInvoke)

	if _, err = SuperviseOnce(SuperviseOptions{RepoRoot: repoRoot, AgentID: "horus-supervisor-test", PID: os.Getpid(), Now: now}); err != nil {
		t.Fatal(err)
	}
	f, err = dispatch.Open(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	events, err := f.Store().ListWakeEvents(lane)
	if err != nil {
		t.Fatal(err)
	}
	return invoked, events
}

func TestSuperviseOnceDoesNotKickAnArmedLane(t *testing.T) {
	invoked, events := superviseArmedLane(t, &Thread{ThreadID: "thr-live-loop", Surface: "worker", ConsumerCapable: true, PID: os.Getpid()}, PIDAlive, 0)
	if invoked != 0 {
		t.Fatalf("adapter invoked %d times for a lane with a live consumer loop, want 0", invoked)
	}
	for _, e := range events {
		if e.Attempts != 0 || e.Status != "pending" {
			t.Fatalf("wake event claimed for an armed lane: %+v", e)
		}
	}
}

func TestSuperviseOnceStillWakesAnUnarmedLane(t *testing.T) {
	cases := []struct {
		name   string
		thread *Thread
		pid    PIDState
		age    time.Duration
	}{
		{"no thread", nil, PIDAlive, 0},
		{"stale heartbeat", &Thread{ThreadID: "thr-stale", Surface: "worker", ConsumerCapable: true, PID: os.Getpid()}, PIDAlive, time.Hour},
		{"dead pid", &Thread{ThreadID: "thr-dead", Surface: "worker", ConsumerCapable: true, PID: os.Getpid()}, PIDGone, 0},
		{"watch-only loop", &Thread{ThreadID: "thr-watch", Surface: "worker", ConsumerCapable: false, PID: os.Getpid()}, PIDAlive, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invoked, events := superviseArmedLane(t, tc.thread, tc.pid, tc.age)
			if invoked != 1 {
				t.Fatalf("adapter invoked %d times, want exactly 1", invoked)
			}
			claimed := 0
			for _, e := range events {
				claimed += e.Attempts
			}
			if claimed != 1 {
				t.Fatalf("claimed attempts=%d, want 1: %+v", claimed, events)
			}
		})
	}
}

var armedLaneSeq atomic.Int64
