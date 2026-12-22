package routerstore

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A settled held prefix must not keep the lane worker from rescanning req/:
// while held 002 is still in flight, a fresh request must already be dispatched.
func TestLaneWorkerOutboxPassYieldsToFreshRequest(t *testing.T) {
	spool, lane := t.TempDir(), "yield-lane"
	for _, d := range []string{"req", "outbox", "inflight", "res"} {
		if err := os.MkdirAll(filepath.Join(spool, lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gates := map[string]chan struct{}{}
	for _, id := range []string{"001", "002", "003"} {
		gates[id] = make(chan struct{})
		env := spoolRequest{Method: "SendGuarded", Body: []byte(`{"id":"` + id + `"}`)}
		if err := writeAtomic(filepath.Join(spool, lane, "outbox", id+".json"), env, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entered, fresh := make(chan string, 3), make(chan struct{}, 1)
	var mu sync.Mutex
	closed := map[string]bool{}
	release := func(id string) {
		mu.Lock()
		defer mu.Unlock()
		if !closed[id] {
			closed[id] = true
			close(gates[id])
		}
	}
	releaseAll := func() {
		for id := range gates {
			release(id)
		}
	}
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		for id, g := range gates {
			if strings.Contains(body, `"`+id+`"`) {
				entered <- id
				<-g
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"result":["fixture",true]}`)), Header: http.Header{}}, nil
			}
		}
		fresh <- struct{}{}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"result":["fixture",true]}`)), Header: http.Header{}}, nil
	})
	rl := &Relay{Spool: spool, Base: "http://relay.invalid", Token: "t", Client: &http.Client{Transport: rt}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	go func() { rl.laneWorker(ctx, lane, wake); close(done) }()
	t.Cleanup(func() {
		cancel()
		releaseAll()
		<-done
		rl.workers.Wait()
	})
	wait := func(want string) {
		t.Helper()
		select {
		case got := <-entered:
			if got != want {
				t.Fatalf("held retry order: got %s want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("held %s never retried", want)
		}
	}
	wake <- struct{}{}
	wait("001") // worker is inside the outbox pass; req/ was already scanned empty
	if err := writeAtomic(filepath.Join(spool, lane, "req", "fresh.json"), spoolRequest{Method: "SendGuarded", Body: []byte(`{"x":1}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	release("001")
	wait("002")
	select {
	case <-fresh:
	case <-time.After(2 * time.Second):
		t.Fatal("fresh request starved while the worker drained the held outbox")
	}
}
