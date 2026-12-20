//go:build unix

package router

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

// failLedger makes the informer's ledger read fail until the returned func is
// called; the inbox stays readable, so this isolates the ledger half of queueErr.
func failLedger(t *testing.T) (restore func()) {
	t.Helper()
	old := informerTaskLoadFn
	informerTaskLoadFn = func(string, string) (TaskLoad, error) { return TaskLoad{}, errors.New("ledger down") }
	return func() { informerTaskLoadFn = old }
}

// breakStore makes BOTH the inbox and the ledger read fail (store is the sole
// authority and unopenable) until the returned func is called.
func breakStore(t *testing.T) (restore func()) {
	t.Helper()
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_ROUTER_DB", t.TempDir()) // a directory is not a database
	return func() { t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0") }
}

// Time spent unable to read the whole queue (inbox OR ledger) must not count
// toward a stall, in the informer exactly as in RunWakeLoop: after an incomplete
// pass the clock restarts from the next complete observation.
func TestInformer_IncompleteReadNeverCountsTowardStall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(*testing.T) func()
	}{
		{"ledger read fails", failLedger},
		{"inbox and ledger read fail", breakStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			rc, logPath := loggingConsumer(t)
			writeItem(t, root, "20261217-000010-i", "owner", "inc-agent", "open", "open", time.Now().UTC(), time.Time{})
			oldStall := wakeLoopConsumerStall
			wakeLoopConsumerStall = time.Minute
			defer func() { wakeLoopConsumerStall = oldStall }()
			var kills []string
			stallTerminateFn = func(p int, st string, _ bool) error { kills = append(kills, strconv.Itoa(p)+"|"+st); return nil }
			defer func() { stallTerminateFn = terminateConsumer }()

			lane := newInformerLane(root, "inc-agent", rc)
			now := time.Now()
			lane.pass(now) // spawns
			if spawnCount(logPath, 1) != 1 || lane.run == nil {
				t.Fatal("expected one spawned consumer")
			}
			lane.pass(now.Add(time.Second)) // complete read: sets the mark

			restore := tc.break_(t)
			lane.pass(now.Add(2 * time.Hour)) // incomplete: forgotten, never a kill
			restore()
			lane.pass(now.Add(2*time.Hour + time.Second))    // complete: clock restarts here
			lane.pass(now.Add(2*time.Hour + 30*time.Second)) // still inside the window
			if len(kills) != 0 {
				t.Fatalf("time without a complete queue read counted toward a stall: kills=%v", kills)
			}
			lane.pass(now.Add(2*time.Hour + 2*time.Minute)) // a full window of COMPLETE observations
			if len(kills) != 1 {
				t.Fatalf("a genuine stall after the clock restarted must kill once, got %v", kills)
			}
		})
	}
}

// An exit seen during an incomplete read is not scored (unknown is not "no
// work"): fruitless stays put and the exit is scored on the next complete pass.
func TestInformer_IncompleteReadIsNotScoredAsNoWork(t *testing.T) {
	root := informerEnv(t)
	rc := admissionConsumer(t, "exit 0")
	writeItem(t, root, "20261217-000011-i", "owner", "score-agent", "open", "open", time.Now().UTC(), time.Time{})

	lane := newInformerLane(root, "score-agent", rc)
	now := time.Now()
	lane.pass(now) // spawns a consumer that exits at once without touching the inbox
	if lane.run == nil {
		t.Fatal("expected a spawned consumer")
	}
	<-lane.run.done

	restore := failLedger(t)
	lane.pass(now.Add(time.Second))
	if lane.scored || lane.fruitless != 0 {
		t.Fatalf("exit scored on an incomplete read: scored=%v fruitless=%d", lane.scored, lane.fruitless)
	}
	restore()
	lane.pass(now.Add(2 * time.Second))
	if !lane.scored || lane.fruitless != 1 {
		t.Fatalf("exit must be scored once the read is complete: scored=%v fruitless=%d", lane.scored, lane.fruitless)
	}
}

// A consumer the informer spawns carries its recorded start identity, and the
// stall kill hands it to terminateConsumer (which refuses a reused pid).
func TestInformer_SpawnedRunCarriesStartIdentityToTheKill(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261217-000012-i", "owner", "id-agent", "open", "open", time.Now().UTC(), time.Time{})
	oldStall := wakeLoopConsumerStall
	wakeLoopConsumerStall = time.Minute
	defer func() { wakeLoopConsumerStall = oldStall }()
	var gotPID int
	var gotStart string
	stallTerminateFn = func(p int, st string, _ bool) error { gotPID, gotStart = p, st; return nil }
	defer func() { stallTerminateFn = terminateConsumer }()

	lane := newInformerLane(root, "id-agent", rc)
	now := time.Now()
	lane.pass(now)
	if spawnCount(logPath, 1) != 1 || lane.run == nil {
		t.Fatal("expected one spawned consumer")
	}
	if lane.run.startedAt == "" || lane.run.startedAt != PIDStartTimeOf(lane.run.pid) {
		t.Fatalf("spawned run has no recorded start identity: %q", lane.run.startedAt)
	}
	lane.pass(now.Add(time.Second))
	lane.pass(now.Add(2 * time.Hour))
	if gotPID != lane.run.pid || gotStart != lane.run.startedAt {
		t.Fatalf("kill got (%d, %q), want (%d, %q)", gotPID, gotStart, lane.run.pid, lane.run.startedAt)
	}
}
