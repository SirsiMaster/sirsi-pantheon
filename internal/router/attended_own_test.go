package router

import (
	"os"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A finished one-shot worker's own session record must not hold its lane.
// Pids here are plain numbers: the rule never probes a process.

const ownStart = "Sat Dec 20 10:00:00 2026"

func resetOwnConsumers(t *testing.T) {
	t.Helper()
	reset := func() {
		ownConsumerMu.Lock()
		ownConsumerList = nil
		ownConsumerMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func thisHost(t *testing.T) string {
	t.Helper()
	h, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Skipf("no host identity: %v", err)
	}
	return h
}

func workerRecord(id string, pid int, start, host string) *Thread {
	thr := attendedThread("codex-lane", surfaceCodex, 10*time.Second) // fresh
	thr.ThreadID, thr.PID, thr.StartTime, thr.Host = id, pid, start, host
	return thr
}

func TestAttendedSessionLive_OwnFinishedWorkerIsNotAttended(t *testing.T) {
	resetOwnConsumers(t)
	noteOwnConsumer(4242, ownStart)
	root := writeThreads(t, workerRecord("thr-w", 4242, ownStart, thisHost(t)))
	if AttendedSessionLive(root, "codex-lane") {
		t.Fatal("the record of a consumer this loop dispatched held its own lane")
	}
	if attendedSessionOwnsInbox(root, "codex-lane", "wake-loop "+"codex-lane", 1) {
		t.Fatal("wake-loop hold path held the lane for its own finished worker")
	}
}

func TestAttendedSessionLive_OwnConsumerMatchNeedsEverything(t *testing.T) {
	host := thisHost(t)
	otherMachine := workerRecord("thr-x", 4242, ownStart, host)
	otherMachine.MachineID = "not-this-machine"
	for name, thr := range map[string]*Thread{
		"real session (not dispatched)":     workerRecord("thr-r", 7001, ownStart, host),
		"same pid, different start":         workerRecord("thr-s", 4242, "Sat Dec 20 11:00:00 2026", host),
		"record start missing":              workerRecord("thr-m", 4242, "", host),
		"same pid and start, other host":    workerRecord("thr-h", 4242, ownStart, host+"-other"),
		"same pid and start, no host":       workerRecord("thr-n", 4242, ownStart, ""),
		"same pid and start, other machine": otherMachine,
	} {
		resetOwnConsumers(t)
		noteOwnConsumer(4242, ownStart)
		root := writeThreads(t, thr)
		if !AttendedSessionLive(root, "codex-lane") {
			t.Errorf("%s: must still count as attended", name)
		}
		if !attendedSessionOwnsInbox(root, "codex-lane", "wake-loop "+"codex-lane", 1) {
			t.Errorf("%s: wake-loop hold path must still hold", name)
		}
	}
}

func TestAttendedSessionLive_UnknownConsumerStartIsNotRemembered(t *testing.T) {
	resetOwnConsumers(t)
	noteOwnConsumer(4242, "") // start probe failed at dispatch
	root := writeThreads(t, workerRecord("thr-w", 4242, "", thisHost(t)))
	if !AttendedSessionLive(root, "codex-lane") {
		t.Fatal("a pid with no known start time must not exempt a record")
	}
}

func TestAttendedSessionLive_RealSessionAndOwnWorkerTogetherAreHeld(t *testing.T) {
	resetOwnConsumers(t)
	noteOwnConsumer(4242, ownStart)
	host := thisHost(t)
	root := writeThreads(t,
		workerRecord("thr-w", 4242, ownStart, host),
		workerRecord("thr-real", 7001, ownStart, host))
	if !AttendedSessionLive(root, "codex-lane") {
		t.Fatal("a real attended session beside a finished own worker must still hold the lane")
	}
}

func TestNoteOwnConsumer_IsBounded(t *testing.T) {
	resetOwnConsumers(t)
	for i := 0; i < ownConsumerMax*3; i++ {
		noteOwnConsumer(1000+i, ownStart)
		noteOwnConsumer(1000+i, ownStart) // a duplicate must not grow the list
	}
	ownConsumerMu.Lock()
	n, first := len(ownConsumerList), ownConsumerList[0].pid
	ownConsumerMu.Unlock()
	if n != ownConsumerMax || first != 1000+ownConsumerMax*2 {
		t.Fatalf("list len %d first pid %d; want %d and the oldest dropped", n, first, ownConsumerMax)
	}
}

// A live consumer adopted from the durable marker (loop restarted) is remembered
// too, when its start time is known. The test process stands in for the consumer.
func TestAdoptedConsumerIsRemembered(t *testing.T) {
	resetOwnConsumers(t)
	root := t.TempDir()
	pid, start := os.Getpid(), PIDStartTimeOf(os.Getpid())
	if start == "" {
		t.Skip("no start-time probe")
	}
	if err := writeConsumerPIDFile(root, "codex-lane", pid, start); err != nil {
		t.Fatal(err)
	}
	if adoptRunningConsumerLocked(root, "codex-lane") == nil {
		t.Fatal("live marker not adopted")
	}
	if !isOwnConsumerRecord(&Thread{PID: pid, StartTime: start, Host: thisHost(t)}) {
		t.Fatal("adopted consumer was not remembered")
	}
}

// admitConsumer is the one spawn path: the consumer it starts must be remembered
// with the start time registration would record.
func TestNoteOwnConsumer_RecordedFromRegistrationProbe(t *testing.T) {
	resetOwnConsumers(t)
	setPIDStartFn(func(int) string { return ownStart })
	t.Cleanup(func() { setPIDStartFn(nil) })
	noteOwnConsumer(4242, PIDStartTimeOf(4242))
	root := writeThreads(t, workerRecord("thr-w", 4242, PIDStartTimeOf(4242), thisHost(t)))
	if AttendedSessionLive(root, "codex-lane") {
		t.Fatal("record carrying the registration-probe start time was not matched")
	}
}
