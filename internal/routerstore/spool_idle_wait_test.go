package routerstore

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An idle long poll through a real relay forward must answer 200, not "OUTCOME UNKNOWN".
// The service sends nothing until its Wait returns, as the real one does. Every duration is
// the production value divided by scale, so the relation under test (poll vs. the relay's
// header wait) is the production one. With the old 25 s poll against the 20 s header wait
// the forward timed out; this test fails there.
func TestIdleWaitThroughRelayAnswersWithinHeaderTimeout(t *testing.T) {
	const scale = 10
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(NotifyPollInterval / scale): // idle inbox: Wait runs its full poll, silent
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"result":[false]}`))
	}))
	defer svc.Close()

	client := newRelayHTTPClient()
	client.Timeout = relayForwardTimeout / scale
	client.Transport.(*http.Transport).ResponseHeaderTimeout = relayHeaderTimeout / scale

	spool := t.TempDir()
	p := filepath.Join(spool, "x", "inflight", "020-x.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(p, spoolRequest{Method: "Wait", Headers: map[string]string{}, Body: []byte(`["x",1]`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: discardLog(), Client: client, now: time.Now}

	if sr := rl.forward("x", "020-x", p); sr.Status != http.StatusOK {
		t.Fatalf("idle Wait of %s through a relay with a %s header wait: status %d body=%s",
			NotifyPollInterval/scale, relayHeaderTimeout/scale, sr.Status, sr.Body)
	}
}
