package routerstore

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A regular file at the notify path is not a FIFO: reading it returns EOF
// forever, which used to spin a goroutine at 100% CPU. Refuse it up front.
func TestListenNotifyRefusesNonFIFO(t *testing.T) {
	s := openTestStore(t)
	p := s.NotifyPath("worker")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not a fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := s.ListenNotify(ctx, "worker")
	if err == nil {
		t.Fatalf("ListenNotify accepted a regular file at the FIFO path (channel %v)", events)
	}
}

// An open failure must surface to the caller, not close the channel silently
// from inside the goroutine (the lane would look alive and never wake).
func TestListenNotifyReturnsOpenError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores FIFO permissions")
	}
	s := openTestStore(t)
	p := s.NotifyPath("worker")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o000); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.ListenNotify(ctx, "worker"); err == nil {
		t.Fatal("ListenNotify returned no error for a FIFO it cannot open")
	}
}
