package routerstore

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reuseFixture is a relay wired to a counting server. wedgeCall (1-based, 0=none)
// is the request number that is accepted but never answered.
type reuseFixture struct {
	rl        *Relay
	conns     atomic.Int32
	calls     atomic.Int32
	clock     *time.Time
	clockMu   sync.Mutex
	spool     string
	seq       int
	wedgeCall int32
}

func newReuseFixture(t *testing.T, reuse bool, wedgeCall int32) *reuseFixture {
	t.Helper()
	t.Setenv(EnvSPKIPin, "")
	f := &reuseFixture{spool: t.TempDir(), wedgeCall: wedgeCall}
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := f.calls.Add(1); n == f.wedgeCall {
			<-release
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			f.conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close: unwedge handlers

	fresh := newRelayHTTPClient()
	fresh.Transport.(*http.Transport).ResponseHeaderTimeout = 300 * time.Millisecond
	t.Cleanup(fresh.CloseIdleConnections)
	start := time.Now()
	f.clock = &start
	f.rl = &Relay{Spool: f.spool, Base: srv.URL, Token: "t", Log: discardLog(), Client: fresh,
		now: func() time.Time { f.clockMu.Lock(); defer f.clockMu.Unlock(); return *f.clock }}
	if reuse {
		rc, err := relayReadClient(srv.URL, &tls.Config{MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatal(err)
		}
		rc.Transport.(*http.Transport).ResponseHeaderTimeout = 300 * time.Millisecond
		t.Cleanup(rc.CloseIdleConnections)
		f.rl.ReadClient = rc
	}
	return f
}

func (f *reuseFixture) advance(d time.Duration) {
	f.clockMu.Lock()
	*f.clock = f.clock.Add(d)
	f.clockMu.Unlock()
}

func (f *reuseFixture) do(t *testing.T, method string) spoolResponse {
	t.Helper()
	f.seq++
	id := "r" + string(rune('a'+f.seq))
	dir := filepath.Join(f.spool, "x", "inflight")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".json")
	if err := writeAtomic(p, spoolRequest{Method: method, Headers: map[string]string{}, Body: []byte(`{}`)}, 0o600); err != nil {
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

func TestPooledWedgedConnectionRecoversWithOneFreshRetry(t *testing.T) {
	f := newReuseFixture(t, true, 2) // 2nd request: accepted, never answered
	if sr := f.do(t, "Inbox"); sr.Status != 200 {
		t.Fatalf("first read: %d", sr.Status)
	}
	sr := f.do(t, "Inbox")
	if sr.Status != 200 || sr.outcomeUnknown {
		t.Fatalf("wedged pooled read must recover via the fresh retry, got %d unknown=%v", sr.Status, sr.outcomeUnknown)
	}
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("calls=%d, want 3 (ok, wedged, one retry)", got)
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

func TestPooledClientEnforcesThePin(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write([]byte("ok")) }))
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
	_ = resp.Body.Close()
	if tr := c.Transport.(*http.Transport); tr.DisableKeepAlives || tr.ResponseHeaderTimeout != 5*time.Second || tr.IdleConnTimeout != 5*time.Second || tr.MaxIdleConnsPerHost != 4 {
		t.Fatalf("pooled transport tuning wrong: %+v", tr)
	}
	// A malformed pin is a build error, so the relay refuses to start.
	t.Setenv(EnvSPKIPin, "AAAA")
	if _, err := relayReadClient("https://router.example", &tls.Config{MinVersion: tls.VersionTLS12}); err == nil {
		t.Fatal("a malformed pin must fail the pooled client too")
	}
}
