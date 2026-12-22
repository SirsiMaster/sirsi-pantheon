package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestQueuedWireEnvelopeMatchesRemoteDecoding(t *testing.T) {
	for _, body := range []string{
		`{}`, `null`, `{"result":null}`, `{"result":[]}`, `{"result":[1,{"x":true},null]}`,
		`{"result":{}}`, `{"result":1}`, `{"result":"x"}`, `{"result":true}`,
		`{"error":null}`, `{"error":"bad"}`, `{"machine_id_adopted":"yes"}`,
		`{"lane_pin":{"enforced":"yes"}}`, `{"result":[],"result":{}}`, `{"result":[}`,
		`{"result":[[1,2],{"a":[3,4]},"a,b\\\"c",null]}`,
		`{"result":[1],"result":null}`, `{"result":null,"result":[1,2]}`,
	} {
		var remote wireResponse
		var queued queuedWireResponse
		remoteErr := json.Unmarshal([]byte(body), &remote)
		queuedErr := json.Unmarshal([]byte(body), &queued)
		if (remoteErr == nil) != (queuedErr == nil) {
			t.Errorf("%s: remote=%v queued=%v", body, remoteErr, queuedErr)
		}
		if remoteErr == nil && queuedErr == nil && len(remote.Result) != queued.Result.count {
			t.Errorf("%s: remote count=%d queued count=%d", body, len(remote.Result), queued.Result.count)
		}
	}
}

func TestQueuedWireLargeResultDoesNotAllocatePerElement(t *testing.T) {
	body := []byte(`{"result":[` + strings.Repeat(`0,`, 19999) + `0]}`)
	allocations := testing.AllocsPerRun(3, func() {
		var response queuedWireResponse
		if err := json.Unmarshal(body, &response); err != nil {
			panic(err)
		}
	})
	if allocations > 100 {
		t.Fatalf("%.0f allocations for 20,000 elements", allocations)
	}
}

