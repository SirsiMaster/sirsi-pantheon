//go:build unix

package router

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A failed marker publication is not authority to kill a worker or to declare
// its spawn absent. The fixture worker has a bounded natural lifetime.
func TestConsumerMarkerFailurePreservesUncertainWorker(t *testing.T) {
	root := t.TempDir()
	ready := filepath.Join(root, "ready")
	rc := admissionConsumer(t, "trap '' TERM\nprintf ready > "+ready+"\nsleep 2")
	var workerPID atomic.Int64
	oldGrace := consumerKillGrace
	consumerKillGrace = 50 * time.Millisecond
	t.Cleanup(func() { consumerKillGrace = oldGrace })
	setPIDStartFn(func(pid int) string {
		workerPID.Store(int64(pid))
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := os.Mkdir(consumerPIDFilePath(root, "fixture"), 0700); err != nil {
			return ""
		}
		return "fixture-start"
	})
	t.Cleanup(func() { setPIDStartFn(nil) })
	// Keep the synthetic process group alive until any old rollback timer has
	// fired, and let the new behavior's worker finish on its own.
	t.Cleanup(func() { time.Sleep(2200 * time.Millisecond) })
	_, _, err := admitConsumer(root, "fixture", rc)
	if err == nil {
		t.Fatal("marker publication unexpectedly succeeded")
	}
	pid := int(workerPID.Load())
	if pid < 2 {
		t.Fatal("fixture worker was not started")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("worker was terminated: %v", err)
	}
	if _, _, nextErr := admitConsumer(root, "fixture", rc); !errors.Is(nextErr, ErrConsumerSpawnUncertain) {
		t.Fatalf("second admission did not retain uncertainty: %v", nextErr)
	}
	if _, err := os.Stat(consumerSpawnIntentPath(root, "fixture")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Fatal("uncertain spawn intent was removed")
		}
		t.Fatalf("inspect intent: %v", err)
	}
}
