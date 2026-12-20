package routerstore

import (
	"context"
	"syscall"
	"testing"
	"time"
)

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error)        { return 0, syscall.EIO }
func (brokenReader) SetReadDeadline(time.Time) error { return nil }

// A persistent non-timeout read error ends the pump (the caller closes the
// channel) rather than spinning at 100% CPU.
func TestPumpNotifyEndsOnPersistentReadError(t *testing.T) {
	events := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		pumpNotify(context.Background(), brokenReader{}, events)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pumpNotify kept spinning on a persistent read error")
	}
}