func TestQueuedWireErrorRetainsRequestAndStopsCurrentDrain(t *testing.T) {
	var calls atomic.Int32
	service := &server{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		service.writeCallErr(w, "ClaimTask", ErrLeaseInvalid)
	}))
	defer upstream.Close()
	root, lane := t.TempDir(), "fixture"
	for _, dir := range []string{"outbox", "inflight"} {
		if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"001", "002"} {
		if err := writeAtomic(filepath.Join(root, lane, "outbox", id+".json"), spoolRequest{Method: "ClaimTask", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	rl := &Relay{Spool: root, Base: upstream.URL, Client: upstream.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	remaining, _ := rl.drainOutboxPass(context.Background(), lane, 0)
	if remaining == 0 || calls.Load() != 1 {
		t.Fatalf("remaining=%d calls=%d, want unresolved first and one call", remaining, calls.Load())
	}
	if _, err := os.Stat(filepath.Join(root, lane, "failed", "001.json")); err != nil {
		t.Fatalf("first request not retained: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, lane, "outbox", "002.json")); err != nil {
		t.Fatalf("second request not retained: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, lane, "inflight", "001.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first remains inflight: %v", err)
	}
}

func TestQueuedWireSuccessStillSettles(t *testing.T) {
	for _, body := range []string{`{}`, `{"result":[]}`, `{"error":null,"result":[]}`, `{"error":{"message":"x"},"error":null}`} {
		t.Run(body, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer upstream.Close()
			root, lane, id := t.TempDir(), "fixture", "001"
			for _, dir := range []string{"outbox", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, lane, "outbox", id+".json")
			if err := writeAtomic(path, spoolRequest{Method: "AckItem", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
				t.Fatal(err)
			}
			rl := &Relay{Spool: root, Base: upstream.URL, Client: upstream.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if got := rl.retryOutboxOne(context.Background(), lane, path); got != outboxDelivered {
				t.Fatalf("outcome=%v, want delivered", got)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "inflight", id+".json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("settled request remains inflight: %v", err)
			}
		})
	}
}

func TestQueuedUnconfirmedResponseRetainsRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty-200", http.StatusOK, ""},
		{"non-json-200", http.StatusOK, "upstream temporarily unavailable"},
		{"invalid-error-shape", http.StatusOK, `{"error":"failed"}`},
		{"invalid-result-shape", http.StatusOK, `{"result":{}}`},
		{"invalid-known-field", http.StatusOK, `{"machine_id_adopted":"yes"}`},
		{"duplicate-error-last-non-null", http.StatusOK, `{"error":null,"error":{"message":"refused"}}`},
		{"mixed-case-error", http.StatusOK, `{"ERROR":{"message":"refused"}}`},
		{"accepted", http.StatusAccepted, `{"result":[]}`},
		{"no-content", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			root, lane, id := t.TempDir(), "fixture", "001"
			for _, dir := range []string{"outbox", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, lane, "outbox", id+".json")
			if err := writeAtomic(path, spoolRequest{Method: "ClaimTask", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
				t.Fatal(err)
			}
			rl := &Relay{Spool: root, Base: upstream.URL, Client: upstream.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if got := rl.retryOutboxOne(context.Background(), lane, path); got != outboxUnknown {
				t.Fatalf("outcome=%v, want unknown", got)
			}
			if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
				t.Fatalf("request not retained: %v", err)
			}
		})
	}
}

func TestQueuedEmptyResponseRetainsFirstAndStopsCurrentDrain(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	root, lane := t.TempDir(), "fixture"
	for _, dir := range []string{"outbox", "inflight"} {
		if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"001", "002"} {
		if err := writeAtomic(filepath.Join(root, lane, "outbox", id+".json"), spoolRequest{Method: "ClaimTask", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	original, err := os.ReadFile(filepath.Join(root, lane, "outbox", "001.json"))
	if err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Spool: root, Base: upstream.URL, Client: upstream.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	remaining, yielded := rl.drainOutboxPass(context.Background(), lane, 0)
	if remaining != 2 || yielded || calls.Load() != 1 {
		t.Fatalf("remaining=%d yielded=%v calls=%d, want unresolved first and one call", remaining, yielded, calls.Load())
	}
	retained, err := os.ReadFile(filepath.Join(root, lane, "failed", "001.json"))
	if err != nil || string(retained) != string(original) {
		t.Fatalf("first request not retained intact: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, lane, "outbox", "002.json")); err != nil {
		t.Fatalf("second request not retained: %v", err)
	}
}

func TestQueuedResultCountMatchesMethod(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		want               outboxOutcome
	}{
		{"missing-result", "ClaimTask", `{}`, outboxUnknown},
		{"extra-result", "AckItem", `{"result":[true]}`, outboxUnknown},
		{"expected-result", "ClaimTask", `{"result":[null]}`, outboxDelivered},
		{"expected-object", "ClaimTask", `{"result":[{}]}`, outboxDelivered},
		{"wrong-lease-number", "ClaimTask", `{"result":[7]}`, outboxUnknown},
		{"wrong-lease-array", "ClaimTask", `{"result":[[]]}`, outboxUnknown},
		{"two-results", "SendGuarded", `{"result":["id",true]}`, outboxDelivered},
		{"wrong-string-type", "SendGuarded", `{"result":[7,true]}`, outboxUnknown},
		{"wrong-bool-type", "SendGuarded", `{"result":["id","true"]}`, outboxUnknown},
		{"null-bool-parity", "SendGuarded", `{"result":["id",null]}`, outboxDelivered},
		{"duplicate-correct-last", "SendGuarded", `{"result":[7,true],"result":["id",true]}`, outboxDelivered},
		{"duplicate-invalid-last", "SendGuarded", `{"result":["id",true],"result":[7,true]}`, outboxUnknown},
		{"missing-one-result", "SendGuarded", `{"result":["id"]}`, outboxUnknown},
		{"zero-result", "AckItem", `{}`, outboxDelivered},
		{"unknown-method", "FutureMethod", `{}`, outboxUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) }))
			defer upstream.Close()
			root, lane, id := t.TempDir(), "fixture", "001"
			for _, dir := range []string{"outbox", "inflight"} {
				if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, lane, "outbox", id+".json")
			if err := writeAtomic(path, spoolRequest{Method: tc.method, Body: []byte(`{"args":[]}`)}, 0600); err != nil {
				t.Fatal(err)
			}
			rl := &Relay{Spool: root, Base: upstream.URL, Client: upstream.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if got := rl.retryOutboxOne(context.Background(), lane, path); got != tc.want {
				t.Fatalf("outcome=%v, want %v", got, tc.want)
			}
			if tc.want == outboxUnknown {
				if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
					t.Fatalf("request not retained: %v", err)
				}
			}
		})
	}
}

func TestQueuedPrimitiveShapeMatchesRemoteDecode(t *testing.T) {
	contract, count, ok := queuedResultContract("SendGuarded")
	if !ok || count != 2 {
		t.Fatal("unexpected SendGuarded signature")
	}
	for _, value := range []string{
		`["id",true]`, `[null,null]`, `["a,b\\\"c", false]`,
		`[1,true]`, `["id","true"]`, `[{},true]`, `["id",[]]`, `[true,null]`,
	} {
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(value), &raw); err != nil {
			t.Fatalf("bad test fixture %q: %v", value, err)
		}
		var id string
		var sent bool
		remoteErr := errors.Join(json.Unmarshal(raw[0], &id), json.Unmarshal(raw[1], &sent))
		result := queuedResultShape{method: contract}
		if err := json.Unmarshal([]byte(value), &result); err != nil {
			t.Fatal(err)
		}
		if (remoteErr != nil) != result.invalidResultShape || result.count != 2 {
			t.Errorf("%s: remote=%v, invalid=%v count=%d", value, remoteErr, result.invalidResultShape, result.count)
		}
	}
}

func FuzzQueuedResultShapeMatchesRemote(f *testing.F) {
	for _, seed := range []string{
		`null`, `[]`, `["id",true]`, `[null,null]`, `[1,true]`, `["id",{}]`,
		`[[1,2],{"x":["a,b",null]},"quoted\\\"text"]`,
	} {
		f.Add([]byte(seed))
	}
	contract, _, ok := queuedResultContract("SendGuarded")
	if !ok {
		f.Fatal("missing SendGuarded contract")
	}
	leaseContract, _, ok := queuedResultContract("ClaimTask")
	if !ok {
		f.Fatal("missing ClaimTask contract")
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var reference []json.RawMessage
		if json.Unmarshal(raw, &reference) != nil {
			return
		}
		got := queuedResultShape{method: contract}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("reference accepted but scanner rejected: %v", err)
		}
		if got.count != len(reference) {
			t.Fatalf("count=%d want=%d", got.count, len(reference))
		}
		if len(reference) == 1 {
			var lease *TaskLease
			remoteErr := json.Unmarshal(reference[0], &lease)
			leaseShape := queuedResultShape{method: leaseContract}
			if err := json.Unmarshal(raw, &leaseShape); err != nil {
				t.Fatal(err)
			}
			if remoteErr == nil && leaseShape.invalidResultShape {
				t.Fatalf("valid lease shape rejected")
			}
		}
		if len(reference) == 2 {
			var id string
			var sent bool
			wantInvalid := errors.Join(json.Unmarshal(reference[0], &id), json.Unmarshal(reference[1], &sent)) != nil
			if got.invalidResultShape != wantInvalid {
				t.Fatalf("invalid=%v want=%v", got.invalidResultShape, wantInvalid)
			}
		}
	})
}

