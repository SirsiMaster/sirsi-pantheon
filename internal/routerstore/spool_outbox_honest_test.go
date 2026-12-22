package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// statusTransport answers each held request with the status scripted for its id
// (default 200) and records the ids it was called with, in order.
type statusTransport struct {
	mu     sync.Mutex
	status map[string]int
	calls  []string
}

func (t *statusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	id := bodyID(string(b))
	t.mu.Lock()
	t.calls = append(t.calls, id)
	st := t.status[id]
	t.mu.Unlock()
	if st == 0 {
		st = 200
	}
	return &http.Response{StatusCode: st, Body: io.NopCloser(strings.NewReader(`{"result":["fixture",true]}`)), Header: make(http.Header)}, nil
}

func honestRelay(t *testing.T, rt http.RoundTripper) (*Relay, string, *bytes.Buffer) {
	t.Helper()
	spool := t.TempDir()
	logs := &bytes.Buffer{}
	rl := &Relay{Spool: spool, Base: "http://svc.invalid", Token: "t",
		Log: slog.New(slog.NewTextHandler(logs, nil)), Client: &http.Client{Transport: rt}}
	return rl, filepath.Join(spool, "x"), logs
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// A held mutation the service refuses (401: the signature is older than its 60 s
// window) is NOT delivered. It is kept in failed/, logged at ERROR, and the
// drain goes on to the later items in order.
func TestOutboxRejectedMutationIsParkedNotDeleted(t *testing.T) {
	rt := &statusTransport{status: map[string]int{"001-x": 401}}
	rl, lane, logs := honestRelay(t, rt)
	seedOutbox(t, lane, "001-x", "002-x", "003-x")

	if remaining := rl.drainOutbox(context.Background(), "x"); remaining != 0 {
		t.Fatalf("a rejected item must not stop the drain, remaining=%d", remaining)
	}
	if !exists(filepath.Join(lane, "failed", "001-x.json")) {
		t.Fatal("rejected mutation must be kept in failed/")
	}
	if exists(filepath.Join(lane, "outbox", "001-x.json")) || exists(filepath.Join(lane, "inflight", "001-x.json")) {
		t.Fatal("rejected mutation must leave outbox/ and inflight/")
	}
	if got := strings.Join(rt.calls, ","); got != "001-x,002-x,003-x" {
		t.Fatalf("later items must still drain in order, calls=%s", got)
	}
	out := logs.String()
	if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "held request REJECTED on retry") || !strings.Contains(out, "status=401") || !strings.Contains(out, "method=SendGuarded") {
		t.Fatalf("missing ERROR rejection log: %s", out)
	}
	if strings.Count(out, "held request delivered on retry") != 2 {
		t.Fatalf("only the two accepted items may be called delivered: %s", out)
	}
	// A parked item is never re-forwarded.
	rl.drainOutbox(context.Background(), "x")
	if len(rt.calls) != 3 {
		t.Fatalf("parked item was re-forwarded: %v", rt.calls)
	}
}

// A held mutation the service accepts is delivered and removed, as before.
func TestOutboxAcceptedMutationIsDelivered(t *testing.T) {
	rt := &statusTransport{}
	rl, lane, logs := honestRelay(t, rt)
	seedOutbox(t, lane, "001-x")
	if rl.drainOutbox(context.Background(), "x") != 0 {
		t.Fatal("drain should be complete")
	}
	if exists(filepath.Join(lane, "outbox", "001-x.json")) || exists(filepath.Join(lane, "failed", "001-x.json")) {
		t.Fatal("delivered item must be gone from outbox/ and not in failed/")
	}
	if !strings.Contains(logs.String(), "held request delivered on retry") {
		t.Fatalf("missing delivered log: %s", logs.String())
	}
}

type dialFailTransport struct{ calls int }

