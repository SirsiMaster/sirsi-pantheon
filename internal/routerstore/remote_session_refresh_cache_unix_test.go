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
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := rs.ensureSession(ctx); result <- err }()
	ready := make(chan error, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	writerDone := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			ready <- err
			return
		}
		ready <- nil
		<-release
		_, err = f.Write(data)
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		writerDone <- err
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
