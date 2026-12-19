package routerstore

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// threadRows builds a realistic thread-list body: many rows of the same shape
// with random ids, like ListNonTerminalThreads.
func threadRows(n int) []byte {
	r := rand.New(rand.NewSource(7))
	hex := func(k int) string {
		b := make([]byte, k)
		_, _ = r.Read(b)
		return fmt.Sprintf("%x", b)
	}
	rows := make([]map[string]any, n)
	for i := range rows {
		rows[i] = map[string]any{
			"id": "thr-" + hex(8), "agent_id": fmt.Sprintf("claude-lane%d-m%d", r.Intn(40), r.Intn(3)),
			"status": []string{"active", "idle", "stale"}[r.Intn(3)], "surface": "claude-code",
			"pid": 1000 + r.Intn(60000), "session": hex(16),
			"cwd":            fmt.Sprintf("/Users/dev/Development/wt-%d/internal/router", r.Intn(300)),
			"last_heartbeat": time.Unix(1.7e9+int64(r.Intn(1e7)), 0).UTC().Format(time.RFC3339),
			"watches":        []string{fmt.Sprintf("lane%d", r.Intn(40))},
		}
	}
	b, _ := json.Marshal(map[string]any{"result": rows})
	return b
}

// gzipRelayOnce runs ONE request through a real relay (serveOnce) answering
// status/body, and returns the response file's bytes. marked controls the
// request's Gzip mark.
func gzipRelayOnce(t *testing.T, status int, body []byte, marked bool) []byte {
	t.Helper()
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(svc.Close)
	spool := t.TempDir()
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Client: svc.Client(), now: time.Now}
	lane := filepath.Join(spool, "lane-g")
	for _, d := range []string{"req", "res"} {
		if err := os.MkdirAll(filepath.Join(lane, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	req := spoolRequest{Method: "ListNonTerminalThreads", Headers: map[string]string{}, Body: []byte(`{"args":[]}`), Gzip: marked}
	if err := writeAtomic(filepath.Join(lane, "req", "1-1-a.json"), req, 0o600); err != nil {
		t.Fatal(err)
	}
	rl.serveOnce()
	b, err := os.ReadFile(filepath.Join(lane, "res", "1-1-a.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parseRes(t *testing.T, b []byte) spoolResponse {
	t.Helper()
	var sr spoolResponse
	if err := json.Unmarshal(b, &sr); err != nil {
		t.Fatal(err)
	}
	return sr
}

// clientRead gives file to a real spoolTransport as its response and returns
// what RoundTrip returns.
func clientRead(t *testing.T, file []byte) ([]byte, int, error) {
	t.Helper()
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-c")
	tr.wait = 2 * time.Second
	go func() {
		for i := 0; i < 200; i++ {
			files, _ := filepath.Glob(filepath.Join(spool, "lane-c", "req", "*.json"))
			for _, f := range files {
				id := strings.TrimSuffix(filepath.Base(f), ".json")
				_ = os.Remove(f)
				p := filepath.Join(spool, "lane-c", "res", id+".json")
				_ = os.WriteFile(p+".tmp", file, 0o600) // atomic, like the relay
				_ = os.Rename(p+".tmp", p)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/ListNonTerminalThreads", strings.NewReader(`{"args":[]}`))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if int64(len(b)) != resp.ContentLength {
		t.Fatalf("ContentLength %d != decoded body %d", resp.ContentLength, len(b))
	}
	return b, resp.StatusCode, nil
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func fileOf(t *testing.T, sr spoolResponse) []byte {
	t.Helper()
	b, err := json.Marshal(sr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Marked request + big body: compressed file, client decodes the identical body.
// Unmarked (old client), kill switch, and small bodies stay plain.
func TestSpoolGzipNegotiationAndRoundTrip(t *testing.T) {
	big := threadRows(2000)
	small := []byte(`{"result":[]}`)
	cases := []struct {
		name    string
		env     string
		marked  bool
		body    []byte
		wantGz  bool
		wantErr bool
	}{
		{"new client, new relay, big", "", true, big, true, false},
		{"old client, new relay, big", "", false, big, false, false},
		{"marked, small", "", true, small, false, false},
		{"marked, big, kill switch", "0", true, big, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.env != "" {
				t.Setenv(EnvRelayGzip, c.env)
			}
			file := gzipRelayOnce(t, 200, c.body, c.marked)
			sr := parseRes(t, file)
			if sr.BodyGzip != c.wantGz {
				t.Fatalf("BodyGzip=%v want %v", sr.BodyGzip, c.wantGz)
			}
			if !c.wantGz && !bytes.Equal(sr.Body, c.body) {
				t.Fatal("plain body altered")
			}
			got, status, err := clientRead(t, file)
			if err != nil || status != 200 || !bytes.Equal(got, c.body) {
				t.Fatalf("client decode: status=%d err=%v equal=%v", status, err, bytes.Equal(got, c.body))
			}
		})
	}
}

// A compressed and a plain file for the same answer decode to identical bytes,
// including for an error status.
func TestSpoolGzipDecodedBytesIdenticalOnAndOff(t *testing.T) {
	big := threadRows(1500)
	for _, status := range []int{200, 500} {
		on, _, err1 := clientRead(t, gzipRelayOnce(t, status, big, true))
		t.Setenv(EnvRelayGzip, "0")
		off, st, err2 := clientRead(t, gzipRelayOnce(t, status, big, true))
		t.Setenv(EnvRelayGzip, "")
		if err1 != nil || err2 != nil || st != status || !bytes.Equal(on, off) || !bytes.Equal(on, big) {
			t.Fatalf("status %d: on/off differ: %v %v", status, err1, err2)
		}
	}
}

// New client with an OLD relay: a plain file with no body_gzip field reads as before.
func TestSpoolGzipNewClientOldRelayFile(t *testing.T) {
	body := threadRows(50)
	old, _ := json.Marshal(struct {
		Read   bool   `json:"read,omitempty"`
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}{true, 200, body})
	got, st, err := clientRead(t, old)
	if err != nil || st != 200 || !bytes.Equal(got, body) {
		t.Fatalf("old relay file: %v", err)
	}
}

// Corrupt, truncated and oversized gzip bodies are OUTCOME UNKNOWN, never an empty list.
func TestSpoolGzipBadBodiesAreMalformed(t *testing.T) {
	good := gz(t, threadRows(500))
	cases := map[string][]byte{
		"corrupt":   []byte("not gzip at all"),
		"truncated": good[:len(good)/2],
		"flipped":   append(append([]byte{}, good[:len(good)-12]...), bytes.Repeat([]byte{0xff}, 12)...),
		"oversized": gz(t, make([]byte, spoolMaxResponse+1)),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			got, _, err := clientRead(t, fileOf(t, spoolResponse{Status: 200, Body: body, BodyGzip: true}))
			if err == nil || !strings.Contains(err.Error(), "OUTCOME UNKNOWN") {
				t.Fatalf("want outcome-unknown error, got body=%d err=%v", len(got), err)
			}
		})
	}
	// exactly at the limit still decodes
	at := make([]byte, spoolMaxResponse)
	got, _, err := clientRead(t, fileOf(t, spoolResponse{Status: 200, Body: gz(t, at), BodyGzip: true}))
	if err != nil || len(got) != spoolMaxResponse {
		t.Fatalf("body at the limit must decode: %v", err)
	}
}

// publish never compresses for a response whose request carried no mark (outbox
// retry and recover-inflight build such responses), and a marked compressed read
// response keeps "read" as its first key and is swept like a plain one.
func TestSpoolGzipPublishAndSweep(t *testing.T) {
	spool := t.TempDir()
	rl := &Relay{Spool: spool, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now}
	big := threadRows(1000)
	res := filepath.Join(spool, "lane-p", "res")
	if err := os.MkdirAll(res, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rl.publish("lane-p", "plain", spoolResponse{Status: 200, Body: big, Read: true}); err != nil {
		t.Fatal(err)
	}
	if err := rl.publish("lane-p", "zipped", spoolResponse{Status: 200, Body: big, Read: true, gzipOK: true}); err != nil {
		t.Fatal(err)
	}
	pb, _ := os.ReadFile(filepath.Join(res, "plain.json"))
	zb, _ := os.ReadFile(filepath.Join(res, "zipped.json"))
	if parseRes(t, pb).BodyGzip || !parseRes(t, zb).BodyGzip {
		t.Fatal("only the marked response may be compressed")
	}
	if !bytes.HasPrefix(zb, []byte(`{"read":true,`)) {
		t.Fatalf("read must stay the first key: %.40s", zb)
	}
	old := time.Now().Add(-2 * spoolStaleAfter)
	for _, n := range []string{"plain.json", "zipped.json"} {
		_ = os.Chtimes(filepath.Join(res, n), old, old)
	}
	rl.sweep()
	for _, n := range []string{"plain.json", "zipped.json"} {
		if _, err := os.Stat(filepath.Join(res, n)); !os.IsNotExist(err) {
			t.Fatalf("%s was not swept: %v", n, err)
		}
	}
}

// recoverInflight answers a request the relay consumed before dying; that response
// is small and unmarked, so every client reads it.
func TestSpoolGzipRecoveredResponseReadableByAll(t *testing.T) {
	spool := t.TempDir()
	rl := &Relay{Spool: spool, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now}
	lane := filepath.Join(spool, "lane-r")
	for _, d := range []string{"inflight", "res"} {
		_ = os.MkdirAll(filepath.Join(lane, d), 0o700)
	}
	if err := writeAtomic(filepath.Join(lane, "inflight", "9-9-r.json"), spoolRequest{Method: "SendGuarded", Headers: map[string]string{}, Gzip: true}, 0o600); err != nil {
		t.Fatal(err)
	}
	rl.recoverInflight()
	b, err := os.ReadFile(filepath.Join(lane, "res", "9-9-r.json"))
	if err != nil {
		t.Fatal(err)
	}
	if sr := parseRes(t, b); sr.BodyGzip || sr.Status != http.StatusBadGateway {
		t.Fatalf("recovered response must be plain 502: %+v", sr)
	}
}

// The bytes written for a realistic thread list fall at least 4x; with the kill
// switch (the negative control) they do not.
func TestSpoolGzipShrinksWrittenBytes(t *testing.T) {
	body := threadRows(2500)
	t.Setenv(EnvRelayGzip, "0")
	plain := len(gzipRelayOnce(t, 200, body, true))
	t.Setenv(EnvRelayGzip, "")
	zipped := len(gzipRelayOnce(t, 200, body, true))
	t.Logf("body=%d plain file=%d gzip file=%d ratio=%.1fx", len(body), plain, zipped, float64(plain)/float64(zipped))
	if float64(plain)/float64(zipped) < 4 {
		t.Fatalf("written file shrank only %.1fx", float64(plain)/float64(zipped))
	}
	if plain < len(body) {
		t.Fatalf("negative control: kill switch must leave the file uncompressed (%d < body %d)", plain, len(body))
	}
}
