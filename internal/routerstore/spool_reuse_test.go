package routerstore

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fxOpts shapes a reuseFixture. mode(n) names what the server does with its n-th
// request (1-based): "ok", "slow", "wedge" (accepted, never answered), "401",
// "drop-before" (connection closed before the nonce is consumed) or "drop-after"
// (nonce consumed, then the connection is closed). nil means always ok.
type fxOpts struct {
	reuse bool
	h2    bool // TLS + HTTP/2 server; false is plain HTTP/1 (the only one that can hijack)
	mode  func(n int32) string
	slow  time.Duration
}

// reuseFixture is a relay wired to a counting server with a REAL single-use nonce
// check (the service's checkNonce: a second use of a nonce is a 401).
type reuseFixture struct {
	rl      *Relay
	srv     *httptest.Server
	conns   atomic.Int32
	calls   atomic.Int32
	clock   *time.Time
	clockMu sync.Mutex
	spool   string
	seq     int
	nonceMu sync.Mutex
	seen    map[string]bool
}

func newFixture(t *testing.T, o fxOpts) *reuseFixture {
	t.Helper()
	t.Setenv(EnvSPKIPin, "")
	f := &reuseFixture{spool: t.TempDir(), seen: map[string]bool{}}
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := f.calls.Add(1)
		mode := "ok"
		if o.mode != nil {
			mode = o.mode(n)
		}
		drop := func() {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
				}
			}
		}
		if mode == "drop-before" {
			drop()
			return
		}
		nonce := r.Header.Get("X-Sirsi-Nonce")
		f.nonceMu.Lock()
		replay := f.seen[nonce]
		f.seen[nonce] = true
		f.nonceMu.Unlock()
		switch {
		case mode == "drop-after":
			drop()
		case mode == "wedge":
			<-release
		case replay || mode == "401":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			if mode == "slow" {
				time.Sleep(o.slow)
			}
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			f.conns.Add(1)
		}
	}
	trusted := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.h2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
		trusted = srv.Client().Transport.(*http.Transport).TLSClientConfig
		// Pinning is what installs the trust config on the relay clients: use the
		// real pinned path (pin = the server's key) for both of them.
		t.Setenv(EnvSPKIPin, spkiPin(srv.Certificate()))
	} else {
		srv.Start()
	}
	f.srv = srv
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close: unwedge handlers
	f.attach(t, srv.URL, o.reuse, trusted)
	return f
}

// attach builds the relay against base (srv.URL, or a proxy in front of it).
func (f *reuseFixture) attach(t *testing.T, base string, reuse bool, trusted *tls.Config) {
	t.Helper()
	fresh, err := relayClient(base, trusted)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Transport.(*http.Transport).ResponseHeaderTimeout = 300 * time.Millisecond
	t.Cleanup(fresh.CloseIdleConnections)
	start := time.Now()
	f.clock = &start
	f.rl = &Relay{Spool: f.spool, Base: base, Token: "t", Log: discardLog(), Client: fresh,
		now: func() time.Time { f.clockMu.Lock(); defer f.clockMu.Unlock(); return *f.clock }}
	if reuse {
		rc, err := relayReadClient(base, trusted)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rc.CloseIdleConnections)
		f.rl.ReadClient = rc
	}
}

func newReuseFixture(t *testing.T, reuse bool, wedgeCall int32) *reuseFixture {
	return newFixture(t, fxOpts{reuse: reuse, mode: func(n int32) string {
		if n == wedgeCall {
			return "wedge"
		}
		return "ok"
	}})
}

func (f *reuseFixture) advance(d time.Duration) {
	f.clockMu.Lock()
	*f.clock = f.clock.Add(d)
	f.clockMu.Unlock()
}

