package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// An offline task claim must not be replayed after its caller has left. This
// uses a temporary SQLite store and isolated HTTP service, without the RPC auth layer.
func TestOfflineTaskClaimDoesNotRunWithoutCaller(t *testing.T) {
	store := newTestStore(t)
	if err := store.AddTask(Task{Agent: "fixture", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	var claims atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims.Add(1)
		lease, err := store.ClaimTask("fixture", "task", "worker", "thread", time.Minute)
		if err != nil {
			t.Errorf("fixture claim: %v", err)
			w.WriteHeader(500)
			return
		}
		value, err := json.Marshal(lease)
		if err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(wireResponse{Result: []json.RawMessage{value}})
	}))
	defer service.Close()
	var down atomic.Bool
	down.Store(true)
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if down.Load() {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
		return transport.RoundTrip(r)
	})}
	spool, lane, id := t.TempDir(), "fixture", "001"
	for _, dir := range []string{"req", "res", "outbox", "inflight"} {
		if err := os.MkdirAll(filepath.Join(spool, lane, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	request := filepath.Join(spool, lane, "req", id+".json")
	if err := writeAtomic(request, spoolRequest{Method: "ClaimTask", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Spool: spool, Base: service.URL, Client: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rl.handleOne(context.Background(), lane, request)
	responsePath := filepath.Join(spool, lane, "res", id+".json")
	before, err := os.ReadFile(responsePath)
	if err != nil {
		t.Fatal(err)
	}
	var response spoolResponse
	if err := json.Unmarshal(before, &response); err != nil || response.Status != http.StatusServiceUnavailable || !strings.Contains(string(response.Body), "not sent") || !strings.Contains(string(response.Body), "not queued") {
		t.Fatalf("initial result: status=%d body=%s err=%v", response.Status, response.Body, err)
	}
	if claims.Load() != 0 {
		t.Fatal("offline claim reached fixture")
	}
	down.Store(false)
	if remaining := rl.drainOutbox(context.Background(), lane); remaining != 0 || claims.Load() != 0 {
		t.Fatalf("offline claim was replayed: remaining=%d claims=%d", remaining, claims.Load())
	}
	task, err := store.GetTask(lane, "task")
	if err != nil || task.Status != "pending" {
		t.Fatalf("offline claim changed task: status=%q err=%v", task.Status, err)
	}
	lease, err := store.ClaimTask(lane, "task", "other", "other-thread", time.Minute)
	if err != nil || lease == nil || lease.Token == "" {
		t.Fatalf("another worker could not claim: %v", err)
	}
	after, err := os.ReadFile(responsePath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("caller response unexpectedly changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(spool, lane, "outbox", id+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outbox still present: %v", err)
	}
}

func TestLeaseClaimClassificationCoversStoreCapabilities(t *testing.T) {
	store := reflect.TypeOf((*Store)(nil)).Elem()
	types := map[reflect.Type]bool{
		reflect.TypeOf((*Lease)(nil)):      true,
		reflect.TypeOf((*TaskLease)(nil)):  true,
		reflect.TypeOf((*WakeEvent)(nil)):  true,
		reflect.TypeOf(TaskResumeResult{}): true,
	}
	seen := map[string]bool{}
	for i := 0; i < store.NumMethod(); i++ {
		method := store.Method(i)
		for j := 0; j < method.Type.NumOut(); j++ {
			if types[method.Type.Out(j)] {
				seen[method.Name] = true
				if !isLeaseClaim(method.Name) || isPureRead(method.Name) {
					t.Errorf("capability method %s has incorrect queue classification", method.Name)
				}
			}
		}
	}
	for method := range leaseClaims {
		if !seen[method] {
			t.Errorf("classified lease method %s no longer returns a recognized capability", method)
		}
	}
}