func TestQueuedTaskLeaseShapeMatchesRemoteDecode(t *testing.T) {
	contract, count, ok := queuedResultContract("ClaimTask")
	if !ok || count != 1 {
		t.Fatal("unexpected ClaimTask signature")
	}
	for _, value := range []string{`[null]`, `[{}]`, `[{"task_id":"a"}]`, `[7]`, `[[]]`, `["lease"]`, `[true]`} {
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(value), &raw); err != nil {
			t.Fatalf("bad test fixture %q: %v", value, err)
		}
		var lease *TaskLease
		remoteErr := json.Unmarshal(raw[0], &lease)
		result := queuedResultShape{method: contract}
		if err := json.Unmarshal([]byte(value), &result); err != nil {
			t.Fatal(err)
		}
		if (remoteErr != nil) != result.invalidResultShape || result.count != 1 {
			t.Errorf("%s: remote=%v, invalid=%v count=%d", value, remoteErr, result.invalidResultShape, result.count)
		}
	}
}

type queuedCustomJSON struct{}

func (*queuedCustomJSON) UnmarshalJSON([]byte) error { return nil }

type queuedCustomText struct{}

func (*queuedCustomText) UnmarshalText([]byte) error { return nil }

func TestQueuedStructShapeDoesNotGuessCustomDecoders(t *testing.T) {
	for _, contract := range []reflect.Type{
		reflect.TypeOf(func() (*queuedCustomJSON, error) { return nil, nil }),
		reflect.TypeOf(func() (*queuedCustomText, error) { return nil, nil }),
	} {
		value := []byte(`["custom"]`)
		var raw []json.RawMessage
		if err := json.Unmarshal(value, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw[0], reflect.New(contract.Out(0)).Interface()); err != nil {
			t.Fatalf("fixture custom decoder: %v", err)
		}
		shape := queuedResultShape{method: contract}
		if err := json.Unmarshal(value, &shape); err != nil || shape.invalidResultShape || shape.count != 1 {
			t.Fatalf("custom decoder was guessed: shape=%+v err=%v", shape, err)
		}
	}
}
