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

func TestAmbiguousClaimFailureIsNotRetriedOrCalledUnsent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"read wrapping DNS", &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}},
		{"joined dial and unknown", errors.Join(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, errors.New("response lost"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, lane, id := t.TempDir(), "fixture", "ambiguous"
			for _, dir := range []string{"req", "res", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			request := filepath.Join(root, lane, "req", id+".json")
			if err := writeAtomic(request, spoolRequest{Method: "ClaimTask", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, tc.err
			})}}
			rl.handleOne(context.Background(), lane, request)
			raw, err := os.ReadFile(filepath.Join(root, lane, "res", id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var response spoolResponse
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			if calls != 1 || response.Status != http.StatusBadGateway || strings.Contains(string(response.Body), "claim not sent") {
				t.Fatalf("calls=%d status=%d body=%s", calls, response.Status, response.Body)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
				t.Fatalf("unknown claim not retained: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unknown claim was queued: %v", err)
			}
		})
	}
}

func TestRemoteClaimSeesOfflineDisposition(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edge        error
		unavailable bool
		calls       int
	}{
		{"unsent", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, true, 2},
		{"ambiguous", &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, lane := t.TempDir(), "fixture"
			transport := newSpoolTransport(root, lane)
			transport.wait = 5 * time.Second
			rs := newRemoteStore("spool://"+root, "", &callerBinding{agent: lane})
			rs.client = &http.Client{Transport: transport}
			rs.perCall = 5 * time.Second
			rs.session = Session{ID: "fixture", Secret: "fixture"}
			calls := 0
			rl := &Relay{Spool: root, Base: "http://fixture.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, tc.edge })}}
			done := make(chan error, 1)
			go func() { _, err := rs.ClaimTask(lane, "task", "worker", "thread", time.Minute); done <- err }()
			deadline := time.Now().Add(4 * time.Second)
			var request string
			for time.Now().Before(deadline) {
				files, err := filepath.Glob(filepath.Join(root, lane, "req", "*.json"))
				if err != nil {
					t.Fatal(err)
				}
				if len(files) == 1 {
					request = files[0]
					break
				}
				select {
				case err := <-done:
					t.Fatalf("client returned before relay: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			if request == "" {
				t.Fatal("no request from remote client")
			}
			rl.handleOne(context.Background(), lane, request)
			select {
			case err := <-done:
				if err == nil || errors.Is(err, ErrServiceUnavailable) != tc.unavailable {
					t.Fatalf("unexpected client error: %v", err)
				}
				if tc.unavailable && (!strings.Contains(err.Error(), "not sent") || !strings.Contains(err.Error(), "not queued")) {
					t.Fatalf("missing explanation: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("client did not receive relay response")
			}
			if calls != tc.calls {
				t.Fatalf("edge calls=%d want %d", calls, tc.calls)
			}
			queued, err := filepath.Glob(filepath.Join(root, lane, "outbox", "*.json"))
			if err != nil || len(queued) != 0 {
				t.Fatalf("unexpected outbox: %v %v", queued, err)
			}
		})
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
