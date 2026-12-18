package routerstore

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type okTransport struct{}

func (okTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

// publishAged writes a response through the real relay path, aged by age.
func publishAged(t *testing.T, rl *Relay, id string, sr spoolResponse, age time.Duration) string {
	t.Helper()
	if err := rl.publish("lane", id, sr); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(rl.Spool, "lane", "res", id+".json")
	old := time.Now().Add(-age)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRelaySweepReadResponses(t *testing.T) {
	rl := &Relay{Spool: t.TempDir(), now: time.Now, Log: discardLog()}
	stale, fresh := 2*spoolStaleAfter, time.Minute
	body := []byte(`{"ok":true}`)

	markedStale := publishAged(t, rl, "a", spoolResponse{Status: 200, Body: body, Read: true}, stale)
	markedFresh := publishAged(t, rl, "b", spoolResponse{Status: 200, Body: body, Read: true}, fresh)
	unmarkedStale := publishAged(t, rl, "c", spoolResponse{Status: 200, Body: body}, stale)
	// Mark only pure reads: a response forwarded for a WRITE method is unmarked.
	writeStale := forwardPublish(t, rl, "d", "Send", stale)
	readStale := forwardPublish(t, rl, "e", "ListAll", stale)
	garbage := filepath.Join(rl.Spool, "lane", "res", "f.json")
	if err := os.WriteFile(garbage, []byte(`{"read":true,"status":`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-stale)
	_ = os.Chtimes(garbage, old, old)
	failed := filepath.Join(rl.Spool, "lane", "failed", "a.json")
	_ = os.MkdirAll(filepath.Dir(failed), 0o700)
	_ = os.WriteFile(failed, []byte(`{"read":true}`), 0o600)
	_ = os.Chtimes(failed, old, old)

	rl.sweep()

	gone := func(p string) bool { _, err := os.Stat(p); return os.IsNotExist(err) }
	for name, want := range map[string]struct {
		path string
		gone bool
	}{
		"marked stale read":     {markedStale, true},
		"forwarded stale read":  {readStale, true},
		"marked fresh read":     {markedFresh, false},
		"unmarked stale":        {unmarkedStale, false},
		"stale write response":  {writeStale, false},
		"marked but unparsable": {garbage, false},
		"failed/ custody":       {failed, false},
	} {
		if gone(want.path) != want.gone {
			t.Errorf("%s: removed=%v, want %v", name, gone(want.path), want.gone)
		}
	}
}

// Old clients decode status and body only; the extra field must not break them.
func TestReadMarkIgnoredByOldDecoder(t *testing.T) {
	b, _ := json.Marshal(spoolResponse{Status: 200, Body: []byte("x"), Read: true})
	var old struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.Status != 200 || string(old.Body) != "x" {
		t.Fatalf("old decoder broke: %v %+v", err, old)
	}
}

func forwardPublish(t *testing.T, rl *Relay, id, method string, age time.Duration) string {
	t.Helper()
	rl.Base, rl.Token = "http://svc.invalid", "t"
	rl.Client = &http.Client{Transport: okTransport{}}
	req, _ := json.Marshal(spoolRequest{Method: method, Body: []byte(`{}`)})
	rp := filepath.Join(rl.Spool, "lane", "inflight", id+".json")
	if err := os.MkdirAll(filepath.Dir(rp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rp, req, 0o600); err != nil {
		t.Fatal(err)
	}
	return publishAged(t, rl, id, rl.forward("lane", id, rp), age)
}
