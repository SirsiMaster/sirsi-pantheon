//go:build unix

package router

import (
	"os"
	"path/filepath"
	"sync"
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
