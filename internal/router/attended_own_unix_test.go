//go:build unix

package router

import "testing"

// The one spawn path remembers the consumer it starts, with the start time a
// registration of that pid would record.
func TestAdmitConsumerRemembersSpawnedConsumer(t *testing.T) {
	resetOwnConsumers(t)
	root := t.TempDir()
	run, adopted, err := admitConsumer(root, "spawn-agent", admissionConsumer(t, "sleep 30"))
	if err != nil || adopted {
		t.Fatalf("admitConsumer: adopted=%v err=%v", adopted, err)
	}
	defer func() { _ = terminateConsumer(run.pid, run.startedAt, run.done != nil) }() // our own child
	rec := &Thread{PID: run.pid, StartTime: PIDStartTimeOf(run.pid), Host: thisHost(t)}
	if rec.StartTime == "" || !isOwnConsumerRecord(rec) {
		t.Fatalf("spawned consumer pid %d not remembered (start %q)", run.pid, rec.StartTime)
	}
}