func (f *reuseFixture) do(t *testing.T, method string) spoolResponse {
	t.Helper()
	f.seq++
	id := fmt.Sprintf("r%d", f.seq)
	dir := filepath.Join(f.spool, "x", "inflight")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".json")
	hdr := map[string]string{"X-Sirsi-Nonce": fmt.Sprintf("n%d", f.seq)} // each request signs a fresh nonce
	if err := writeAtomic(p, spoolRequest{Method: method, Headers: hdr, Body: []byte(`{}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	return f.rl.forward("x", id, p)
}

func TestPooledReadsShareAConnectionMutationsDoNot(t *testing.T) {
	f := newReuseFixture(t, true, 0)
	f.do(t, "Inbox")
	f.do(t, "Get")
	if got := f.conns.Load(); got != 1 {
		t.Fatalf("two pure reads must share one connection, conns=%d", got)
	}
	f.do(t, "SendGuarded")
	if got := f.conns.Load(); got != 2 {
		t.Fatalf("a mutation after a read must dial fresh, conns=%d", got)
	}
	f.do(t, "SendGuarded")
	if got := f.conns.Load(); got != 3 {
		t.Fatalf("two mutations must open two connections, conns=%d", got)
	}
	// Blocking and special reads stay on fresh dials.
	f.do(t, "Wait")
	f.do(t, "Wait")
	if got := f.conns.Load(); got != 5 {
		t.Fatalf("Wait must never reuse, conns=%d", got)
	}
}

func TestReusesConnClassification(t *testing.T) {
	for m := range pureReads {
		want := m != "Wait" && m != "MaatRead"
		if reusesConn(m) != want {
			t.Errorf("reusesConn(%s)=%v, want %v", m, !want, want)
		}
	}
	for m := range notPureReads {
		if reusesConn(m) {
			t.Errorf("non-read %s must never reuse", m)
		}
	}
	if !reusesConn("LedgerSchemaVersion") {
		t.Error("LedgerSchemaVersion is a read-only constant and must use the pool (router probe floor)")
	}
}

func TestPooledWallClockGapDropsPool(t *testing.T) {
	f := newReuseFixture(t, true, 0)
	f.do(t, "Inbox")
	f.advance(4 * time.Second)
	f.do(t, "Inbox")
	if got := f.conns.Load(); got != 1 {
		t.Fatalf("a 4s gap must keep the connection, conns=%d", got)
	}
	f.advance(6 * time.Second)
	f.do(t, "Inbox")
	if got := f.conns.Load(); got != 2 {
		t.Fatalf("a 6s wall gap must drop the pool before the read, conns=%d", got)
	}
	f.advance(-time.Hour) // clock stepped backwards
	f.do(t, "Inbox")
	if got := f.conns.Load(); got != 3 {
		t.Fatalf("a negative gap must drop the pool, conns=%d", got)
	}
}

// (a) A SLOW pooled read (longer than the ping timeouts) is not a dead connection:
// the service has the request, so the lane gets its answer and the server sees ONE
// request. Resending would burn the single-use nonce for a false 401.
func TestPooledSlowReadIsNotRetried(t *testing.T) {
	f := newFixture(t, fxOpts{reuse: true, h2: true, slow: 1500 * time.Millisecond,
		mode: func(n int32) string {
			if n == 1 {
				return "slow"
			}
			return "ok"
		}})
	f.rl.ReadClient.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{SendPingTimeout: 300 * time.Millisecond, PingTimeout: 300 * time.Millisecond}
	sr := f.do(t, "Inbox")
	if sr.Status != 200 || sr.outcomeUnknown {
		t.Fatalf("a slow read must return its answer, got %d unknown=%v body=%s", sr.Status, sr.outcomeUnknown, sr.Body)
	}
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("server must see exactly one request, saw %d", got)
	}
}

// A header timeout is not retried either (the request was received).
func TestPooledHeaderTimeoutIsNotRetried(t *testing.T) {
	f := newReuseFixture(t, true, 2)
	f.rl.ReadClient.Transport.(*http.Transport).ResponseHeaderTimeout = 300 * time.Millisecond
	f.do(t, "Inbox")
	sr := f.do(t, "Inbox")
	if !sr.outcomeUnknown {
		t.Fatalf("a timed-out pooled read must be a read failure, got %d", sr.Status)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("a timeout must not be retried: calls=%d, want 2", got)
	}
}

// (b) The connection died before the request reached the server: one fresh retry
// recovers with the right answer (the nonce was never consumed).
func TestPooledConnectionLostBeforeServerRecoversOnce(t *testing.T) {
	f := newFixture(t, fxOpts{reuse: true, mode: func(n int32) string {
		if n == 2 {
			return "drop-before"
		}
		return "ok"
	}})
	f.do(t, "Inbox")
	sr := f.do(t, "Inbox")
	if sr.Status != 200 || sr.outcomeUnknown {
		t.Fatalf("lost-before read must recover via the fresh retry, got %d unknown=%v", sr.Status, sr.outcomeUnknown)
	}
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("calls=%d, want 3 (ok, dropped, one retry)", got)
	}
}

// (c) The connection died AFTER the server consumed the nonce: the retry is refused
// (nonce replayed, 401). That 401 must never reach the lane; it gets a read failure.
func TestPooledConnectionLostAfterNonceNeverSurfaces401(t *testing.T) {
	f := newFixture(t, fxOpts{reuse: true, mode: func(n int32) string {
		if n == 2 {
			return "drop-after"
		}
		return "ok"
	}})
	f.do(t, "Inbox")
	sr := f.do(t, "Inbox")
	if sr.Status == http.StatusUnauthorized || sr.Status != http.StatusBadGateway || !sr.outcomeUnknown {
		t.Fatalf("a refused retry must be the read-failed response, got %d unknown=%v %s", sr.Status, sr.outcomeUnknown, sr.Body)
	}
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("calls=%d, want 3 (ok, consumed+dropped, one refused retry)", got)
	}
	// Copy of CONTROL_DENIAL_RE, scripts/maat/admitted-run.py:948. The runner checks it
	// before its transient test, so denial words in this transient 502 turn a retryable
	// failure into exit 78. Do not loosen the runner; keep these words out of the text.
	denial := regexp.MustCompile(`(?i)\b(?:401|403|unauthori[sz]ed|forbidden|denied|revoked|released|expired|scope|mismatch)\b|\bcaller['’]s session does not own this lease\b`)
	if m := denial.FindString(string(sr.Body)); m != "" {
		t.Fatalf("OUTCOME UNKNOWN text reads as a control denial (%q): %s", m, sr.Body)
	}
}

// A 401 on the FIRST attempt is a real answer and passes through unchanged.
func TestPooledFirstAttempt401PassesThrough(t *testing.T) {
	f := newFixture(t, fxOpts{reuse: true, mode: func(int32) string { return "401" }})
	if sr := f.do(t, "Inbox"); sr.Status != http.StatusUnauthorized || sr.outcomeUnknown {
		t.Fatalf("first-attempt 401 must pass through, got %d unknown=%v", sr.Status, sr.outcomeUnknown)
	}
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("calls=%d, want 1", got)
	}
}

func TestWedgedMutationIsNeverRetried(t *testing.T) {
	f := newReuseFixture(t, true, 2)
	f.do(t, "SendGuarded")
	sr := f.do(t, "SendGuarded")
	if !sr.outcomeUnknown || !strings.Contains(string(sr.Body), "OUTCOME UNKNOWN") {
		t.Fatalf("a wedged mutation must be OUTCOME UNKNOWN, got %d %s", sr.Status, sr.Body)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("a mutation must not be retried: calls=%d, want 2", got)
	}
}

// freezeProxy forwards TCP to target; freeze() makes every EXISTING connection
// silently swallow bytes (sockets stay open, so nothing errors: a dead peer) while
// connections accepted afterwards work normally.
type freezeProxy struct {
	ln  net.Listener
	gen atomic.Int64
	mu  sync.Mutex
	all []net.Conn
}

func newFreezeProxy(t *testing.T, target string) *freezeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &freezeProxy{ln: ln}
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for _, c := range p.all {
			_ = c.Close()
		}
		p.mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			p.all = append(p.all, c, up)
			p.mu.Unlock()
			g := p.gen.Load()
			pipe := func(dst, src net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if n > 0 && p.gen.Load() == g {
						if _, werr := dst.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}
			go pipe(up, c)
			go pipe(c, up)
		}
	}()
	return p
}

