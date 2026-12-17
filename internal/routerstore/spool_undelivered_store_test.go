package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

var noticeNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// noticeRelay is a relay whose clock is fixed; its lane dirs get a 0700 failed/.
func noticeRelay(t *testing.T, lanes ...string) (*Relay, *bytes.Buffer) {
	t.Helper()
	rl, _, logs := honestRelay(t, &statusTransport{})
	rl.now = func() time.Time { return noticeNow }
	for _, l := range lanes {
		if err := os.MkdirAll(filepath.Join(rl.Spool, l, "failed"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return rl, logs
}

// restarted is a fresh relay on the same spool, as after a process restart.
func restarted(rl *Relay) (*Relay, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	n := &Relay{Spool: rl.Spool, Log: slog.New(slog.NewTextHandler(logs, nil)), now: rl.now}
	n.loadNotices()
	return n, logs
}

func noticePath(rl *Relay, lane string) string {
	return filepath.Join(rl.Spool, lane, "failed", noticeFileName)
}

func writeNoticeFile(t *testing.T, rl *Relay, lane string, mode os.FileMode, raw []byte) {
	t.Helper()
	p := noticePath(rl, lane)
	_ = os.Remove(p)
	if err := os.WriteFile(p, raw, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func noticeJSON(t *testing.T, ns ...UndeliveredNotice) []byte {
	t.Helper()
	b, err := json.Marshal(noticeFile{Notices: ns})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func goodNotice(id string, age time.Duration) UndeliveredNotice {
	return UndeliveredNotice{ID: id, Method: "SendGuarded", Status: 401, At: noticeNow.Add(-age), To: "codex-x", Title: "t " + id}
}

func TestNoticesSurviveRestartWithNoMessageContent(t *testing.T) {
	rl, _ := noticeRelay(t, "x")
	body, _ := json.Marshal(map[string]any{
		"id":   "SECRET-REQUEST-ID",
		"args": []any{map[string]string{"To": "codex-x", "Title": "ship it", "Instructions": "SECRET-BODY"}},
	})
	rl.recordUndelivered("x", "001-x", spoolRequest{Method: "SendGuarded", Body: body, Headers: map[string]string{"Authorization": "SECRET-HEADER"}}, 401)

	got, _ := restarted(rl)
	ns := got.noticesFor("x")
	if len(ns) != 1 || ns[0].ID != "001-x" || ns[0].Status != 401 || ns[0].To != "codex-x" || ns[0].Title != "ship it" || !ns[0].At.Equal(noticeNow) {
		t.Fatalf("restart lost or changed the notice: %+v", ns)
	}
	raw, err := os.ReadFile(noticePath(rl, "x"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("message content reached the notice file: %s", raw)
	}
	var shape struct {
		Notices []map[string]any `json:"notices"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil || len(shape.Notices) != 1 {
		t.Fatalf("shape: %v %s", err, raw)
	}
	for k := range shape.Notices[0] {
		switch k {
		case "id", "method", "at", "status", "to", "title":
		default:
			t.Fatalf("unexpected field %q in the notice file", k)
		}
	}
	if fi, _ := os.Stat(noticePath(rl, "x")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, want 0600", fi.Mode().Perm())
	}
	if di, _ := os.Stat(filepath.Dir(noticePath(rl, "x"))); di.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v, want 0700", di.Mode().Perm())
	}
	if exists(noticePath(rl, "x") + ".tmp") {
		t.Fatal("temp file left behind")
	}
}

func TestReloadedNoticesKeepNewest20AndExpire(t *testing.T) {
	rl, _ := noticeRelay(t, "x")
	for i := 0; i < 25; i++ {
		rl.recordUndelivered("x", fmt.Sprintf("id-%02d", i), spoolRequest{Method: "Send"}, 401)
	}
	got, _ := restarted(rl)
	ns := got.noticesFor("x")
	if len(ns) != 20 || ns[0].ID != "id-05" || ns[19].ID != "id-24" {
		t.Fatalf("want the newest 20, got %d", len(ns))
	}
	late := &Relay{Spool: rl.Spool, Log: rl.Log, now: func() time.Time { return noticeNow.Add(23 * time.Hour) }}
	late.loadNotices()
	if len(late.noticesFor("x")) != 20 {
		t.Fatal("notices must survive 23 h")
	}
	late = &Relay{Spool: rl.Spool, Log: rl.Log, now: func() time.Time { return noticeNow.Add(25 * time.Hour) }}
	late.loadNotices()
	if raw := len(late.notices["x"]); raw != 0 || len(late.noticesFor("x")) != 0 {
		t.Fatalf("notices must expire after 24 h: %d loaded", raw)
	}
}

func TestLoadDropsMalformedStaleFutureAndExcessEntries(t *testing.T) {
	rl, _ := noticeRelay(t, "x")
	in := []UndeliveredNotice{
		goodNotice("keep-1", time.Hour),
		goodNotice("stale", 25*time.Hour),
		goodNotice("future", -time.Minute),
		{ID: "", Method: "SendGuarded", Status: 401, At: noticeNow.Add(-time.Hour)},
		{ID: "no-method", Status: 401, At: noticeNow.Add(-time.Hour)},
		{ID: "bad-status", Method: "Send", Status: 0, At: noticeNow.Add(-time.Hour)},
		{ID: "no-time", Method: "Send", Status: 401},
		{ID: "esc\x1b[31m", Method: "Send", Status: 401, At: noticeNow.Add(-time.Hour), Title: strings.Repeat("é", 500), To: "a\u202eb"},
	}
	for i := 0; i < 30; i++ {
		in = append(in, goodNotice(fmt.Sprintf("many-%02d", i), time.Duration(i+2)*time.Minute))
	}
	writeNoticeFile(t, rl, "x", 0o600, noticeJSON(t, in...))
	ns, _ := restarted(rl)
	got := ns.noticesFor("x")
	if len(got) != 20 {
		t.Fatalf("want the newest 20, got %d", len(got))
	}
	for _, n := range got {
		if n.ID == "stale" || n.ID == "future" || n.ID == "" || n.ID == "no-method" || n.ID == "bad-status" || n.ID == "no-time" {
			t.Fatalf("invalid entry survived: %+v", n)
		}
		if n.ID != cleanNoticeText(n.ID) || len([]rune(n.Title)) > noticeTextMax {
			t.Fatalf("text not cleaned: %+v", n)
		}
	}
	// Short lists show each filter on its own (the cap would hide a stale entry
	// above). Read the stored list itself: noticesFor filters by age again.
	writeNoticeFile(t, rl, "x", 0o600, noticeJSON(t, in[0], in[1], in[2]))
	ns, _ = restarted(rl)
	if len(ns.notices["x"]) != 1 || ns.notices["x"][0].ID != "keep-1" {
		t.Fatalf("stale or future entry loaded: %+v", ns.notices["x"])
	}
	// A short list shows the cleaning on its own.
	writeNoticeFile(t, rl, "x", 0o600, noticeJSON(t, in[7]))
	ns, _ = restarted(rl)
	if g := ns.noticesFor("x"); len(g) != 1 || g[0].ID != "esc[31m" || g[0].To != "ab" || len([]rune(g[0].Title)) != noticeTextMax {
		t.Fatalf("cleaning: %+v", g)
	}
}

func TestLoadIgnoresUnsafeCorruptAndOversizedFiles(t *testing.T) {
	valid := func(rl *Relay) []byte { return noticeJSON(t, goodNotice("real", time.Hour)) }
	cases := []struct {
		name  string
		setup func(t *testing.T, rl *Relay)
	}{
		{"corrupt", func(t *testing.T, rl *Relay) { writeNoticeFile(t, rl, "x", 0o600, []byte(`{"notices":[`)) }},
		{"not json object", func(t *testing.T, rl *Relay) { writeNoticeFile(t, rl, "x", 0o600, []byte(`[1,2]`)) }},
		{"oversized", func(t *testing.T, rl *Relay) {
			pad := bytes.Repeat([]byte(" "), noticeFileMax+10)
			writeNoticeFile(t, rl, "x", 0o600, append(valid(rl), pad...))
		}},
		{"group readable file", func(t *testing.T, rl *Relay) { writeNoticeFile(t, rl, "x", 0o640, valid(rl)) }},
		{"world readable file", func(t *testing.T, rl *Relay) { writeNoticeFile(t, rl, "x", 0o644, valid(rl)) }},
		{"file is a directory", func(t *testing.T, rl *Relay) {
			if err := os.Mkdir(noticePath(rl, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"file is a symlink to a valid file", func(t *testing.T, rl *Relay) {
			target := filepath.Join(rl.Spool, "x", "failed", "elsewhere")
			if err := os.WriteFile(target, valid(rl), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("elsewhere", noticePath(rl, "x")); err != nil {
				t.Fatal(err)
			}
		}},
		{"file is a symlink out of failed/", func(t *testing.T, rl *Relay) {
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, valid(rl), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, noticePath(rl, "x")); err != nil {
				t.Fatal(err)
			}
		}},
		{"failed is a symlink to a lane directory holding a valid file", func(t *testing.T, rl *Relay) {
			if err := os.MkdirAll(filepath.Join(rl.Spool, "x", "real"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rl.Spool, "x", "real", noticeFileName), valid(rl), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(rl.Spool, "x", "failed")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real", filepath.Join(rl.Spool, "x", "failed")); err != nil {
				t.Fatal(err)
			}
		}},
		{"failed is group accessible", func(t *testing.T, rl *Relay) {
			writeNoticeFile(t, rl, "x", 0o600, valid(rl))
			if err := os.Chmod(filepath.Join(rl.Spool, "x", "failed"), 0o750); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rl, _ := noticeRelay(t, "x")
			tc.setup(t, rl)
			got, logs := restarted(rl)
			if n := got.noticesFor("x"); len(n) != 0 {
				t.Fatalf("an unsafe file produced notices: %+v", n)
			}
			// The relay still answers normally.
			if sr := publishedResponse(t, got, "x", "r1"); sr.Status != 200 || len(sr.Undelivered) != 0 {
				t.Fatalf("response changed: %+v", sr)
			}
			if !strings.Contains(logs.String(), "level=WARN") {
				t.Fatalf("an ignored file must be logged: %q", logs.String())
			}
		})
	}
}

// A lane directory that is a symlink to another lane must not lend that lane's
// notices (readNotices is also what loadNotices calls per lane).
func TestSymlinkedLaneDirectoryIsRefused(t *testing.T) {
	rl, _ := noticeRelay(t, "a")
	rl.recordUndelivered("a", "a-1", spoolRequest{Method: "SendGuarded"}, 401)
	if err := os.Symlink("a", filepath.Join(rl.Spool, "b")); err != nil {
		t.Fatal(err)
	}
	if _, err := rl.readNotices("b", noticeNow); err == nil {
		t.Fatal("a symlinked lane directory was followed")
	}
	got, _ := restarted(rl)
	if n := got.noticesFor("b"); len(n) != 0 {
		t.Fatalf("lane b borrowed lane a's notices: %+v", n)
	}
}

func TestNoticesStayWithTheirOwnLane(t *testing.T) {
	rl, _ := noticeRelay(t, "a", "b", "c")
	rl.recordUndelivered("a", "a-1", spoolRequest{Method: "SendGuarded"}, 401)
	rl.recordUndelivered("b", "b-1", spoolRequest{Method: "SendGuarded"}, 401)
	// c plants a link at its notice name that points at a's file.
	if err := os.Symlink("../../a/failed/"+noticeFileName, noticePath(rl, "c")); err != nil {
		t.Fatal(err)
	}
	got, _ := restarted(rl)
	for lane, want := range map[string]string{"a": "a-1", "b": "b-1"} {
		ns := got.noticesFor(lane)
		if len(ns) != 1 || ns[0].ID != want {
			t.Fatalf("lane %s: %+v", lane, ns)
		}
		sr := publishedResponse(t, got, lane, "r-"+lane)
		if len(sr.Undelivered) != 1 || sr.Undelivered[0].ID != want {
			t.Fatalf("response to %s carried %+v", lane, sr.Undelivered)
		}
	}
	if ns := got.noticesFor("c"); len(ns) != 0 {
		t.Fatalf("lane c received %+v", ns)
	}
	// Each file holds only its own lane's notices.
	for lane, other := range map[string]string{"a": "b-1", "b": "a-1"} {
		raw, _ := os.ReadFile(noticePath(rl, lane))
		if strings.Contains(string(raw), other) {
			t.Fatalf("lane %s file holds %s", lane, other)
		}
	}
}

func TestUnwritableNoticeFileDoesNotChangeAnything(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	rl, logs := noticeRelay(t, "x")
	failed := filepath.Join(rl.Spool, "x", "failed")
	if err := os.Chmod(failed, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(failed, 0o700) })
	rl.recordUndelivered("x", "001-x", spoolRequest{Method: "SendGuarded"}, 401)
	if n := rl.noticesFor("x"); len(n) != 1 {
		t.Fatalf("the in-memory notice must still exist: %+v", n)
	}
	if sr := publishedResponse(t, rl, "x", "r1"); len(sr.Undelivered) != 1 {
		t.Fatalf("response must still carry the notice: %+v", sr)
	}
	if !strings.Contains(logs.String(), "could not be saved") {
		t.Fatalf("the failed save must be logged: %q", logs.String())
	}
	if exists(noticePath(rl, "x")) {
		t.Fatal("a file appeared in an unwritable directory")
	}
	// A lane with no failed/ at all loads quietly.
	rl2, logs2 := noticeRelay(t, "y")
	_ = os.Remove(filepath.Join(rl2.Spool, "y", "failed"))
	if _, l := restarted(rl2); strings.Contains(l.String(), "WARN") || strings.Contains(logs2.String(), "ERROR") {
		t.Fatalf("a missing file is normal: %q", l.String())
	}
}

// The notice file is not a request, a response, a custody record or an envelope
// for the drain, recovery, sweep or health readers; a rewrite leaves nothing else.
func TestNoticeFileIsNotMistakenForWork(t *testing.T) {
	rl, _ := noticeRelay(t, "x")
	rl.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	rl.recordUndelivered("x", "001-x", spoolRequest{Method: "SendGuarded"}, 401)
	if err := os.WriteFile(filepath.Join(rl.Spool, "x", "failed", "001-x.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(noticePath(rl, "x"))
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(noticePath(rl, "x"), old, old)

	if n := rl.recoverInflight(); n != 0 {
		t.Fatalf("recovery counted %d", n)
	}
	rl.sweep()
	if n := rl.drainOutbox(context.Background(), "x"); n != 0 {
		t.Fatalf("drain saw %d held", n)
	}
	if n := rl.serveOnce(); n != 0 {
		t.Fatalf("serveOnce forwarded %d", n)
	}
	if h, err := SpoolOutboxHealth(rl.Spool); err != nil || len(h) != 0 {
		t.Fatalf("health: %+v %v", h, err)
	}
	after, err := os.ReadFile(noticePath(rl, "x"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("notice file changed by a reader: %v", err)
	}
	envelopes, _ := filepath.Glob(filepath.Join(rl.Spool, "x", "failed", "*.json"))
	if len(envelopes) != 1 {
		t.Fatalf("failed/ envelope count must stay 1, got %v", envelopes)
	}
	ents, _ := os.ReadDir(filepath.Join(rl.Spool, "x"))
	for _, e := range ents {
		switch e.Name() {
		case "failed", "res", "inflight":
		default:
			t.Fatalf("unexpected lane entry %q", e.Name())
		}
	}
}

// liveHeldRelay starts a real relay over spool; stop ends it and waits.
func liveHeldRelay(t *testing.T, spool, base, token string, edge http.RoundTripper) (stop func()) {
	t.Helper()
	rl := &Relay{Spool: spool, Base: base, Token: token, Client: &http.Client{Transport: edge}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rl.Serve(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("relay failed to stop")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// The held-send flow of TestHeldSendThroughRealRelayAndService, with a relay
// restart between the 401 and the lane learning of it: the new relay reloads the
// notice from disk, and the lane's re-send then delivers exactly once.
func TestHeldSendNoticeSurvivesRelayRestart(t *testing.T) {
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	plain, _, err := backend.MintHostToken("m1", "")
	if err != nil {
		t.Fatal(err)
	}
	var offset atomic.Int64
	h, err := Handler(backend, ServerOptions{Token: "boot", now: func() time.Time { return time.Now().UTC().Add(time.Duration(offset.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldBackoff := outboxRetryBackoff
	outboxRetryBackoff = 100 * time.Millisecond
	t.Cleanup(func() { outboxRetryBackoff = oldBackoff })
	edge := &liveRetryEdge{down: true, upstream: http.DefaultTransport}
	spool := t.TempDir()
	stop1 := liveHeldRelay(t, spool, srv.URL, plain, edge)

	t.Setenv("SIRSI_AGENT_ID", "claude-m1")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("HOME", t.TempDir())
	rs := NewRemoteStore("spool://"+spool, "")
	rs.host = "m1"
	TakeUndeliveredNotices()
	if _, err := rs.Inbox("claude-m1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = rs.SendGuarded(heldReq()); err == nil || !strings.Contains(err.Error(), "QUEUED_FOR_RETRY") {
		t.Fatalf("want queued error, got %v", err)
	}
	copies, _ := filepath.Glob(filepath.Join(rs.heldDir(), "*.json"))
	if len(copies) != 1 {
		t.Fatalf("want one saved copy, got %v", copies)
	}
	id := strings.TrimSuffix(filepath.Base(copies[0]), ".json")
	offset.Store(int64(2 * time.Minute))
	edge.mu.Lock()
	edge.down = false
	edge.mu.Unlock()
	rs.now = func() time.Time { return time.Now().UTC().Add(2 * time.Minute) }
	if _, err := rs.Inbox("claude-m1"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(spool, "claude-m1", "failed", noticeFileName)
	for i := 0; i < 200 && !exists(file); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if !exists(file) || !exists(filepath.Join(spool, "claude-m1", "failed", id+".json")) {
		t.Fatal("relay never parked the request and saved its notice")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatalf("notice file mode %v", fi.Mode().Perm())
	}

	// The relay restarts. The lane has not been told yet: forget anything this
	// process already collected so only the reloaded notice can tell it.
	stop1()
	undeliveredSink.mu.Lock()
	undeliveredSink.seen, undeliveredSink.pending = nil, nil
	undeliveredSink.mu.Unlock()
	offset.Store(0)
	rs.now = func() time.Time { return time.Now().UTC() }
	liveHeldRelay(t, spool, srv.URL, plain, edge)
	if _, err := rs.Inbox("claude-m1"); err != nil {
		t.Fatal(err)
	}
	ns := TakeUndeliveredNotices()
	if len(ns) != 1 || ns[0].ID != id || ns[0].Status != 401 || !ResendCandidate(ns[0]) {
		t.Fatalf("restarted relay did not report the notice: %+v (want id %s)", ns, id)
	}
	if n, _ := backend.Inbox("codex-x"); len(n) != 0 {
		t.Fatal("the restart must not deliver or re-forward the refused request")
	}
	warn, out := resend(t, rs, ns...)
	if len(warn) != 0 || !strings.Contains(out, "delivered late") {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	resend(t, rs, ns...)
	if items, err := backend.Inbox("codex-x"); err != nil || len(items) != 1 || items[0].Title != "ship it" {
		t.Fatalf("want exactly one item, got %d (%v)", len(items), err)
	}
}
