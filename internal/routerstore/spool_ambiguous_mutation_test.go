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
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// The service applies the fixture mutation before the transport reports an
// ambiguous error. The relay must not infer that the request was never sent.
func TestAmbiguousMutationIsNotForwardedTwice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		firstDial bool
	}{
		{"read-dns", &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}, false},
		{"write-dns", &net.OpError{Op: "write", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}, false},
		{"joined", errors.Join(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture")}, errors.New("outcome unknown")), false},
		{"safe-dial-then-read-dns", &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}, true},
	} {
		for _, held := range []bool{false, true} {
			name := "fresh"
			if held {
				name = "held"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				var applied atomic.Int32
				var attempts atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					applied.Add(1)
					_, _ = io.WriteString(w, `{"result":[true]}`)
				}))
				t.Cleanup(server.Close)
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
				transport := &http.Transport{Proxy: nil}
				t.Cleanup(transport.CloseIdleConnections)
				client := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					if attempts.Add(1) == 1 && tc.firstDial {
						return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture unavailable")}
					}
					resp, err := transport.RoundTrip(req)
					if err != nil {
						return nil, err
					}
					_ = resp.Body.Close()
					return nil, tc.err
				})}
				rl := &Relay{Spool: root, Base: server.URL, Client: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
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
				}
				if got := applied.Load(); got != 1 {
					t.Errorf("service applied mutation %d times, want 1", got)
				}
				wantAttempts := int32(1)
				if tc.firstDial {
					wantAttempts = 2
				}
				if got := attempts.Load(); got != wantAttempts {
					t.Errorf("forward attempts %d, want %d", got, wantAttempts)
				}
				if _, err := os.Stat(filepath.Join(root, lane, "failed", id+".json")); err != nil {
					t.Errorf("unknown mutation not retained in failed custody: %v", err)
				}
				if _, err := os.Stat(filepath.Join(root, lane, "outbox", id+".json")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unknown mutation still retryable in outbox: %v", err)
				}
			})
		}
	}
}

// A pure read changes nothing, so it keeps the re-dial even for a nested cause.
func TestAmbiguousPureReadIsStillRetried(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"result":[null]}`)
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "read-1.json")
	if err := writeAtomic(path, spoolRequest{Method: "Get", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	rl := &Relay{Base: server.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, &net.OpError{Op: "read", Net: "tcp", Err: &net.DNSError{Err: "fixture", Name: "fixture.invalid"}}
			}
			return http.DefaultTransport.RoundTrip(req)
		})}}
	if got := rl.forward("fixture-lane", "read-1", path); got.Status != http.StatusOK || attempts.Load() != 2 {
		t.Fatalf("status=%d attempts=%d body=%s", got.Status, attempts.Load(), got.Body)
	}
}

// A write that certainly never left is re-dialed once and then held, as before.
func TestPreSendFailureStillHoldsAWrite(t *testing.T) {
	for name, fail := range map[string]error{
		"refused":   &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		"dns-alone": &net.DNSError{Err: "fixture", Name: "fixture.invalid"},
		"handshake": realHandshakeLeaf(t),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "write-1.json")
			if err := writeAtomic(path, spoolRequest{Method: "MaatMutate", Body: []byte(`{"args":[]}`)}, 0600); err != nil {
				t.Fatal(err)
			}
			var attempts atomic.Int32
			rl := &Relay{Base: "http://svc.invalid", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					attempts.Add(1)
					return nil, fail
				})}}
			if got := rl.forward("fixture-lane", "write-1", path); got.Status != statusHoldForRetry || attempts.Load() != 2 {
				t.Fatalf("status=%d attempts=%d body=%s", got.Status, attempts.Load(), got.Body)
			}
		})
	}
}