func (p *freezeProxy) freeze() { p.gen.Add(1) }

// A dead HTTP/2 connection (TCP open, peer silent, pings unanswered) is found by
// the health ping, and the read recovers on a fresh connection. Production waits
// pooledPingIdle+pooledPingAck (17 s); the test shortens both to keep the run fast
// and expects the sum (about 4 s).
func TestPooledDeadHTTP2ConnectionDetectedByPing(t *testing.T) {
	f := newFixture(t, fxOpts{reuse: true, h2: true})
	trusted := f.srv.Client().Transport.(*http.Transport).TLSClientConfig
	proxy := newFreezeProxy(t, f.srv.Listener.Addr().String())
	f.attach(t, "https://"+proxy.ln.Addr().String(), true, trusted)
	f.rl.ReadClient.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{SendPingTimeout: 2 * time.Second, PingTimeout: 2 * time.Second}
	if sr := f.do(t, "Inbox"); sr.Status != 200 {
		t.Fatalf("first read: %d %s", sr.Status, sr.Body)
	}
	proxy.freeze()
	start := time.Now()
	sr := f.do(t, "Inbox")
	took := time.Since(start)
	if sr.Status != 200 || sr.outcomeUnknown {
		t.Fatalf("dead conn must recover via the fresh retry, got %d unknown=%v %s", sr.Status, sr.outcomeUnknown, sr.Body)
	}
	if took < 3*time.Second || took > 8*time.Second {
		t.Fatalf("ping detection took %s, want about 4s", took)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("server calls=%d, want 2 (the frozen request never arrived)", got)
	}
}

func TestPooledHTTPStatusIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(EnvSPKIPin, "")
	rc, err := relayReadClient(srv.URL, &tls.Config{MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	spool := t.TempDir()
	p := seedInflight(t, filepath.Join(spool, "x"), "s1")
	if err := writeAtomic(p, spoolRequest{Method: "Inbox", Headers: map[string]string{}, Body: []byte(`{}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Spool: spool, Base: srv.URL, Token: "t", Log: discardLog(), Client: newRelayHTTPClient(), ReadClient: rc, now: time.Now}
	if sr := rl.forward("x", "s1", p); sr.Status != 500 || calls.Load() != 1 {
		t.Fatalf("an HTTP error status is a response: status=%d calls=%d", sr.Status, calls.Load())
	}
}

func TestRelayReuseKillSwitch(t *testing.T) {
	t.Setenv(EnvSPKIPin, "")
	t.Setenv(EnvRelayReuse, "0")
	rl := &Relay{Base: "http://127.0.0.1:1"}
	if err := rl.ensureClients(); err != nil || rl.Client == nil || rl.ReadClient != nil {
		t.Fatalf("SIRSI_RELAY_REUSE=0 must leave no pooled client: err=%v", err)
	}
	t.Setenv(EnvRelayReuse, "")
	rl = &Relay{Base: "http://127.0.0.1:1"}
	if err := rl.ensureClients(); err != nil || rl.ReadClient == nil {
		t.Fatalf("default must build the pooled client: err=%v", err)
	}
	// With no pooled client, reads dial fresh.
	f := newReuseFixture(t, false, 0)
	f.do(t, "Inbox")
	f.do(t, "Inbox")
	if got := f.conns.Load(); got != 2 {
		t.Fatalf("reuse off: reads must dial fresh, conns=%d", got)
	}
}

// The pin is enforced on the pooled client, and HTTP/2 (so the health pings) is
// really negotiated through the pinned TLS config.
func TestPooledClientEnforcesThePinAndNegotiatesHTTP2(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write([]byte("ok")) }))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	trusted := srv.Client().Transport.(*http.Transport).TLSClientConfig
	other, _ := mkCert(t, "other", nil, nil, true)

	t.Setenv(EnvSPKIPin, spkiPin(other))
	c, err := relayReadClient(srv.URL, trusted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "pin mismatch") || hits.Load() != 0 {
		t.Fatalf("pooled client must fail closed on a wrong pin, err=%v hits=%d", err, hits.Load())
	}
	t.Setenv(EnvSPKIPin, spkiPin(srv.Certificate()))
	c, err = relayReadClient(srv.URL, trusted)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("right pin must connect: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("HTTP/2 must be negotiated through the pinned TLS config (pings depend on it), got %s", resp.Proto)
	}
	tr := c.Transport.(*http.Transport)
	if tr.DisableKeepAlives || tr.ResponseHeaderTimeout != 20*time.Second || tr.IdleConnTimeout != 5*time.Second || tr.MaxIdleConnsPerHost != 4 ||
		tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != 2*time.Second || tr.HTTP2.PingTimeout != 15*time.Second {
		t.Fatalf("pooled transport tuning wrong: %+v", tr)
	}
	// A malformed pin is a build error, so the relay refuses to start.
	t.Setenv(EnvSPKIPin, "AAAA")
	if _, err := relayReadClient("https://router.example", &tls.Config{MinVersion: tls.VersionTLS12}); err == nil {
		t.Fatal("a malformed pin must fail the pooled client too")
	}
}
