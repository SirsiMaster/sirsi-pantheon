package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRejectedSessionIsNotReloadedFromUnremovableCache(t *testing.T) {
	rs := newRemoteStore("http://fixture.invalid", "", &callerBinding{agent: "fixture"})
	rs.sessionDir = t.TempDir()
	data, err := json.Marshal(Session{ID: "old", Secret: "fixture", RuntimeHash: rs.runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rs.sessionPath(), data, 0600); err != nil {
		t.Fatal(err)
	}
	// A read-only directory makes removing the cache file fail.
	if err := os.Chmod(rs.sessionDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rs.sessionDir, 0700) })
	rs.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{}`
		switch {
		case strings.HasSuffix(req.URL.Path, "/MintSession"):
			body = `{"result":[{"id":"fresh","secret":"fixture"}]}`
		case req.Header.Get("X-Sirsi-Session") != "fresh":
			status, body = http.StatusUnauthorized, `{"error":{"message":"`+ErrSessionUnknown.Error()+`"}}`
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	if err := rs.callCtx(context.Background(), "Get", nil); err != nil {
		t.Fatalf("call with an unremovable rejected cache: %v", err)
	}
}

func TestLateRejectionFencesInFlightCacheLoad(t *testing.T) {
	rs := newRemoteStore("http://fixture.invalid", "", &callerBinding{agent: "fixture"})
	var mintCalls atomic.Int32
	rs.client = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		mintCalls.Add(1)
		return nil, errors.New("unexpected fixture network request")
	})}
	rs.sessionDir = t.TempDir()
	data, err := json.Marshal(Session{ID: "old", Secret: "fixture", RuntimeHash: rs.runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rs.sessionPath(), data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	done := make(chan struct{})
	result := make(chan error, 1)
	rs.readSessionFile = func(path string) ([]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		close(entered)
		select {
		case <-release:
			return io.ReadAll(f)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	go func() { defer close(done); _, err := rs.ensureSession(ctx); result <- err }()
	defer func() {
		unblock()
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("cache fixture did not stop")
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("cache read did not start")
	}
	rs.dropSessionIfCurrent("old")
	unblock()
	select {
	case err := <-result:
		if !errors.Is(err, ErrSessionUnknown) {
			t.Fatalf("old in-flight cache load was not fenced: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cache load did not finish")
	}
	if mintCalls.Load() != 0 {
		t.Fatal("cache control unexpectedly attempted to mint")
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.session.ID != "" {
		t.Fatal("rejected cache session was installed")
	}
}
