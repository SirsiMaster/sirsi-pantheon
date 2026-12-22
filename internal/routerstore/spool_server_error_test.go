package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A server error can be emitted after a mutation was applied. The relay must
// neither claim rejection nor advertise a transient never-sent condition.
func TestMutationServerErrorRetainsUnknownOutcome(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504, 599} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("status-%d-held-%t", status, held), func(t *testing.T) {
				var applied atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					applied.Add(1)
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"error":{"message":"fixture failure"}}`)
				}))
				defer server.Close()
				root, lane, id := t.TempDir(), "fixture-lane", "fixture-1"
				for _, dir := range []string{"req", "res", "inflight", "outbox"} {
					if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
						t.Fatal(err)
					}
				}
				dir := "req"
				if held {
					dir = "outbox"
				}
				path := filepath.Join(root, lane, dir, id+".json")
				if err := writeAtomic(path, spoolRequest{Method: "MaatMutate", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
					t.Fatal(err)
				}
				rl := &Relay{Spool: root, Base: server.URL, Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				if held {
					if got := rl.retryOutboxOne(context.Background(), lane, path); got != outboxUnknown {
						t.Errorf("held outcome = %v, want unknown", got)
					}
				} else {
					rl.handleOne(context.Background(), lane, path)
					raw, err := os.ReadFile(filepath.Join(root, lane, "res", id+".json"))
					if err != nil {
						t.Fatal(err)
					}
					var response spoolResponse
					if err := json.Unmarshal(raw, &response); err != nil || response.Status != http.StatusBadGateway || !strings.Contains(string(response.Body), "OUTCOME UNKNOWN") {
						t.Errorf("fresh outcome status=%d body=%s err=%v", response.Status, response.Body, err)
					}
					if !strings.Contains(string(response.Body), "service may have applied") || strings.Contains(string(response.Body), "after receiving the request") {
						t.Errorf("response overstates service receipt: %s", response.Body)
					}
				}
				if applied.Load() != 1 {
					t.Errorf("service applied mutation %d times", applied.Load())
				}
				if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
					t.Errorf("missing unknown custody: %v", err)
				}
				if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unknown remained retryable: %v", err)
				}
			})
		}
	}
}

func TestPureReadServerUnavailableIsNotMutationUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"temporarily unavailable"}}`)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "request.json")
	if err := writeAtomic(path, spoolRequest{Method: "MaatRead", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Base: server.URL, Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	response := rl.forward("fixture-lane", "fixture-1", path)
	if response.Status != http.StatusServiceUnavailable || response.outcomeUnknown || !response.Read || !strings.Contains(string(response.Body), "temporarily unavailable") {
		t.Fatalf("read response changed: %+v", response)
	}
}

func TestServerErrorStopsCurrentOutboxDrain(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1) // The first mutation may already be applied.
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	root, lane := t.TempDir(), "fixture-lane"
	for _, dir := range []string{"outbox", "inflight"} {
		if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"001", "002"} {
		if err := writeAtomic(filepath.Join(root, lane, "outbox", id+".json"), spoolRequest{Method: "MaatMutate"}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	rl := &Relay{Spool: root, Base: server.URL, Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if remaining := rl.drainOutbox(context.Background(), lane); remaining != 2 || calls.Load() != 1 {
		t.Fatalf("drain continued after unknown result: remaining=%d calls=%d", remaining, calls.Load())
	}
	if _, err := os.Stat(filepath.Join(root, lane, "outbox", "002.json")); err != nil {
		t.Fatalf("later request not retained: %v", err)
	}
}

func TestMutationRedirectRetainsUnknownAndDoesNotFollow(t *testing.T) {
	for _, status := range []int{http.StatusMultipleChoices, http.StatusFound, http.StatusSeeOther, http.StatusNotModified, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("status-%d-held-%t", status, held), func(t *testing.T) {
				var applied, targetCalls atomic.Int32
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetCalls.Add(1) }))
				defer target.Close()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					applied.Add(1)
					w.Header().Set("Location", target.URL)
					w.WriteHeader(status)
				}))
				defer server.Close()
				root, lane, id := t.TempDir(), "fixture-lane", "fixture-1"
				for _, dir := range []string{"req", "res", "inflight", "outbox"} {
					if err := os.MkdirAll(filepath.Join(root, lane, dir), 0700); err != nil {
						t.Fatal(err)
					}
				}
				dir := "req"
				if held {
					dir = "outbox"
				}
				path := filepath.Join(root, lane, dir, id+".json")
				if err := writeAtomic(path, spoolRequest{Method: "MaatMutate", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
					t.Fatal(err)
				}
				rl := &Relay{Spool: root, Base: server.URL, Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				if held {
					if got := rl.retryOutboxOne(context.Background(), lane, path); got != outboxUnknown {
						t.Errorf("held outcome=%v, want unknown", got)
					}
				} else {
					rl.handleOne(context.Background(), lane, path)
					raw, err := os.ReadFile(filepath.Join(root, lane, "res", id+".json"))
					if err != nil {
						t.Fatal(err)
					}
					var response spoolResponse
					if err := json.Unmarshal(raw, &response); err != nil || response.Status != http.StatusBadGateway || !strings.Contains(string(response.Body), "OUTCOME UNKNOWN") {
						t.Errorf("fresh outcome status=%d body=%s err=%v", response.Status, response.Body, err)
					}
				}
				if applied.Load() != 1 || targetCalls.Load() != 0 {
					t.Errorf("original calls=%d redirected calls=%d", applied.Load(), targetCalls.Load())
				}
				if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
					t.Errorf("missing unknown custody: %v", err)
				}
				if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unknown remained retryable: %v", err)
				}
			})
		}
	}
}

func TestPureReadRedirectIsNotMutationUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusSeeOther)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "request.json")
	if err := writeAtomic(path, spoolRequest{Method: "MaatRead", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Base: server.URL, Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	response := rl.forward("fixture-lane", "fixture-1", path)
	if response.Status != http.StatusSeeOther || response.outcomeUnknown || !response.Read {
		t.Fatalf("read redirect changed: %+v", response)
	}
}