func (t *dialFailTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls++
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

// A pure read that cannot reach the service fails at once with 503 and leaves no
// custody; a mutation in the same situation is still held (ADR-069).
func TestUnsentPureReadIsNotQueued(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
		held   bool
	}{
		{"ListThreads", http.StatusServiceUnavailable, false},
		{"Inbox", http.StatusServiceUnavailable, false},
		{"GetThreadRecord", http.StatusServiceUnavailable, false},
		{"SendGuarded", http.StatusAccepted, true},
	} {
		t.Run(tc.method, func(t *testing.T) {
			rt := &dialFailTransport{}
			rl, lane, _ := honestRelay(t, rt)
			for _, d := range []string{"req", "res", "inflight"} {
				if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			req := filepath.Join(lane, "req", "001-x.json")
			if err := writeAtomic(req, spoolRequest{Method: tc.method, Body: []byte(`{"id":"001-x"}`)}, 0o600); err != nil {
				t.Fatal(err)
			}
			rl.handleOne(context.Background(), "x", req)
			data, err := os.ReadFile(filepath.Join(lane, "res", "001-x.json"))
			if err != nil {
				t.Fatal(err)
			}
			var sr spoolResponse
			if err := json.Unmarshal(data, &sr); err != nil || sr.Status != tc.status {
				t.Fatalf("status=%d err=%v body=%s", sr.Status, err, sr.Body)
			}
			if tc.status == http.StatusServiceUnavailable && !strings.Contains(string(sr.Body), "read not queued") {
				t.Fatalf("503 must say not queued: %s", sr.Body)
			}
			for _, d := range []string{"outbox", "failed"} {
				if exists(filepath.Join(lane, d, "001-x.json")) != (d == "outbox" && tc.held) {
					t.Fatalf("%s custody wrong for %s", d, tc.method)
				}
			}
			if exists(filepath.Join(lane, "inflight", "001-x.json")) || exists(req) {
				t.Fatalf("inflight/req must be empty for %s", tc.method)
			}
		})
	}
}

// Reads already sitting in outbox/ from an older relay are discarded (not sent,
// not parked), one summary line per drain, and the mutations around them still go.
func TestOutboxDiscardsPreExistingHeldReads(t *testing.T) {
	rt := &statusTransport{}
	rl, lane, logs := honestRelay(t, rt)
	if err := os.MkdirAll(filepath.Join(lane, "outbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct{ id, method string }{{"001-x", "ListTasks"}, {"002-x", "SendGuarded"}, {"003-x", "Inbox"}, {"004-x", "ListThreads"}} {
		if err := writeAtomic(filepath.Join(lane, "outbox", e.id+".json"), spoolRequest{Method: e.method, Body: []byte(`{"id":"` + e.id + `"}`)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rl.drainOutbox(context.Background(), "x") != 0 {
		t.Fatal("drain should be complete")
	}
	if got := strings.Join(rt.calls, ","); got != "002-x" {
		t.Fatalf("only the mutation may be forwarded, calls=%q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(lane, "outbox", "*.json")); len(left) != 0 {
		t.Fatalf("outbox not empty: %v", left)
	}
	if failed, _ := filepath.Glob(filepath.Join(lane, "failed", "*.json")); len(failed) != 0 {
		t.Fatalf("discarded reads must not go to failed/: %v", failed)
	}
	if n := strings.Count(logs.String(), "discarded held pure reads from outbox"); n != 1 || !strings.Contains(logs.String(), "count=3") {
		t.Fatalf("want one summary line with count=3: %s", logs.String())
	}
}

// Every Store method is classified exactly once as a pure read or not, so a new
// method cannot silently become queueable-or-droppable.
func TestEveryStoreMethodIsClassifiedForTheRelay(t *testing.T) {
	st := reflect.TypeOf((*Store)(nil)).Elem()
	seen := map[string]bool{}
	for i := 0; i < st.NumMethod(); i++ {
		name := st.Method(i).Name
		seen[name] = true
		r, n := pureReads[name], notPureReads[name]
		if r == n {
			t.Errorf("Store.%s must be in exactly one of pureReads / notPureReads (in pureReads=%v, in notPureReads=%v); if unsure it is NOT a read", name, r, n)
		}
	}
	for _, m := range []map[string]bool{pureReads, notPureReads} {
		for name := range m {
			if !seen[name] {
				t.Errorf("%s is classified but is not a Store method", name)
			}
		}
	}
}
