//go:build darwin || linux

package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestLateRejectionFencesInFlightCacheLoad(t *testing.T) {
	rs := newRemoteStore("http://fixture.invalid", "", &callerBinding{agent: "fixture"})
	rs.sessionDir = t.TempDir()
	path := rs.sessionPath()
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(Session{ID: "old", Secret: "fixture", RuntimeHash: rs.runtime})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	result := make(chan error, 1)
	ready := make(chan error, 1)
	release := make(chan struct{})
	writerDone := make(chan error, 1)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, err := rs.ensureSession(ctx); result <- err }()
	go func() {
		defer wg.Done()
		var fd int
		var err error
		for {
			fd, err = syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err == nil {
				break
			}
			if !errors.Is(err, syscall.ENXIO) {
				ready <- err
				return
			}
			select {
			case <-ctx.Done():
				ready <- ctx.Err()
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
		f := os.NewFile(uintptr(fd), "fixture-fifo-writer")
		ready <- nil
		<-release
		_, err = f.Write(data)
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		writerDone <- err
	}()
	allDone := make(chan struct{})
	go func() { wg.Wait(); close(allDone) }()
	defer func() {
		unblock()
		cancel()
		// A nonblocking read-write open releases a reader still waiting for a
		// writer, even if the other fixture goroutine exited before opening.
		if fd, openErr := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0); openErr == nil {
			_ = syscall.Close(fd)
		}
		select {
		case <-allDone:
		case <-time.After(2 * time.Second):
			t.Error("FIFO fixture goroutines did not stop")
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("cache reader did not start")
	}
	rs.dropSessionIfCurrent("old")
	unblock()
	select {
	case err := <-writerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("cache writer did not finish")
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrSessionUnknown) {
			t.Fatalf("old in-flight cache load was not fenced: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cache load did not finish")
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.session.ID != "" {
		t.Fatal("rejected cache session was installed")
	}
}
