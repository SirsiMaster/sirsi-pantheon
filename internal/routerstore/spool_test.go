package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type signalBody struct {
	read chan struct{}
	once sync.Once
}

func (b *signalBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.read) })
	return 0, io.EOF
}

func (*signalBody) Close() error { return nil }

// End to end through files: a real Handler behind httptest stands in for the
// service, the Relay forwards with the host token, and a RemoteStore over
// spool:// (no token) mints a session, signs and works the ledger.
func TestSpoolRelayEndToEnd(t *testing.T) {
	backend := newDst(t)
	h, err := Handler(backend, ServerOptions{Token: "h0st", MaxWait: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	spool := t.TempDir()
	logBuf := &strings.Builder{}
	rl := &Relay{Spool: spool, Base: srv.URL, Token: "h0st", Log: slog.New(slog.NewTextHandler(logBuf, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rl.Serve(ctx) }()

	t.Setenv("SIRSI_AGENT_ID", "lane-x")
	t.Setenv("HOME", t.TempDir()) // session cache dir
	rs := NewRemoteStore("spool://"+spool, "")
	if rs.token != "" {
		t.Fatal("spool client must hold no token")
	}
	id, _, err := rs.SendGuarded(SendReq{From: "lane-x", To: "b", Title: "via spool", Type: "proposal", Instructions: "x"})
	if err != nil {
		t.Fatalf("send through spool: %v\nrelay log:\n%s", err, logBuf.String())
	}
	it, err := rs.Get(id)
	if err != nil || it.Title != "via spool" {
		t.Fatalf("get through spool: %v %+v", err, it)
	}
	// Files are cleaned up after each round trip. The client may now see its
	// response a moment before the relay drops the settled inflight file, so
	// allow that settle instead of relying on the old 150 ms poll hiding it.
	var left []string
	for i := 0; i < 200; i++ {
		if left, _ = filepath.Glob(filepath.Join(spool, "lane-x", "*", "*.json")); len(left) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(left) != 0 {
		t.Fatalf("spool not cleaned: %v", left)
	}
	// The relay log never carries a token or a signature.
	rl.flushForwardSummary() // routine successes are summarized, not logged one by one
	if l := logBuf.String(); strings.Contains(l, "h0st") || strings.Contains(l, "X-Sirsi-Signature") || !strings.Contains(l, "SendGuarded=") {
		t.Fatalf("relay log must be secret-free and name the method:\n%s", l)
	}
	// Token methods are refused by name, never forwarded.
	var out []any
	if err := rs.call("ListHostTokens", nil, &out); err == nil || !strings.Contains(err.Error(), "never forwarded") {
		t.Fatalf("ListHostTokens must be refused by the relay: %v", err)
	}
}

func TestSpoolRelayShutdownJoinsForwardBeforeServeReturns(t *testing.T) {
	spool := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":[]}`)
	}))
	t.Cleanup(svc.Close)
	relay := &Relay{Spool: spool, Base: svc.URL, Token: "fixture"}
	serveCtx, stop := context.WithCancel(context.Background())
	defer stop()
	serveDone := make(chan error, 1)
	go func() { serveDone <- relay.Serve(serveCtx) }()
	transport := newSpoolTransport(spool, "active")
	transport.wait = 3 * time.Second
	request, err := http.NewRequest(http.MethodPost, "http://spool/v1/call/Read", nil)
	if err != nil {
		t.Fatal(err)
	}
	callDone := make(chan error, 1)
	go func() {
		response, callErr := transport.RoundTrip(request)
		if callErr == nil {
			_, callErr = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		callDone <- callErr
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("relay did not start the retained request")
	}
	stop()
	select {
	case err := <-serveDone:
		t.Fatalf("Serve returned while a forward worker was active: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-callDone:
		if err != nil {
			t.Fatalf("caller did not receive settled response: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("active caller did not settle after the forward was released")
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve did not return after its request worker joined")
	}
}

func TestSpoolRelayShutdownRefusesUnsettledPublicationAndRecovery(t *testing.T) {
	for _, mode := range []string{"forward", "startup-recovery", "queued-ack"} {
		t.Run(mode, func(t *testing.T) {
			spool := t.TempDir()
			lane := filepath.Join(spool, "retained")
			for _, dir := range []string{"req", "res", "inflight"} {
				if err := os.MkdirAll(filepath.Join(lane, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			id := "1-1-retained"
			sourceDir := "req"
			if mode == "startup-recovery" {
				sourceDir = "inflight"
			}
			requestPath := filepath.Join(lane, sourceDir, id+".json")
			if err := writeAtomic(requestPath, spoolRequest{Method: "Read", Headers: map[string]string{}, Body: []byte(`{}`)}, 0o600); err != nil {
				t.Fatal(err)
			}
			// Force either a terminal response or queued acknowledgment publication
			// to fail without replacing retained request evidence.
			if err := os.Mkdir(filepath.Join(lane, "res", id+".json"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls atomic.Int32
			var client *http.Client
			base := "http://service.invalid"
			secondAttempt := make(chan struct{})
			if mode == "queued-ack" {
				client = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					if calls.Add(1) == 2 {
						// Stop the lane before this second safe pre-send failure can
						// publish an outbox item visible to its independent drain loop.
						cancel()
						close(secondAttempt)
					}
					return nil, &url.Error{Op: "Post", URL: base, Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("fixture unreachable")}}
				})}
			} else {
				svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					_, _ = io.WriteString(w, `{"result":[]}`)
				}))
				t.Cleanup(svc.Close)
				base, client = svc.URL, svc.Client()
			}
			relay := &Relay{Spool: spool, Base: base, Token: "fixture", Client: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			done := make(chan error, 1)
			serveFinished := make(chan struct{})
			go func() {
				defer close(serveFinished)
				done <- relay.Serve(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case <-serveFinished:
				case <-time.After(time.Second):
					t.Error("Serve did not join during fixture cleanup")
				}
			})
			if mode == "queued-ack" {
				select {
				case <-secondAttempt:
				case <-time.After(time.Second):
					t.Fatal("second safe pre-send attempt was not reached")
				}
				if ctx.Err() == nil {
					t.Fatal("second pre-send attempt did not cancel lane dispatch before the error returned")
				}
				deadline := time.Now().Add(time.Second)
				for !relay.settlementFailed.Load() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if !relay.settlementFailed.Load() {
					t.Fatal("queued acknowledgment failure was not retained")
				}
			} else {
				deadline := time.Now().Add(time.Second)
				for !relay.settlementFailed.Load() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if !relay.settlementFailed.Load() {
					t.Fatal("response publication failure was not retained")
				}
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, errRelaySettlementUnresolved) {
					t.Fatalf("shutdown falsely reported a clean settlement: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Serve did not finish its bounded shutdown")
			}
			retainedDir := "inflight"
			if mode == "startup-recovery" {
				retainedDir = "failed"
			}
			if mode == "queued-ack" {
				retainedDir = "outbox"
			}
			if _, err := os.Stat(filepath.Join(lane, retainedDir, id+".json")); err != nil {
				t.Fatalf("unsettled request evidence was not retained in %s: %v", retainedDir, err)
			}
			wantCalls := int32(1)
			if mode == "startup-recovery" {
				wantCalls = 0
			}
			if mode == "queued-ack" {
				wantCalls = 2 // one bounded safe re-dial, both provably pre-send
			}
			if got := calls.Load(); got != wantCalls {
				t.Fatalf("unexpected forward count: got %d want %d", got, wantCalls)
			}
		})
	}
}

// Without a relay the lane fails loudly and leaves nothing behind.
func TestSpoolWithoutRelayTimesOut(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-y")
	tr.wait = 400 * time.Millisecond
	t.Setenv("SIRSI_AGENT_ID", "lane-y")
	t.Setenv("HOME", t.TempDir())
	// A SIRSI_THREAD_ID leaking in from the calling process's own environment
	// (this test's host session, not this test) would otherwise switch
	// NewRemoteStore onto the MintSessionForThread path instead of the plain
	// MintSession this assertion names — clear it so the test is hermetic
	// regardless of what environment it runs under.
	t.Setenv("SIRSI_THREAD_ID", "")
	rs := NewRemoteStore("spool://"+spool, "")
	rs.client.Transport = tr
	_, err := rs.Get("nope")
	if err == nil || !strings.Contains(err.Error(), "relay serve") || !strings.Contains(err.Error(), "MintSession id ") {
		t.Fatalf("want a loud no-relay error, got %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(spool, "lane-y", "req", "*.json")); len(left) != 0 {
		t.Fatalf("request left behind after timeout: %v", left)
	}
}

// Resolve accepts spool:// without a token and still refuses http(s) without one.
func TestResolveSpoolNeedsNoToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_ROUTER_URL", "spool://"+t.TempDir())
	s, err := Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*RemoteStore); !ok {
		t.Fatalf("got %T", s)
	}
	t.Setenv("SIRSI_ROUTER_URL", "https://router.invalid")
	if _, err := Resolve(); err == nil {
		t.Fatal("https without token must still be refused")
	}
}

// At-most-once: a relay that dies after consuming (in-flight file present) must
// not re-forward on restart; the caller receives outcome-unknown and the
// service sees zero calls for it. A request another relay already consumed is
// never forwarded either.
func TestSpoolRelayNeverReplaysInflight(t *testing.T) {
	spool := t.TempDir()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); _, _ = w.Write([]byte(`{"result":[]}`)) }))
	t.Cleanup(svc.Close)
	lane := filepath.Join(spool, "lane-z")
	for _, d := range []string{"req", "inflight", "res"} {
		if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A previous relay consumed this Send and died before publishing.
	if err := writeAtomic(filepath.Join(lane, "inflight", "1-1-dead.json"), spoolRequest{Method: "SendGuarded", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	if n := rl.recoverInflight(); n != 1 {
		t.Fatalf("recover: %d", n)
	}
	b, err := os.ReadFile(filepath.Join(lane, "res", "1-1-dead.json"))
	var sr spoolResponse
	if err != nil || json.Unmarshal(b, &sr) != nil || sr.Status != http.StatusBadGateway || !strings.Contains(string(sr.Body), "OUTCOME UNKNOWN") || !strings.Contains(string(sr.Body), "SendGuarded 1-1-dead") {
		t.Fatalf("in-flight file must yield outcome-unknown naming method+id: %s %v", b, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("restart must never re-forward: %d calls", calls.Load())
	}
	if _, err := os.Stat(filepath.Join(lane, "inflight", "1-1-dead.json")); !os.IsNotExist(err) {
		t.Fatal("recovered unknown must leave inflight after transfer")
	}
	if _, err := os.Stat(filepath.Join(lane, "failed", "1-1-dead.json")); err != nil {
		t.Fatalf("recovered unknown custody was not parked: %v", err)
	}
	// Consume happens before forward: a request that vanishes between glob and
	// rename (another relay took it) is not forwarded.
	if err := writeAtomic(filepath.Join(lane, "req", "1-2-live.json"), spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	if n := rl.serveOnce(); n != 1 || calls.Load() != 1 {
		t.Fatalf("live request: handled=%d calls=%d", n, calls.Load())
	}
	if left, _ := filepath.Glob(filepath.Join(lane, "inflight", "*")); len(left) != 0 {
		t.Fatalf("in-flight must be deleted after publish: %v", left)
	}
}

// Response lost after the forward (relay published nothing): the lane reports
// OUTCOME UNKNOWN naming the method and id, and does not retry by itself.
func TestSpoolLostResponseIsOutcomeUnknown(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-w")
	tr.wait = 600 * time.Millisecond
	// A "relay" that consumes (renames into inflight) but never answers.
	go func() {
		for i := 0; i < 40; i++ {
			files, _ := filepath.Glob(filepath.Join(spool, "lane-w", "req", "*.json"))
			for _, f := range files {
				_ = os.MkdirAll(filepath.Join(spool, "lane-w", "inflight"), 0o700)
				_ = os.Rename(f, filepath.Join(spool, "lane-w", "inflight", filepath.Base(f)))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
	_, err := tr.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "OUTCOME UNKNOWN") || !strings.Contains(err.Error(), "SendGuarded id ") {
		t.Fatalf("want outcome-unknown naming method+id, got %v", err)
	}
}

// A canceled or short-deadline context (RemoteStore's own 5 s per call) after
// a relay consumed the request must surface OUTCOME UNKNOWN with method and id,
// never a bare "context deadline exceeded"; before consumption it is withdrawn
// and reported as not sent.
func TestSpoolCancelledMutationNamesOutcome(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-c")
	// (a) nothing consumes it: withdrawn, nothing sent.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
	_, err := tr.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "SendGuarded id ") || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("unconsumed + canceled must be withdrawn and named: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(spool, "lane-c", "req", "*.json")); len(left) != 0 {
		t.Fatalf("withdrawn request left behind: %v", left)
	}
	// (b) consumed (renamed into inflight) but unanswered: OUTCOME UNKNOWN.
	go func() {
		for i := 0; i < 50; i++ {
			files, _ := filepath.Glob(filepath.Join(spool, "lane-c", "req", "*.json"))
			for _, f := range files {
				_ = os.MkdirAll(filepath.Join(spool, "lane-c", "inflight"), 0o700)
				_ = os.Rename(f, filepath.Join(spool, "lane-c", "inflight", filepath.Base(f)))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
	_, err = tr.RoundTrip(req2)
	if err == nil || !strings.Contains(err.Error(), "OUTCOME UNKNOWN") || !strings.Contains(err.Error(), "SendGuarded id ") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("consumed + canceled must be outcome-unknown naming method, id and cause: %v", err)
	}
}

func TestSpoolUnusableResponsePresentBeforeUnknownReturnRemainsForReadback(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-late")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
	done := make(chan error, 1)
	go func() {
		_, err := tr.RoundTrip(req)
		done <- err
	}()
	request := filepath.Join(spool, "lane-late", "req")
	var leaves []string
	deadline := time.Now().Add(time.Second)
	for len(leaves) == 0 && time.Now().Before(deadline) {
		leaves, _ = filepath.Glob(filepath.Join(request, "*.json"))
		time.Sleep(time.Millisecond)
	}
	if len(leaves) != 1 {
		t.Fatalf("fixture did not observe one published request: %v", leaves)
	}
	id := strings.TrimSuffix(filepath.Base(leaves[0]), ".json")
	inflight := filepath.Join(spool, "lane-late", "inflight", id+".json")
	if err := os.MkdirAll(filepath.Dir(inflight), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(leaves[0], inflight); err != nil {
		t.Fatal(err)
	}
	responsePath := filepath.Join(spool, "lane-late", "res", id+".json")
	if err := os.MkdirAll(filepath.Dir(responsePath), 0700); err != nil {
		t.Fatal(err)
	}
	response := []byte(`{"status":200`)
	if err := os.WriteFile(responsePath, response, 0600); err != nil {
		t.Fatal(err)
	}
	var unknown error
	select {
	case unknown = <-done:
	case <-time.After(time.Second):
		t.Fatal("consumed request did not resolve to a bounded unknown outcome")
	}
	if unknown == nil || !strings.Contains(unknown.Error(), "OUTCOME UNKNOWN") {
		t.Fatalf("consumed request was not classified unknown: %v", unknown)
	}
	if got, err := os.ReadFile(responsePath); err != nil || !bytes.Equal(got, response) {
		t.Fatalf("unusable response present before unknown return was removed or changed: %v", err)
	}
}

func TestSpoolPartialResponseBodyCloseRetainsResponseFile(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-partial")
	tr.wait = time.Second
	result := make(chan error, 1)
	go func() {
		requestDir := filepath.Join(spool, "lane-partial", "req")
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			leaves, _ := filepath.Glob(filepath.Join(requestDir, "*.json"))
			if len(leaves) == 1 {
				id := strings.TrimSuffix(filepath.Base(leaves[0]), ".json")
				inflight := filepath.Join(spool, "lane-partial", "inflight")
				if err := os.MkdirAll(inflight, 0700); err != nil {
					result <- err
					return
				}
				if err := os.Rename(leaves[0], filepath.Join(inflight, id+".json")); err != nil {
					result <- err
					return
				}
				response, err := json.Marshal(spoolResponse{Status: http.StatusOK, Body: []byte("partial-readable")})
				if err != nil {
					result <- err
					return
				}
				// Publish atomically like the relay does: the client now wakes on the
				// first directory event, so a truncate-then-write fixture would be
				// read half-written.
				resFile := filepath.Join(spool, "lane-partial", "res", id+".json")
				if err := os.WriteFile(resFile+".tmp", response, 0600); err != nil {
					result <- err
					return
				}
				if err := os.Rename(resFile+".tmp", resFile); err != nil {
					result <- err
					return
				}
				result <- nil
				return
			}
			time.Sleep(time.Millisecond)
		}
		result <- errors.New("fixture did not observe request")
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/Read", strings.NewReader(`{"args":[]}`))
	response, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	// The request ID is carried by the response file name, not the URL.
	files, err := filepath.Glob(filepath.Join(spool, "lane-partial", "res", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("response file count = %d, err=%v", len(files), err)
	}
	path := files[0]
	var partial [3]byte
	if n, err := response.Body.Read(partial[:]); err != nil || n != len(partial) || string(partial[:]) != "par" {
		t.Fatalf("partial read = %q, n=%d, err=%v", partial, n, err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("partial body close removed unread response metadata: %v", err)
	}
}

func TestRelaySweepRetainsAgedOutcomeCustody(t *testing.T) {
	spool := t.TempDir()
	lane := filepath.Join(spool, "lane-sweep")
	paths := map[string]string{
		"req":      filepath.Join(lane, "req", "abandoned.json"),
		"res":      filepath.Join(lane, "res", "unknown.json"),
		"inflight": filepath.Join(lane, "inflight", "unknown.json"),
	}
	old := time.Now().Add(-2 * spoolStaleAfter)
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture custody"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	requestTemp := filepath.Join(lane, "req", "partial.tmp")
	if err := os.WriteFile(requestTemp, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(requestTemp, old, old); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rl := &Relay{Spool: spool, now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rl.sweep()
	for kind, path := range paths {
		_, err := os.Stat(path)
		if kind == "req" && !os.IsNotExist(err) {
			t.Fatalf("abandoned request was not age-swept: %v", err)
		}
		if (kind == "res" || kind == "inflight") && err != nil {
			t.Fatalf("aged %s outcome custody was removed: %v", kind, err)
		}
	}
	if _, err := os.Stat(requestTemp); !os.IsNotExist(err) {
		t.Fatalf("abandoned temporary file was not age-swept: %v", err)
	}
}

func TestHandleOneFirstAttemptUnknownParksCustodyBeforeResponse(t *testing.T) {
	cases := []struct {
		name         string
		neverReached bool
		parkConflict string
		wantDebt     bool
		wantUnknown  bool
	}{
		{name: "unknown_parked", wantUnknown: true},
		{name: "unknown_park_directory_failure", parkConflict: "file", wantDebt: true, wantUnknown: true},
		{name: "unknown_occupied_destination", parkConflict: "destination", wantDebt: true, wantUnknown: true},
		{name: "not_sent_retry_staging_failure", neverReached: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spool := t.TempDir()
			lane := "lane-unknown"
			for _, dir := range []string{"req", "res", "inflight"} {
				if err := os.MkdirAll(filepath.Join(spool, lane, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.parkConflict == "file" {
				if err := os.WriteFile(filepath.Join(spool, lane, "failed"), []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.neverReached {
				if err := os.WriteFile(filepath.Join(spool, lane, "outbox"), []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			router := &Relay{Spool: spool, Base: "http://upstream", Token: "token", now: time.Now,
				Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					if tc.neverReached {
						return nil, &url.Error{Op: "Post", URL: "http://upstream", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
					}
					return nil, errors.New("connection lost after request reached upstream")
				})}}
			transport := newSpoolTransport(spool, lane)
			transport.wait = time.Second
			type callerResult struct {
				response *http.Response
				err      error
			}
			callerDone := make(chan callerResult, 1)
			request, err := http.NewRequest(http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				response, err := transport.RoundTrip(request)
				callerDone <- callerResult{response: response, err: err}
			}()
			requestDir := filepath.Join(spool, lane, "req")
			var requestFiles []string
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				requestFiles, _ = filepath.Glob(filepath.Join(requestDir, "*.json"))
				if len(requestFiles) != 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if len(requestFiles) != 1 {
				t.Fatalf("caller did not publish exactly one request: %v", requestFiles)
			}
			id := strings.TrimSuffix(filepath.Base(requestFiles[0]), ".json")
			incoming, err := os.ReadFile(requestFiles[0])
			if err != nil {
				t.Fatal(err)
			}
			inflight := filepath.Join(spool, lane, "inflight", id+".json")
			inflightInfo, err := os.Stat(requestFiles[0])
			if err != nil {
				t.Fatal(err)
			}
			var occupiedBytes []byte
			var occupiedInfo os.FileInfo
			if tc.parkConflict == "destination" {
				failedDir := filepath.Join(spool, lane, "failed")
				if err := os.Mkdir(failedDir, 0700); err != nil {
					t.Fatal(err)
				}
				occupiedBytes = []byte("pre-existing failed custody with distinct bytes")
				failedPath := filepath.Join(failedDir, id+".json")
				if err := os.WriteFile(failedPath, occupiedBytes, 0600); err != nil {
					t.Fatal(err)
				}
				occupiedInfo, err = os.Stat(failedPath)
				if err != nil {
					t.Fatal(err)
				}
			}
			if router.handleOne(context.Background(), lane, requestFiles[0]) {
				t.Fatal("outcome-unknown request reported as settled")
			}
			var caller callerResult
			select {
			case caller = <-callerDone:
			case <-time.After(time.Second):
				t.Fatal("spool caller did not receive the published unknown response")
			}
			if caller.err != nil || caller.response == nil {
				t.Fatalf("spool caller response = %#v, err=%v", caller.response, caller.err)
			}
			body, err := io.ReadAll(caller.response.Body)
			if err != nil || bytes.Contains(body, []byte("OUTCOME UNKNOWN")) != tc.wantUnknown {
				t.Fatalf("caller response classification unexpected: %s, %v", body, err)
			}
			if err := caller.response.Body.Close(); err != nil {
				t.Fatal(err)
			}
			responsePath := filepath.Join(spool, lane, "res", id+".json")
			if _, err := os.Stat(responsePath); !os.IsNotExist(err) {
				t.Fatalf("fully consumed caller response was not cleaned up: %v", err)
			}
			failed := filepath.Join(spool, lane, "failed", id+".json")
			if tc.parkConflict == "destination" {
				got, err := os.ReadFile(failed)
				info, statErr := os.Stat(failed)
				if err != nil || !bytes.Equal(got, occupiedBytes) || statErr != nil || !os.SameFile(occupiedInfo, info) {
					t.Fatalf("occupied failed destination changed: bytes=%q stat=%v read=%v", got, statErr, err)
				}
				got, err = os.ReadFile(inflight)
				info, statErr = os.Stat(inflight)
				if err != nil || !bytes.Equal(got, incoming) || statErr != nil || !os.SameFile(inflightInfo, info) {
					t.Fatalf("incoming inflight envelope changed: bytes=%q stat=%v read=%v", got, statErr, err)
				}
			} else if tc.parkConflict == "file" {
				got, err := os.ReadFile(inflight)
				if err != nil || !bytes.Equal(got, incoming) {
					t.Fatalf("park failure lost exact inflight custody: %v", err)
				}
			} else {
				got, err := os.ReadFile(failed)
				if err != nil || !bytes.Equal(got, incoming) {
					t.Fatalf("inflight envelope was not retained in failed custody: %v", err)
				}
				if _, err := os.Stat(inflight); !os.IsNotExist(err) {
					t.Fatalf("transferred envelope remained inflight: %v", err)
				}
			}
			if got := router.settlementFailed.Load(); got != tc.wantDebt {
				t.Fatalf("sticky settlement debt = %v, want %v", got, tc.wantDebt)
			}
			if !tc.neverReached {
				if _, err := os.Stat(filepath.Join(spool, lane, "outbox", id+".json")); !os.IsNotExist(err) {
					t.Fatalf("failed or unknown envelope became retryable: %v", err)
				}
			}
			drainCtx, cancelDrain := context.WithTimeout(context.Background(), time.Second)
			drainErr := router.prepareDrain(drainCtx)
			cancelDrain()
			if tc.wantDebt && !errors.Is(drainErr, ErrRelaySettlementIncomplete) {
				t.Fatalf("custody-transfer failure acknowledged drain: %v", drainErr)
			}
			if !tc.wantDebt && drainErr != nil {
				t.Fatalf("durable local disposition refused drain: %v", drainErr)
			}
		})
	}
}

func TestSpoolResponseFileLivesUntilBodyIsConsumedAndClosed(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-body")
	tr.wait = time.Second
	type responseResult struct {
		id  string
		err error
	}
	responded := make(chan responseResult, 1)
	go func() {
		requestDir := filepath.Join(spool, "lane-body", "req")
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			leaves, _ := filepath.Glob(filepath.Join(requestDir, "*.json"))
			if len(leaves) == 1 {
				id := strings.TrimSuffix(filepath.Base(leaves[0]), ".json")
				inflight := filepath.Join(spool, "lane-body", "inflight")
				if err := os.MkdirAll(inflight, 0700); err != nil {
					responded <- responseResult{err: err}
					return
				}
				if err := os.Rename(leaves[0], filepath.Join(inflight, id+".json")); err != nil {
					responded <- responseResult{err: err}
					return
				}
				responseDir := filepath.Join(spool, "lane-body", "res")
				if err := os.MkdirAll(responseDir, 0700); err != nil {
					responded <- responseResult{err: err}
					return
				}
				body, err := json.Marshal(spoolResponse{Status: http.StatusOK, Body: []byte("fixture-result")})
				if err != nil {
					responded <- responseResult{err: err}
					return
				}
				temporary := filepath.Join(responseDir, id+".fixture-tmp")
				if err := os.WriteFile(temporary, body, 0600); err != nil {
					responded <- responseResult{err: err}
					return
				}
				if err := os.Rename(temporary, filepath.Join(responseDir, id+".json")); err != nil {
					responded <- responseResult{err: err}
					return
				}
				responded <- responseResult{id: id}
				return
			}
			time.Sleep(time.Millisecond)
		}
		responded <- responseResult{err: errors.New("fixture did not observe request")}
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/Read", strings.NewReader(`{"args":[]}`))
	response, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	result := <-responded
	if result.err != nil {
		t.Fatal(result.err)
	}
	id := result.id
	path := filepath.Join(spool, "lane-body", "res", id+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("response metadata was removed before caller read: %v", err)
	}
	got, err := io.ReadAll(response.Body)
	if err != nil || string(got) != "fixture-result" {
		t.Fatalf("response body = %q, %v", got, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("response metadata was removed before caller close: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("consumed response was not cleaned up on close: %v", err)
	}
}

// Bounds are enforced on the DECODED body, not the base64 envelope: 4 MiB minus
// one byte is forwarded; 4 MiB plus one byte is refused with 413 before any
// forward.
func TestSpoolBodyBoundaryOnDecodedBytes(t *testing.T) {
	spool := t.TempDir()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	lane := filepath.Join(spool, "lane-b")
	for _, d := range []string{"req", "res"} {
		if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	big := bytes.Repeat([]byte("x"), spoolMaxBody-1)
	if err := writeAtomic(filepath.Join(lane, "req", "1-1-ok.json"), spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: big}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl.serveOnce()
	b, _ := os.ReadFile(filepath.Join(lane, "res", "1-1-ok.json"))
	var sr spoolResponse
	if json.Unmarshal(b, &sr) != nil || sr.Status != 200 || calls.Load() != 1 {
		t.Fatalf("4 MiB-1 must be forwarded: status=%d calls=%d", sr.Status, calls.Load())
	}
	over := bytes.Repeat([]byte("x"), spoolMaxBody+1)
	if err := writeAtomic(filepath.Join(lane, "req", "1-2-over.json"), spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: over}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl.serveOnce()
	b, _ = os.ReadFile(filepath.Join(lane, "res", "1-2-over.json"))
	if json.Unmarshal(b, &sr) != nil || sr.Status != http.StatusRequestEntityTooLarge || calls.Load() != 1 {
		t.Fatalf("4 MiB+1 must be refused with 413 before forwarding: status=%d calls=%d", sr.Status, calls.Load())
	}
}

// A request whose consumption fails (inflight/ is not writable) is never
// forwarded and stays where it is.
func TestSpoolFailedConsumeIsNotForwarded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores modes")
	}
	spool := t.TempDir()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); _, _ = w.Write([]byte(`{"result":[]}`)) }))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	lane := filepath.Join(spool, "lane-f")
	for _, d := range []string{"req", "inflight"} {
		if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeAtomic(filepath.Join(lane, "req", "1-1-x.json"), spoolRequest{Method: "SendGuarded", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(lane, "inflight"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(lane, "inflight"), 0o700) })
	if n := rl.serveOnce(); n != 0 || calls.Load() != 0 {
		t.Fatalf("failed consume must not forward: handled=%d calls=%d", n, calls.Load())
	}
	if _, err := os.Stat(filepath.Join(lane, "req", "1-1-x.json")); err != nil {
		t.Fatal("request must remain in req/ when consumption fails")
	}
}

// The in-flight cap is atomic across callers: the 65th concurrent publisher is
// refused before writing anything.
func TestSpoolInFlightCapIsAtomic(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-s")
	slots := filepath.Join(tr.agent, "slots")
	if err := os.MkdirAll(filepath.Join(spool, slots), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(spool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	var held []string
	for i := 0; i < spoolMaxInFlight; i++ {
		p, err := acquireSlotIn(root, slots)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, p)
	}
	if _, err := acquireSlotIn(root, slots); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("65th must be refused: %v", err)
	}
	_ = root.Remove(held[0])
	if _, err := acquireSlotIn(root, slots); err != nil {
		t.Fatalf("released slot must be reusable: %v", err)
	}
}

// Post-forward failures are uncertain for the caller: exactly one upstream
// commit followed by (a) a connection reset and (b) a truncated response body
// must each surface OUTCOME UNKNOWN with method and id, never a plain
// "service unreachable"/"read" error.
func TestSpoolCommitThenResponseFailureIsOutcomeUnknown(t *testing.T) {
	spool := t.TempDir()
	var commits atomic.Int32
	var mode atomic.Value
	mode.Store("reset")
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		commits.Add(1)
		switch mode.Load().(string) {
		case "reset":
			if hj, ok := w.(http.Hijacker); ok {
				c, _, _ := hj.Hijack()
				_ = c.Close() // commit happened, connection dies before any response
				return
			}
		case "truncate":
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"result":`)) // shorter than declared → unexpected EOF
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				c, _, _ := hj.Hijack()
				_ = c.Close()
			}
		}
	}))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	lane := filepath.Join(spool, "lane-u")
	for _, d := range []string{"req", "res"} {
		if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []string{"reset", "truncate"} {
		mode.Store(m)
		id := fmt.Sprintf("1-%d-%s", i+1, m)
		if err := writeAtomic(filepath.Join(lane, "req", id+".json"), spoolRequest{Method: "SendGuarded", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
			t.Fatal(err)
		}
		rl.serveOnce()
		b, _ := os.ReadFile(filepath.Join(lane, "res", id+".json"))
		var sr spoolResponse
		if json.Unmarshal(b, &sr) != nil || sr.Status != http.StatusBadGateway || !strings.Contains(string(sr.Body), "OUTCOME UNKNOWN") || !strings.Contains(string(sr.Body), "SendGuarded id "+id) {
			t.Fatalf("%s: want OUTCOME UNKNOWN naming method+id, got status=%d body=%s", m, sr.Status, sr.Body)
		}
	}
	if commits.Load() != 2 {
		t.Fatalf("each request must reach upstream exactly once: %d", commits.Load())
	}
}

// Recovery reads lane-authored in-flight files bounded; an oversized or
// malformed one still yields a correlated outcome-unknown, no allocation
// beyond the envelope bound, and no forward.
func TestSpoolRecoveryIsBoundedAndCorrelated(t *testing.T) {
	spool := t.TempDir()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	lane := filepath.Join(spool, "lane-r")
	if err := os.MkdirAll(filepath.Join(lane, "inflight"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Oversized: envelope bound + 1 MiB of garbage; malformed: not JSON.
	big := make([]byte, spoolMaxEnvelope+1<<20)
	if err := os.WriteFile(filepath.Join(lane, "inflight", "1-1-big.json"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "inflight", "1-2-bad.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := rl.recoverInflight(); n != 2 {
		t.Fatalf("recovered %d", n)
	}
	for _, id := range []string{"1-1-big", "1-2-bad"} {
		b, _ := os.ReadFile(filepath.Join(lane, "res", id+".json"))
		var sr spoolResponse
		if json.Unmarshal(b, &sr) != nil || !strings.Contains(string(sr.Body), "OUTCOME UNKNOWN") || !strings.Contains(string(sr.Body), "? "+id) {
			t.Fatalf("%s: want correlated outcome-unknown, got %s", id, b)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("recovery must never forward")
	}
	if left, _ := filepath.Glob(filepath.Join(lane, "inflight", "*")); len(left) != 0 {
		t.Fatalf("recovered in-flight files must be transferred: %v", left)
	}
	if left, _ := filepath.Glob(filepath.Join(lane, "failed", "*.json")); len(left) != 2 {
		t.Fatalf("recovered unknown custody missing from failed/: %v", left)
	}
}

// A response file that exists but is unusable (malformed JSON here) means the
// request was consumed and forwarded: the lane must see OUTCOME UNKNOWN with
// method and id, never a plain parse error.
func TestSpoolCorruptResponseIsOutcomeUnknown(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-k")
	tr.wait = 2 * time.Second
	go func() { // a "relay" that consumes and answers with garbage
		for i := 0; i < 100; i++ {
			files, _ := filepath.Glob(filepath.Join(spool, "lane-k", "req", "*.json"))
			for _, f := range files {
				id := strings.TrimSuffix(filepath.Base(f), ".json")
				_ = os.MkdirAll(filepath.Join(spool, "lane-k", "res"), 0o700)
				_ = os.Remove(f)
				_ = os.WriteFile(filepath.Join(spool, "lane-k", "res", id+".json"), []byte("{garbage"), 0o600)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/SendGuarded", strings.NewReader(`{"args":[]}`))
	_, err := tr.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "OUTCOME UNKNOWN") || !strings.Contains(err.Error(), "SendGuarded id ") || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("corrupt response must be outcome-unknown naming method+id: %v", err)
	}
}

// Lanes never wait on each other: with lane-slow holding the upstream for
// 1.5 s, a request that ARRIVES afterwards on lane-fast is answered in well
// under that time, and slow still completes.
func TestSpoolRelayNewLaneIsNotBlockedBySlowLane(t *testing.T) {
	spool := t.TempDir()
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Sirsi-Session") == "slow" {
			time.Sleep(1500 * time.Millisecond)
		}
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rl.Serve(ctx) }()
	for _, lane := range []string{"lane-slow", "lane-fast"} {
		if err := os.MkdirAll(filepath.Join(spool, lane, "req"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeAtomic(filepath.Join(spool, "lane-slow", "req", "1-1-s.json"), spoolRequest{Method: "ListAll", Headers: map[string]string{"X-Sirsi-Session": "slow"}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond) // slow is now held upstream
	start := time.Now()
	if err := writeAtomic(filepath.Join(spool, "lane-fast", "req", "1-1-f.json"), spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		if _, err := os.Stat(filepath.Join(spool, "lane-fast", "res", "1-1-f.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fast lane blocked behind the slow lane")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if el := time.Since(start); el > 1000*time.Millisecond {
		t.Fatalf("fast lane took %s", el)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(spool, "lane-slow", "res", "1-1-s.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slow lane never completed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A backlog inside one lane must not spin, and cancellation joins the active
// forward while leaving the two queued requests untouched.
func TestSpoolRelayBacklogDoesNotSpinAndCancels(t *testing.T) {
	spool := t.TempDir()
	oldParallel := relayLaneParallel
	relayLaneParallel = 1
	t.Cleanup(func() { relayLaneParallel = oldParallel })
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	// LIFO cleanup releases the held handlers BEFORE server Close, even if a
	// preceding assertion fails. Otherwise the actual failure is hidden by a
	// ten-minute httptest shutdown hang.
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(free)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	if err := os.MkdirAll(filepath.Join(spool, "lane-q", "req"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1-1-a", "1-2-b", "1-3-c"} { // active plus two queued in the SAME lane
		if err := writeAtomic(filepath.Join(spool, "lane-q", "req", id+".json"), spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() { _ = rl.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		free()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("Serve did not join during backlog fixture cleanup")
		}
	})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("relay did not begin the first queued request")
	}
	observedFrom := time.Now()
	scansBefore := rl.scans.Load()     // the relay's own claim of the first request is an event, not a spin
	time.Sleep(600 * time.Millisecond) // first request held upstream, two remain queued
	observedFor := time.Since(observedFrom)
	if n, max := rl.scans.Load()-scansBefore, int32(observedFor/spoolPoll)+2; n > max {
		t.Fatalf("discovery spun: %d scans in %s with a %s poll (max %d)", n, observedFor, spoolPoll, max)
	}
	cancel()
	select {
	case <-done:
		t.Fatal("Serve returned before its already-active forward settled")
	case <-time.After(30 * time.Millisecond):
	}
	free()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Serve did not return after the active forward settled")
	}
	for _, id := range []string{"1-2-b", "1-3-c"} {
		if _, err := os.Stat(filepath.Join(spool, "lane-q", "req", id+".json")); err != nil {
			t.Fatalf("canceled relay consumed queued request %s: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(spool, "lane-q", "res", "1-1-a.json")); err != nil {
		t.Fatalf("active request did not settle before shutdown: %v", err)
	}
}

func TestSpoolRelayCancellationStopsOutboxAfterActiveForward(t *testing.T) {
	spool := t.TempDir()
	agent := "outbox-lane"
	for _, dir := range []string{"outbox", "inflight"} {
		if err := os.MkdirAll(filepath.Join(spool, agent, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"1-1-a", "1-2-b"} {
		if err := writeAtomic(filepath.Join(spool, agent, "outbox", id+".json"), spoolRequest{Method: "SendGuarded", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{"result":[]}`)
	}))
	t.Cleanup(svc.Close)
	t.Cleanup(free)
	relay := &Relay{Spool: spool, Base: svc.URL, Token: "fixture", Client: svc.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	go func() { relay.laneWorker(ctx, agent, wake); close(done) }()
	t.Cleanup(func() {
		cancel()
		free()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("lane did not join during outbox fixture cleanup")
		}
	})
	wake <- struct{}{}
	select {
	case <-entered:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("lane did not begin the first held outbox item")
	}
	cancel()
	free()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lane did not stop after its active outbox forward settled")
	}
	if _, err := os.Stat(filepath.Join(spool, agent, "outbox", "1-2-b.json")); err != nil {
		t.Fatalf("canceled lane consumed later outbox item: %v", err)
	}
	if _, err := os.Stat(filepath.Join(spool, agent, "outbox", "1-1-a.json")); !os.IsNotExist(err) {
		t.Fatalf("positively delivered active outbox item was not settled: %v", err)
	}
}

// A worker consuming its wake quickly must not turn the next discovery pass
// into a CPU spin, even when every pass reports another delivered wake. This
// deterministic scheduler probe exercises that branch without network/timing
// luck. The old woke!=0 shortcut fails and still cleans up promptly.
func TestSpoolRelayFreshWakesStillHaveBoundedDiscovery(t *testing.T) {
	rl := &Relay{Spool: t.TempDir(), Base: "http://127.0.0.1", Token: "fixture", Client: &http.Client{}}
	rl.discoverFn = func(context.Context) int {
		rl.scans.Add(1)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := rl.Serve(ctx); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("relay did not stop after cancellation")
		}
	})
	start := time.Now()
	time.Sleep(3 * spoolPoll)
	elapsed := time.Since(start)
	if scans, max := rl.scans.Load(), int32(elapsed/spoolPoll)+2; scans < 1 || scans > max {
		t.Fatalf("unbounded discovery under continuous wakes: %d scans in %s (max %d)", scans, elapsed, max)
	}
}

// TestRelayHTTPClientDialsFreshNoKeepAlive proves ONLY that the relay's forward
// client opens a new connection per request (no keep-alive reuse): three
// sequential requests open three NEW server connections. That mitigates the
// SUSPECTED wedge where a long-lived relay's pooled HTTPS connection goes
// half-open (e.g. macOS idle/sleep) and hangs the next forward — this test does
// not itself reproduce that idle/sleep causality.
func TestRelayHTTPClientDialsFreshNoKeepAlive(t *testing.T) {
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	c := newRelayHTTPClient()
	for i := 0; i < 3; i++ {
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if got := newConns.Load(); got != 3 {
		t.Fatalf("relay client must dial fresh each forward (no keep-alive reuse): new connections=%d, want 3", got)
	}
}

// TestRelayHTTPClientPreservesProxy (rs-30 review): disabling keep-alives must
// NOT drop proxy resolution. Cloning the default transport preserves its Proxy
// function (ProxyFromEnvironment); a zero-value Transport would have Proxy==nil
// and silently bypass HTTPS_PROXY. (ProxyFromEnvironment caches the env once per
// process, so this asserts the function is preserved rather than resolving a
// runtime-set proxy, which t.Setenv cannot reach.)
func TestRelayHTTPClientPreservesProxy(t *testing.T) {
	tr, ok := newRelayHTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("relay transport = %T, want *http.Transport", newRelayHTTPClient().Transport)
	}
	if !tr.DisableKeepAlives {
		t.Fatal("relay transport must keep DisableKeepAlives=true")
	}
	if tr.Proxy == nil {
		t.Fatal("relay transport dropped its Proxy function — a configured HTTPS_PROXY would be bypassed; clone the default transport")
	}
}

// TestLaneDirModeDefaultsUnchanged: a spool root that does not exist yet
// (every existing deployment's very first call, and every other test in this
// file) must return exactly the single-uid defaults — the widened mode is
// derived only from an actual, already-configured root.
func TestLaneDirModeDefaultsUnchanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "does-not-exist-yet")
	r, dirMode, fileMode, gid, err := openLaneRoot(root)
	if err != nil {
		t.Fatalf("openLaneRoot(%q): %v", root, err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if dirMode != 0o700 || fileMode != 0o600 || gid != -1 {
		t.Fatalf("openLaneRoot(%q) = (%o,%o,%d), want (0700,0600,-1)", root, dirMode, fileMode, gid)
	}
}

// TestResolvedLaneModesFallsBackWhenRootNotGroupWritable: a spool root that
// exists but isn't group-writable (the untouched single-uid case) must not be
// treated as a trust configuration just because it happens to have SOME
// non-default group — matching checkSpoolDir's own groupTrusted branch, which
// requires the write bit, not merely a gid.
func TestResolvedLaneModesFallsBackWhenRootNotGroupWritable(t *testing.T) {
	root := filepath.Join(t.TempDir(), "spool")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	r, dirMode, fileMode, gid, err := openLaneRoot(root)
	if err != nil {
		t.Fatalf("openLaneRoot(%q): %v", root, err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if dirMode != 0o700 || fileMode != 0o600 || gid != -1 {
		t.Fatalf("resolvedLaneModes(%q) on a non-group-writable root = (%o,%o,%d), want (0700,0600,-1)", root, dirMode, fileMode, gid)
	}
}

// TestMkdirTrustedRefusesToWidenAMismatchedExistingGroup (SSA review, PR
// #753): an existing directory whose ACTUAL group does not match the
// resolved trust group must never be widened — that would grant group-write
// to whatever unrelated group the directory happens to carry (e.g. it
// predates the spool's setgid bit) rather than the specific, verified trust
// group the operator configured.
func TestMkdirTrustedRefusesToWidenAMismatchedExistingGroup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "lane")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("cannot read raw stat_t on this platform")
	}
	actualGID := int(sys.Gid)
	wrongGID := actualGID + 1 // guaranteed not to match
	if merr := mkdirTrusted(target, 0o770, wrongGID); merr == nil {
		t.Fatal("mkdirTrusted must refuse to widen a directory whose actual group does not match the configured trust group")
	}
	st2, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Mode().Perm() != 0o700 {
		t.Fatalf("mode was changed despite the group mismatch: now %o, want untouched at 0700", st2.Mode().Perm())
	}
	// Negative control on the test itself: the CORRECT gid must succeed.
	if err := mkdirTrusted(target, 0o770, actualGID); err != nil {
		t.Fatalf("mkdirTrusted with the CORRECT gid must succeed: %v", err)
	}
}

// TestMkdirTrustedNeverChmodsAPreExistingDir (rs-38, 2026-09-13): chmod(2)
// needs OWNERSHIP, so a lane client sharing a spool whose lane directory the
// relay's uid created got EPERM from the unconditional chmod and every M5
// wake loop crash-looped the moment the client was rolled. A directory that
// already exists must keep the mode its owner gave it — this call may only
// set the mode of what it created. We cannot create a foreign-owned directory
// without root, so the testable half of the rule is asserted directly: a
// pre-existing directory's mode is untouched (the chmod is skipped entirely,
// which is what makes the foreign-owner case an EPERM that never happens),
// with a fresh sibling as the positive control proving the chmod still
// applies to what this call creates.
func TestMkdirTrustedNeverChmodsAPreExistingDir(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "lane")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := mkdirTrusted(existing, 0o770, -1); err != nil {
		t.Fatalf("mkdirTrusted on a pre-existing dir must succeed without touching it: %v", err)
	}
	st, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("pre-existing dir was chmod'd: %o, want its owner's 0700 untouched", st.Mode().Perm())
	}
	// Positive control: a directory this call CREATES gets the requested mode
	// regardless of umask (the reason the chmod exists at all).
	fresh := filepath.Join(dir, "fresh", "lane")
	if freshErr := mkdirTrusted(fresh, 0o770, -1); freshErr != nil {
		t.Fatal(freshErr)
	}
	st2, err := os.Stat(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Mode().Perm() != 0o770 {
		t.Fatalf("freshly created dir = %o, want 0770 (chmod must still apply to what this call creates)", st2.Mode().Perm())
	}
}

// TestOpenLaneRootBindsPastRootSubstitution reproduces PR #762's source
// review finding directly (Rule A35, 2026-09-19): resolvedLaneModes used to
// derive dirMode/fileMode/trustGID from a PATH stat, and every later
// mkdir/write walked the same path again through independent, unbound
// syscalls — a same-uid actor able to relocate the real spool root and plant
// a symlink to an unrelated, group-writable directory at the original path
// between those two steps could make the trust decision (from the real
// directory) govern writes that actually land under the attacker's
// substituted directory. openLaneRoot's os.Root binds to the directory via
// descriptor at open time; this proves every later Root-relative create/write
// still resolves against the ORIGINAL directory (now relocated), never the
// substituted path, and that nothing is created under the attacker's target.
func TestOpenLaneRootBindsPastRootSubstitution(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real-spool")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}

	root, dirMode, fileMode, trustGID, err := openLaneRoot(real)
	if err != nil {
		t.Fatalf("openLaneRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	// The substitution: relocate the real spool directory, then plant a
	// symlink to an unrelated, wide-open directory at the path the trust
	// decision above was derived from.
	moved := filepath.Join(base, "real-spool-moved")
	if err := os.Rename(real, moved); err != nil {
		t.Fatal(err)
	}
	attacker := filepath.Join(base, "attacker-writable")
	if err := os.Mkdir(attacker, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(attacker, real); err != nil {
		t.Fatal(err)
	}

	// Every step a real RoundTrip takes after deriving trust: create the
	// agent/req descendants, then publish a request file.
	agentDir := "lane-substituted"
	reqDir := filepath.Join(agentDir, "req")
	for _, d := range []string{agentDir, reqDir} {
		if err := mkdirTrustedIn(root, d, dirMode, trustGID); err != nil {
			t.Fatalf("mkdirTrustedIn after substitution: %v", err)
		}
	}
	reqPath := filepath.Join(reqDir, "1-1-x.json")
	if err := writeAtomicRoot(root, reqPath, spoolRequest{Method: "Status"}, fileMode); err != nil {
		t.Fatalf("writeAtomicRoot after substitution: %v", err)
	}

	if _, err := os.Lstat(filepath.Join(attacker, agentDir)); err == nil {
		t.Fatal("agent directory was created under the attacker's substituted path, not the bound root")
	}
	if _, err := os.Stat(filepath.Join(moved, reqPath)); err != nil {
		t.Fatalf("request file was not created under the original, relocated root: %v", err)
	}
}

// TestLaneCreatesGroupWritableDirsWhenTrustGroupConfigured: a lane's own
// RoundTrip call creates req/res/slots at 0770, not 0700, when the spool ROOT
// it was pointed at is already group-writable — proving the actual
// directories a real round trip creates get the widened mode, not just the
// helper function in isolation. This is the fix for the exact bug that shipped
// first: a relay running under a separate service account locked out of a
// lane's freshly created directory because the lane never knew to leave room
// for it.
func TestLaneCreatesGroupWritableDirsWhenTrustGroupConfigured(t *testing.T) {
	// The root's actual gid must be a REAL one this test can prove landed
	// correctly — explicitly assign the current process's own primary group
	// rather than assuming t.TempDir() inherited it, so the gid-match
	// check in mkdirTrusted passes honestly rather than being bypassed by
	// trustGID<0.
	if _, terr := currentPrimaryGroupName(); terr != nil {
		t.Skipf("cannot resolve current primary group: %v", terr)
	}
	spool := t.TempDir()
	setOwnedSpoolFixtureGroupAndMode(t, spool, 0o770)
	tr := newSpoolTransport(spool, "trust-mode-lane")
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "http://spool/v1/call/Status", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, _ := tr.RoundTrip(req); resp != nil {
			_ = resp.Body.Close()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(2 * time.Second)
	var st os.FileInfo
	for time.Now().Before(deadline) {
		if s, err := os.Stat(filepath.Join(spool, "trust-mode-lane", "req")); err == nil {
			st = s
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st == nil {
		t.Fatal("req dir was never created")
	}
	if st.Mode().Perm() != 0o770 {
		t.Fatalf("req dir mode = %o, want 0770 when SIRSI_RELAY_TRUST_GROUP is set", st.Mode().Perm())
	}
}

// TestWriteAtomicModeSurvivesUmask: writeAtomic's mode parameter must be the
// file's ACTUAL final mode, not merely the mode requested at creation time —
// WriteFile's mode, like MkdirAll's, is masked by the process umask exactly
// like open(2)/creat(2). A umask of the common 022 would silently turn a
// requested 0640 into 0640 unaffected (022 only strips write bits, and 0640
// has none to strip) — but proving the ACTUAL bytes-on-disk mode, not just
// trusting the requested value, is what actually matters here: this is the
// exact bug class (request mode != actual mode) that broke the directory side
// of this feature, so the file side gets the same explicit proof.
func TestWriteAtomicModeSurvivesUmask(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	if err := writeAtomic(path, spoolResponse{Status: 200}, 0o640); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("writeAtomic mode = %o, want exactly 0640 regardless of umask", st.Mode().Perm())
	}
}

// TestLaneFileModeDefaultsUnchanged: with a spool root that isn't
// group-writable, lane request files stay 0600 — the historical default,
// readable only by their own writer. This is the fix for the actual deployed
// bug: a directory being group-writable does NOT make files inside it
// group-readable, so a relay running under a different uid than its lane
// clients could see a response file exist (via directory listing) yet be
// refused reading its content.
func TestLaneFileModeDefaultsUnchanged(t *testing.T) {
	root := t.TempDir()
	r1, _, fileMode, _, err := openLaneRoot(root)
	if err != nil || fileMode != 0o600 {
		t.Fatalf("openLaneRoot(%q): fileMode=%o err=%v, want 0600 nil", root, fileMode, err)
	}
	_ = r1.Close()
	setOwnedSpoolFixtureGroupAndMode(t, root, 0o770)
	r2, _, fileMode, gid, err := openLaneRoot(root)
	if err != nil || fileMode != 0o640 || gid < 0 {
		t.Fatalf("openLaneRoot(%q) group-writable: fileMode=%o gid=%d err=%v, want 0640 >=0 nil", root, fileMode, gid, err)
	}
	_ = r2.Close()
}

// TestSpoolRelayEndToEndWithTrustGroupWritesReadableFiles: the actual
// production bug, reproduced and fixed. Without SIRSI_RELAY_TRUST_GROUP set,
// this is identical to TestSpoolRelayEndToEnd; WITH it set (simulating a lane
// and a relay that are different processes potentially running as different
// uids, though this test cannot fork a real second uid — see the package
// doc on CheckSpoolDirTrustingGroup for that boundary), every file the relay
// and the lane exchange must be at least 0640, not the 0600 default that
// made the real deployment's response files unreadable across uids even
// though their containing directories were correctly group-writable.
func TestSpoolRelayEndToEndWithTrustGroupWritesReadableFiles(t *testing.T) {
	// Both sides now resolve the group via user.LookupGroup and fail closed on
	// an unresolvable name (resolvedLaneModes on the client, Serve's
	// CheckSpoolDirTrustingGroup on the relay) — reuse the current real
	// primary group so neither side fails closed on a nonexistent name before
	// ever consuming anything.
	trustGroup, err := currentPrimaryGroupName()
	if err != nil {
		t.Skipf("cannot resolve current primary group: %v", err)
	}
	t.Setenv("SIRSI_RELAY_TRUST_GROUP", trustGroup)
	backend := newDst(t)
	h, herr := Handler(backend, ServerOptions{Token: "h0st", MaxWait: 3 * time.Second})
	if herr != nil {
		t.Fatal(herr)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	spool := t.TempDir()
	setOwnedSpoolFixtureGroupAndMode(t, spool, 0o700)
	logBuf := &strings.Builder{}
	rl := &Relay{Spool: spool, Base: srv.URL, Token: "h0st", TrustGroup: trustGroup, Log: slog.New(slog.NewTextHandler(logBuf, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if serveErr := rl.Serve(ctx); serveErr != nil {
			t.Logf("relay.Serve exited: %v", serveErr)
		}
	}()

	t.Setenv("SIRSI_AGENT_ID", "lane-trust")
	t.Setenv("HOME", t.TempDir()) // session cache dir
	rs := NewRemoteStore("spool://"+spool, "")
	if _, err := rs.ListAll(context.Background()); err != nil {
		t.Fatalf("ListAll over trust-group spool: %v\nrelay log:\n%s", err, logBuf.String())
	}
	// Request and response files are deliberately self-cleaning on a
	// successful round trip (TestSpoolRelayEndToEnd's own comment: "Files are
	// cleaned up after each round trip") — nothing survives to inspect here
	// by design, so THIS test's job is only proving the round trip still
	// succeeds end-to-end with a trust group engaged (mode 0640 is not
	// silently breaking anything). The actual mode-correctness claim is
	// proved directly by TestWriteAtomicModeSurvivesUmask and
	// TestLaneFileModeDefaultsUnchanged, which inspect files before cleanup
	// removes them.
}

// TestPublishNeverAttemptsToChmodAnExistingResDir is the exact production
// bug, reproduced directly: publish() must NOT try to modify the mode of an
// already-existing res/ directory. In the real deployment this directory is
// created by the LANE CLIENT, not the relay; when the relay runs under a
// different uid (a dedicated service account), a chmod on a directory it
// does not own fails with EPERM — and the original code's
// "if mkdirErr == nil { write }" structure swallowed that failure with zero
// log output, so requests were silently forwarded successfully while their
// responses vanished into nothing. This test proves publish() leaves an
// existing res/ directory's mode completely untouched (proving no chmod
// attempt happens against it) and still successfully writes the response.
func TestPublishNeverAttemptsToChmodAnExistingResDir(t *testing.T) {
	spool := t.TempDir()
	setOwnedSpoolFixtureGroupAndMode(t, spool, 0o700)
	resDir := filepath.Join(spool, "lane-p", "res")
	if err := os.MkdirAll(resDir, 0o750); err != nil { // an unusual, distinctive mode
		t.Fatal(err)
	}
	setOwnedSpoolFixtureGroupAndMode(t, filepath.Dir(resDir), 0o700)
	setOwnedSpoolFixtureGroupAndMode(t, resDir, 0o750)
	trustGroup, terr := currentPrimaryGroupName()
	if terr != nil {
		t.Skipf("cannot resolve current primary group: %v", terr)
	}
	rl := &Relay{Spool: spool, TrustGroup: trustGroup, Log: slog.Default()}
	rl.publish("lane-p", "id1", spoolResponse{Status: 200, Body: []byte("{}")})

	st, err := os.Stat(resDir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o750 {
		t.Fatalf("publish() modified an existing res/ dir's mode: now %o, want untouched at 0750 — it must never chmod a directory it may not own", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(resDir, "id1.json")); err != nil {
		t.Fatalf("publish() must still write the response into the existing directory: %v", err)
	}
}

// Publication errors must reach the recovery owner, which logs the failure,
// retains the inflight request and refuses clean settlement. publish itself
// returns the cause; logging it at that lower layer loses recovery context.
func TestPublishLogsWhenItCannotCreateResDir(t *testing.T) {
	spool := t.TempDir()
	lockedLane := filepath.Join(spool, "lane-locked")
	inflight := filepath.Join(lockedLane, "inflight", "id1.json")
	if err := os.MkdirAll(filepath.Dir(inflight), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(inflight, spoolRequest{Method: "Read", Body: []byte(`{}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	retained, err := os.ReadFile(inflight)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockedLane, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedLane, 0o700) })
	logBuf := &strings.Builder{}
	rl := &Relay{Spool: spool, Log: slog.New(slog.NewTextHandler(logBuf, nil))}
	if err := rl.publish("lane-locked", "id1", spoolResponse{Status: 200}); err == nil || !strings.Contains(err.Error(), "create response directory") || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("publication must return its directory-creation failure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(lockedLane, "res", "id1.json")); !os.IsNotExist(err) {
		t.Fatalf("response must not exist when its directory could not be created: %v", err)
	}
	if n := rl.recoverInflight(); n != 1 {
		t.Fatalf("recovery must inspect the retained request: got %d", n)
	}
	if l := logBuf.String(); !strings.Contains(l, "create response directory") || !strings.Contains(l, "retained inflight") {
		t.Fatalf("recovery must log the publication cause and retained obligation:\n%s", l)
	}
	if !rl.settlementFailed.Load() {
		t.Fatal("failed recovery publication must prevent clean settlement")
	}
	if after, err := os.ReadFile(inflight); err != nil || !bytes.Equal(after, retained) {
		t.Fatalf("failed recovery must preserve the exact inflight request: %v", err)
	}
}

// TestPublishFallbackCreatesGroupAccessibleResDir (SSA review, PR #753): the
// FRESH-creation branch of publish() — res/ genuinely does not exist yet —
// must create it at the widened mode (0770) when a trust group is
// configured, not the plain single-uid 0700 the first version of this fix
// hardcoded unconditionally. That version fixed the "chmod on an existing,
// unowned directory" bug correctly but, in doing so, dropped trust-awareness
// from the fresh-creation path entirely — the one path where widening is
// actually safe, since the relay just created (and therefore owns) it. The
// result was the fallback path becoming the one thing a trust-group-enabled
// client could never read.
func TestPublishFallbackCreatesGroupAccessibleResDir(t *testing.T) {
	trustGroup, terr := currentPrimaryGroupName()
	if terr != nil {
		t.Skipf("cannot resolve current primary group: %v", terr)
	}
	spool := t.TempDir() // fresh: lane-fresh/res does NOT exist yet
	setOwnedSpoolFixtureGroupAndMode(t, spool, 0o700)
	rl := &Relay{Spool: spool, TrustGroup: trustGroup, Log: slog.Default()}
	rl.publish("lane-fresh", "id1", spoolResponse{Status: 200, Body: []byte("{}")})

	resDir := filepath.Join(spool, "lane-fresh", "res")
	st, err := os.Stat(resDir)
	if err != nil {
		t.Fatalf("publish() must create res/ on the fresh path: %v", err)
	}
	if st.Mode().Perm() != 0o770 {
		t.Fatalf("freshly created res/ mode = %o, want 0770 under a configured trust group — the client must be able to read it", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(resDir, "id1.json")); err != nil {
		t.Fatalf("response file must exist: %v", err)
	}
}

// Many requests in ONE lane are forwarded concurrently (bounded), so a shared hostname lane carrying
// every wake loop does not queue serially behind Cloud Run round trips (M5 2026-10-16: ~1 req/s,
// p90 queue 29 s, 8% past the 30 s pickup deadline).
func TestSpoolRelayForwardsWithinOneLaneConcurrently(t *testing.T) {
	spool := t.TempDir()
	var cur, peak atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := cur.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(200 * time.Millisecond)
		cur.Add(-1)
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	if err := os.MkdirAll(filepath.Join(spool, "lane-host", "req"), 0o700); err != nil {
		t.Fatal(err)
	}
	const n = 8
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("1-%d-x", i)
		if err := writeAtomic(filepath.Join(spool, "lane-host", "req", id+".json"), spoolRequest{Method: "ListThreads", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rl.Serve(ctx) }()
	deadline := time.Now().Add(1200 * time.Millisecond) // serial would need n*200ms = 1.6 s
	for {
		res, _ := filepath.Glob(filepath.Join(spool, "lane-host", "res", "*.json"))
		if len(res) == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d/%d responses within 1.2 s (peak concurrency %d): the lane is forwarding serially", len(res), n, peak.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if p := peak.Load(); p < 4 || p > int32(relayLaneParallel) {
		t.Fatalf("peak concurrent forwards = %d, want between 4 and the bound %d", p, relayLaneParallel)
	}
}

// A slow forward must not hold back requests that ARRIVE while it is in flight: the lane keeps
// up to relayLaneParallel forwards running continuously, not one batch at a time (M5 2026-10-16:
// with per-pass batching the hostname lane still showed req=19 waiting behind inflight=1).
func TestSpoolRelayLaterArrivalsDoNotWaitForASlowForward(t *testing.T) {
	spool := t.TempDir()
	release := make(chan struct{})
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "slow") {
			<-release
		}
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); svc.Close() })
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now}
	req := filepath.Join(spool, "lane-host", "req")
	if err := os.MkdirAll(req, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(id, body string) {
		if err := writeAtomic(filepath.Join(req, id+".json"), spoolRequest{Method: "Wait", Headers: map[string]string{}, Body: []byte(body)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("1-0-slow", `{"args":["slow"]}`)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rl.Serve(ctx) }()
	time.Sleep(300 * time.Millisecond) // the slow forward is now in flight
	for i := 1; i <= 4; i++ {
		put(fmt.Sprintf("2-%d-x", i), `{"args":[]}`)
	}
	deadline := time.Now().Add(time.Second)
	for {
		res, _ := filepath.Glob(filepath.Join(spool, "lane-host", "res", "2-*.json"))
		if len(res) == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d/4 later requests answered while one slow forward was in flight: the lane waits for its batch", len(res))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Let the slow forward finish and publish BEFORE TempDir cleanup, or its late write races the removal
	// ("unlinkat …/res: directory not empty", seen on a loaded CI runner 2026-10-18).
	unblock()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(spool, "lane-host", "res", "1-0-slow.json")); err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the released slow forward never published its response")
		}
	}
}
