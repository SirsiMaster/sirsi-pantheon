package routerstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestWaitSeesSendFromAnotherInstance: two handles on one database stand in
// for two Cloud Run instances. A Send through B cannot wake A's in-process
// channel, so A's Wait must notice by its short shared re-check, not at the
// 30 s safety tick.
func TestWaitSeesSendFromAnotherInstance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	a := openBackendStore(t, path)
	t.Cleanup(func() { _ = a.Close() })
	b := openBackendStore(t, path)
	t.Cleanup(func() { _ = b.Close() })
	a.notifyDir, b.notifyDir = t.TempDir(), t.TempDir()
	a.multiInstance, b.multiInstance = true, true

	done := make(chan bool, 1)
	go func() {
		ok, err := a.Wait(context.Background(), "worker", 5*time.Second)
		if err != nil {
			t.Errorf("wait: %v", err)
		}
		done <- ok
	}()
	time.Sleep(50 * time.Millisecond) // A parks
	start := time.Now()
	if _, _, err := b.SendGuarded(SendReq{From: "x", To: "worker", Title: "cross"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("Wait returned without the item")
		}
		t.Logf("woke %v after cross-instance send", time.Since(start))
	case <-time.After(time.Second):
		t.Fatal("Wait on instance A did not see a Send handled by instance B within 1s")
	}
}
