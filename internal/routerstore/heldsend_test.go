package routerstore

import (
	"context"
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

// heldEnv is the real service handler behind a gate that can stand in for the
// relay's QUEUED_FOR_RETRY answer, a refusal, or an unusable reply.
type heldEnv struct {
	t       *testing.T
	backend *SQLiteStore
	srv     *httptest.Server
	token   string
	home    string
	mode    atomic.Value // "", "hold", "refuse", "garbage"
	held    atomic.Int32
	sends   atomic.Int32 // SendGuarded calls that reached the service handler
	tries   atomic.Int32 // SendGuarded calls the gate saw while not holding
}

func newHeldEnv(t *testing.T) *heldEnv {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	plain, _, err := backend.MintHostToken("m1", "")
	if err != nil {
		t.Fatal(err)
	}
	h, err := Handler(backend, ServerOptions{Token: "boot"})
	if err != nil {
		t.Fatal(err)
	}
	e := &heldEnv{t: t, backend: backend, token: plain, home: t.TempDir()}
	e.mode.Store("")
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/v1/call/")
		if method == "SendGuarded" || method == "MaatMutate" {
			switch e.mode.Load().(string) {
			case "hold":
				n := e.held.Add(1)
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprintf(w, `{"error":{"name":"queued","message":"relay: %d-1-ab QUEUED_FOR_RETRY — held"}}`, 1000+n)
				return
			case "refuse":
				e.tries.Add(1)
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"name":"x","message":"no"}}`)
				return
			case "garbage":
				e.tries.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `<html>oops`)
				return
			}
			if method == "SendGuarded" {
				e.sends.Add(1)
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *heldEnv) lane(agent string) *RemoteStore {
	rs := NewRemoteStore(e.srv.URL, e.token)
	rs.sessionDir = filepath.Join(e.home, ".sirsi", "sessions")
	rs.host, rs.agent = "m1", agent
	return rs
}

func heldReq() SendReq {
	return SendReq{From: "claude-m1", To: "codex-x", Title: "ship it", Instructions: "do the thing"}
}

func notice(id string, status int) UndeliveredNotice {
	return UndeliveredNotice{ID: id, Method: "SendGuarded", Status: status, At: time.Now()}
}

// queue sends one SendGuarded while the gate answers QUEUED_FOR_RETRY and returns its spool id.
func (e *heldEnv) queue(rs *RemoteStore) string {
	e.t.Helper()
	e.mode.Store("hold")
	defer e.mode.Store("")
	_, _, err := rs.SendGuarded(heldReq())
	if err == nil || !strings.Contains(err.Error(), "QUEUED_FOR_RETRY") {
		e.t.Fatalf("want queued error, got %v", err)
	}
	return fmt.Sprintf("%d-1-ab", 1000+e.held.Load())
}

func (e *heldEnv) inbox() int {
	items, err := e.backend.Inbox("codex-x")
	if err != nil {
		e.t.Fatal(err)
	}
	return len(items)
}

func resend(t *testing.T, rs *RemoteStore, ns ...UndeliveredNotice) ([]UndeliveredNotice, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	warn, lines := rs.ResendHeld(ctx, ns)
	return warn, strings.Join(lines, "\n")
}

func TestHeldSendHoldExpire401ResentOnce(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	dir := rs.heldDir()
	if e.inbox() != 0 {
		t.Fatal("nothing may be delivered while held")
	}
	// A saved copy: 0700 dir, 0600 file, and no credential material in it.
	fi, err := os.Stat(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", fi.Mode().Perm())
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, id+".json"))
	rs.mu.Lock()
	secrets := []string{e.token, rs.session.ID, rs.session.Secret, "Bearer", "X-Sirsi", "Signature"}
	rs.mu.Unlock()
	for _, s := range secrets {
		if s != "" && strings.Contains(string(raw), s) {
			t.Fatalf("saved copy contains credential material %q: %s", s, raw)
		}
	}
	// The relay's 401 notice arrives (the signature expired): re-sent exactly once.
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 0 || !strings.Contains(out, "delivered late") || !strings.Contains(out, `"ship it"`) {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	if e.inbox() != 1 || e.sends.Load() != 1 {
		t.Fatalf("want exactly one delivery, inbox=%d sends=%d", e.inbox(), e.sends.Load())
	}
	// The same notice reaches every later process for 24 h: no second send, no false warning.
	warn, out = resend(t, rs, notice(id, 401))
	if len(warn) != 0 || out != "" || e.sends.Load() != 1 {
		t.Fatalf("repeat notice: warn=%v out=%q sends=%d", warn, out, e.sends.Load())
	}
}

func TestHeldSendOnly401IsResent(t *testing.T) {
	for _, st := range []int{429, 403, 400, 500, 0} {
		e := newHeldEnv(t)
		rs := e.lane("claude-m1")
		id := e.queue(rs)
		warn, out := resend(t, rs, notice(id, st))
		if len(warn) != 1 || out != "" || e.sends.Load() != 0 || e.inbox() != 0 {
			t.Fatalf("status %d: warn=%v out=%q sends=%d", st, warn, out, e.sends.Load())
		}
		if !exists(filepath.Join(rs.heldDir(), id+".json")) {
			t.Fatalf("status %d: copy must stay held", st)
		}
	}
	n := notice("1-1-ab", 401)
	n.Method = "MaatMutate"
	if ResendCandidate(n) {
		t.Fatal("only SendGuarded notices may trigger a re-send")
	}
}

func TestHeldSendSavesSendGuardedOnly(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	e.mode.Store("hold")
	err := rs.call("MaatMutate", []any{heldReq()})
	if err == nil || !strings.Contains(err.Error(), "QUEUED_FOR_RETRY") {
		t.Fatalf("want queued error, got %v", err)
	}
	if ents, _ := os.ReadDir(rs.heldDir()); len(ents) != 0 {
		t.Fatalf("a non-SendGuarded method must not be saved: %v", ents)
	}
}

func TestHeldSendOtherAgentsCopyIsNeverSent(t *testing.T) {
	e := newHeldEnv(t)
	other := e.lane("codex-y")
	id := e.queue(other) // lives in codex-y's directory
	me := e.lane("claude-m1")
	if warn, _ := resend(t, me, notice(id, 401)); len(warn) != 1 || e.sends.Load() != 0 {
		t.Fatalf("a notice must not reach another lane's copy: warn=%v sends=%d", warn, e.sends.Load())
	}
	if !exists(filepath.Join(other.heldDir(), id+".json")) {
		t.Fatal("the other lane's copy must be untouched")
	}
	// Even a copy planted in this lane's own directory is not sent if it names another agent.
	planted := heldSend{ID: "7-7-ab", Agent: "codex-y", Saved: time.Now(), Req: heldReq()}
	if err := os.MkdirAll(me.heldDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(me.heldDir(), planted.ID+".json"), planted, 0o600); err != nil {
		t.Fatal(err)
	}
	if warn, _ := resend(t, me, notice(planted.ID, 401)); len(warn) != 1 || e.sends.Load() != 0 {
		t.Fatalf("planted copy was sent: warn=%v sends=%d", warn, e.sends.Load())
	}
}

func TestHeldSendConcurrentProcessesSendOnce(t *testing.T) {
	e := newHeldEnv(t)
	id := e.queue(e.lane("claude-m1"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resend(t, e.lane("claude-m1"), notice(id, 401))
		}()
	}
	wg.Wait()
	if e.sends.Load() != 1 || e.inbox() != 1 {
		t.Fatalf("want exactly one send, sends=%d inbox=%d", e.sends.Load(), e.inbox())
	}
}

func TestHeldSendCrashAfterClaimIsNeverAutoSent(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	base := filepath.Join(rs.heldDir(), id)
	if err := os.Rename(base+".json", base+".claimed"); err != nil { // the state a crash leaves
		t.Fatal(err)
	}
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 1 || e.sends.Load() != 0 || !strings.Contains(out, "already claimed") {
		t.Fatalf("warn=%v out=%q sends=%d", warn, out, e.sends.Load())
	}
}

func TestHeldSendQueuedAgainStaysRecoverable(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	e.mode.Store("hold") // router down again
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 0 || !strings.Contains(out, "unreachable again") {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	ents, _ := os.ReadDir(rs.heldDir())
	var held []string
	for _, en := range ents {
		if strings.HasSuffix(en.Name(), ".json") {
			held = append(held, en.Name())
		}
	}
	if len(held) != 1 || held[0] == id+".json" {
		t.Fatalf("want one new held copy under the new id, got %v", held)
	}
	// The original notice repeating must not re-send it; the new id can be re-sent later.
	e.mode.Store("")
	resend(t, rs, notice(id, 401))
	if e.sends.Load() != 0 {
		t.Fatal("old id re-sent")
	}
	warn, _ = resend(t, rs, notice(strings.TrimSuffix(held[0], ".json"), 401))
	if len(warn) != 0 || e.sends.Load() != 1 || e.inbox() != 1 {
		t.Fatalf("new id not delivered: warn=%v sends=%d", warn, e.sends.Load())
	}
}

func TestHeldSendUnknownOutcomeIsNeverRetried(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	e.mode.Store("garbage")
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 1 || !strings.Contains(out, "OUTCOME UNKNOWN") || !strings.Contains(out, "check before sending again") {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	if !exists(filepath.Join(rs.heldDir(), id+".claimed")) {
		t.Fatal("claimed copy must be kept")
	}
	resend(t, rs, notice(id, 401))
	if e.tries.Load() != 1 {
		t.Fatalf("unknown outcome was retried: %d attempts", e.tries.Load())
	}
}

func TestHeldSendRefusalKeepsWarningAndDoesNotLoop(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	e.mode.Store("refuse")
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 1 || !strings.Contains(out, "refused") {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	resend(t, rs, notice(id, 401))
	if e.tries.Load() != 1 || !exists(filepath.Join(rs.heldDir(), id+".refused")) {
		t.Fatalf("refused copy was retried or lost: tries=%d", e.tries.Load())
	}
}

func TestHeldSendOlderThan24hIsNotSent(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	// Age by the saved time, not the file mtime (sweep would delete a 25 h old .json first).
	h := heldSend{ID: id, Agent: "claude-m1", Saved: time.Now().Add(-25 * time.Hour), Req: heldReq()}
	if err := writeAtomic(filepath.Join(rs.heldDir(), id+".json"), h, 0o600); err != nil {
		t.Fatal(err)
	}
	warn, out := resend(t, rs, notice(id, 401))
	if len(warn) != 1 || !strings.Contains(out, "older than") || e.sends.Load() != 0 {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	if !exists(filepath.Join(rs.heldDir(), id+".expired")) {
		t.Fatal("expired copy must be set aside")
	}
}

func TestHeldSendDeliveredOnOrdinaryRetryIsNeverSentAndIsSwept(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs) // relay delivered it on its own retry: no notice ever comes
	if warn, out := resend(t, rs); len(warn) != 0 || out != "" || e.sends.Load() != 0 {
		t.Fatal("no notice must mean no re-send")
	}
	if warn, _ := resend(t, rs, notice("9-9-ab", 401)); len(warn) != 1 || e.sends.Load() != 0 {
		t.Fatal("an unrelated notice must not send this copy")
	}
	sweepHeld(rs.heldDir(), time.Now().Add(25*time.Hour))
	if exists(filepath.Join(rs.heldDir(), id+".json")) {
		t.Fatal("stale held copy must be swept")
	}
}

func TestHeldSendCopiesAreBounded(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	for i := 0; i < heldMax+5; i++ {
		e.queue(rs)
	}
	if ents, _ := os.ReadDir(rs.heldDir()); len(ents) != heldMax {
		t.Fatalf("want %d copies kept, got %d", heldMax, len(ents))
	}
}

func TestHeldSendSaveFailureBehavesAsBefore(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	// A regular file where the held-sends directory belongs: saving must fail, the call must not.
	if err := os.MkdirAll(filepath.Join(e.home, ".sirsi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.home, ".sirsi", "held-sends"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.mode.Store("hold")
	_, _, err := rs.SendGuarded(heldReq())
	if err == nil || !strings.Contains(err.Error(), "QUEUED_FOR_RETRY") || strings.Contains(err.Error(), "copy is kept") {
		t.Fatalf("no copy saved: want today's queued text without the promise, got %v", err)
	}
}

// The error tells the lane not to send again, only when a copy was really saved.
func TestHeldSendErrorSaysCopyIsKept(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	e.mode.Store("hold")
	_, _, err := rs.SendGuarded(heldReq())
	if err == nil {
		t.Fatal("want queued error")
	}
	for _, want := range []string{"QUEUED_FOR_RETRY", "relay: 1001-1-ab ", "A copy is kept", "pull, send or task list", "do not send it again right away", "may be no report at all", "forgets reports when it restarts", "check whether the recipient has it"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "SIRSI_UNDELIVERED_NOTICE") {
		t.Fatalf("opt-out text without the opt-out: %v", err)
	}
	t.Setenv("SIRSI_UNDELIVERED_NOTICE", "0")
	_, _, err = rs.SendGuarded(heldReq())
	if err == nil || !strings.Contains(err.Error(), "does not run in a process with SIRSI_UNDELIVERED_NOTICE=0") {
		t.Fatalf("opt-out must be stated: %v", err)
	}
}

// If the .json cannot be removed after the claim, nothing is sent and the
// .claimed stays, even through a cap eviction.
func TestHeldSendFailedRemoveAfterClaimDoesNotSend(t *testing.T) {
	e := newHeldEnv(t)
	rs := e.lane("claude-m1")
	id := e.queue(rs)
	old := removeHeld
	removeHeld = func(p string) error { return fmt.Errorf("injected: %s", p) }
	t.Cleanup(func() { removeHeld = old })
	warn, out := resend(t, rs, notice(id, 401))
	removeHeld = old
	base := filepath.Join(rs.heldDir(), id)
	if len(warn) != 1 || e.sends.Load() != 0 || !strings.Contains(out, "not re-sent") || !exists(base+".claimed") || !exists(base+".json") {
		t.Fatalf("warn=%v out=%q sends=%d", warn, out, e.sends.Load())
	}
	// Cap pressure from many held copies must not evict the claimed record.
	for i := 0; i < 30; i++ {
		if err := writeAtomic(filepath.Join(rs.heldDir(), fmt.Sprintf("%d-9-ab.json", i)), heldSend{}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sweepHeld(rs.heldDir(), time.Now())
	if !exists(base + ".claimed") {
		t.Fatal("claimed record evicted while its .json existed")
	}
	// And a later notice still does not send it.
	resend(t, rs, notice(id, 401))
	if e.sends.Load() != 0 {
		t.Fatal("sent after a failed claim")
	}
}

// Over the cap, a held .json goes first; .claimed and .done survive; the count stays bounded.
func TestHeldSendCapEvictsSafestFirst(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		_ = os.Chtimes(p, ts, ts)
	}
	mk("1-1-aa.claimed", 3*time.Hour) // oldest of all
	mk("2-1-aa.done", 2*time.Hour)
	mk("3-1-aa.refused", time.Hour)
	for i := 0; i < 20; i++ {
		mk(fmt.Sprintf("%d-2-aa.json", 10+i), time.Duration(i)*time.Minute)
	}
	sweepHeld(dir, time.Now())
	ents, _ := os.ReadDir(dir)
	if len(ents) != heldMax {
		t.Fatalf("want %d files, got %d", heldMax, len(ents))
	}
	for _, n := range []string{"1-1-aa.claimed", "2-1-aa.done", "3-1-aa.refused"} {
		if !exists(filepath.Join(dir, n)) {
			t.Fatalf("%s evicted while held copies remained", n)
		}
	}
	// A claimed record has its own age limit (7 days) when no .json remains.
	mk("4-1-aa.claimed", 8*24*time.Hour)
	mk("5-1-aa.claimed", 8*24*time.Hour)
	mk("5-1-aa.json", time.Minute)
	sweepHeld(dir, time.Now())
	if exists(filepath.Join(dir, "4-1-aa.claimed")) || !exists(filepath.Join(dir, "5-1-aa.claimed")) {
		t.Fatal("claimed age limit must apply only without its .json")
	}
}

// Real Relay, real service handler, injected service clock: unreachable service,
// queued answer, copy saved, signature expires, service back, relay retry gets
// 401, notice rides the next response, one re-send, exactly one item.
func TestHeldSendThroughRealRelayAndService(t *testing.T) {
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	plain, _, err := backend.MintHostToken("m1", "")
	if err != nil {
		t.Fatal(err)
	}
	var offset atomic.Int64 // injected service clock offset, ns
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
	rl := &Relay{Spool: spool, Base: srv.URL, Token: plain, Client: &http.Client{Transport: edge}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rl.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("relay failed to stop")
		}
	})

	t.Setenv("SIRSI_AGENT_ID", "claude-m1")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("HOME", t.TempDir())
	rs := NewRemoteStore("spool://"+spool, "")
	rs.host = "m1"
	TakeUndeliveredNotices()
	if _, err := rs.Inbox("claude-m1"); err != nil { // session minted while the service is reachable
		t.Fatal(err)
	}
	// Service unreachable for SendGuarded: held, copy saved.
	_, _, err = rs.SendGuarded(heldReq())
	if err == nil || !strings.Contains(err.Error(), "QUEUED_FOR_RETRY") || !strings.Contains(err.Error(), "do not send it again") {
		t.Fatalf("want queued error with the kept-copy note, got %v", err)
	}
	copies, _ := filepath.Glob(filepath.Join(rs.heldDir(), "*.json"))
	if len(copies) != 1 {
		t.Fatalf("want one saved copy, got %v", copies)
	}
	id := strings.TrimSuffix(filepath.Base(copies[0]), ".json")
	// The service comes back more than 60 s later (its clock): the held signature is stale.
	offset.Store(int64(2 * time.Minute))
	edge.mu.Lock()
	edge.down = false
	edge.mu.Unlock()
	// Any request wakes the lane worker, whose drain retries the held one. The
	// lane signs this wake-up call on the service's clock so it is fresh; the held
	// one, signed two minutes earlier, is not.
	rs.now = func() time.Time { return time.Now().UTC().Add(2 * time.Minute) }
	if _, err := rs.Inbox("claude-m1"); err != nil {
		t.Fatal(err)
	}
	ns := TakeUndeliveredNotices()
	failed := filepath.Join(spool, "claude-m1", "failed", id+".json")
	for i := 0; i < 200 && !exists(failed); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if !exists(failed) {
		t.Fatal("relay never parked the expired request (no 401)")
	}
	if n, _ := backend.Inbox("codex-x"); len(n) != 0 {
		t.Fatal("the expired request must not have been delivered")
	}
	// Clocks agree again; the next response to this lane carries the notice.
	offset.Store(0)
	rs.now = func() time.Time { return time.Now().UTC() }
	if _, err := rs.Inbox("claude-m1"); err != nil {
		t.Fatal(err)
	}
	ns = append(ns, TakeUndeliveredNotices()...)
	if len(ns) != 1 || ns[0].ID != id || ns[0].Status != 401 || !ResendCandidate(ns[0]) {
		t.Fatalf("notice: %+v (want id %s, 401)", ns, id)
	}
	warn, out := resend(t, rs, ns...)
	if len(warn) != 0 || !strings.Contains(out, "delivered late") {
		t.Fatalf("warn=%v out=%q", warn, out)
	}
	items, err := backend.Inbox("codex-x")
	if err != nil || len(items) != 1 || items[0].Title != "ship it" {
		t.Fatalf("want exactly one item, got %d (%v)", len(items), err)
	}
	// A repeat of the notice sends nothing more.
	resend(t, rs, ns...)
	if items, _ := backend.Inbox("codex-x"); len(items) != 1 {
		t.Fatalf("second send: %d items", len(items))
	}
}
