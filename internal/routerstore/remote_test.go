package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// remoteHarness serves a real backend store over httptest and returns a
// RemoteStore pointed at it. Whatever backend the shared helpers pick
// (SQLite, or Postgres under SIRSI_TEST_PG_DSN) is what the wire wraps.
func remoteHarness(t *testing.T) (Store, *RemoteStore) {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	h, err := Handler(backend, ServerOptions{Token: "t0k", MaxWait: 3 * time.Second})
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rs := NewRemoteStore(srv.URL, "t0k")
	rs.sessionDir = "" // never touch ~/.sirsi/sessions from a test
	return backend, rs
}

func TestRemoteRoundTripsAClaimLifecycle(t *testing.T) {
	backend, rs := remoteHarness(t)

	id, err := rs.Send("claude-a", "claude-b", "hello", "proposal", "do the thing")
	if err != nil {
		t.Fatalf("Send over the wire: %v", err)
	}
	items, err := rs.Inbox("claude-b")
	if err != nil || len(items) != 1 || items[0].ID != id {
		t.Fatalf("Inbox over the wire: items=%v err=%v", items, err)
	}
	lease, err := rs.ClaimNext("claude-b", time.Minute)
	if err != nil || lease == nil || lease.ItemID != id {
		t.Fatalf("ClaimNext over the wire: lease=%v err=%v", lease, err)
	}
	if cerr := rs.Complete(id, lease.Token, "done"); cerr != nil {
		t.Fatalf("Complete over the wire: %v", cerr)
	}
	// The backend, not a mirror, holds the truth.
	got, err := backend.Get(id)
	if err != nil || got.Status == "open" {
		t.Fatalf("backend state after remote Complete: %+v err=%v", got, err)
	}
}

func TestRemoteClaimItemSelectsOnlyItsNamedRecipientWork(t *testing.T) {
	backend, rs := remoteHarness(t)
	older, err := rs.Send("sender", "gemma-pantheon", "older", "review", "older inbox work")
	if err != nil {
		t.Fatal(err)
	}
	target, err := rs.Send("sender", "gemma-pantheon", "target", "review", "bounded qualification")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Send("sender", "other-agent", "foreign", "review", "not visible"); err != nil {
		t.Fatal(err)
	}
	lease, err := rs.ClaimItem("gemma-pantheon", target, time.Minute)
	if err != nil || lease == nil || lease.ItemID != target {
		t.Fatalf("ClaimItem exact target: lease=%+v err=%v", lease, err)
	}
	old, err := backend.Get(older)
	if err != nil || old.Status != StatusOpen {
		t.Fatalf("older inbox work was claimed by exact selection: item=%+v err=%v", old, err)
	}
	if _, err := rs.ClaimItem("gemma-pantheon", "missing-or-foreign", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("exact claim must not disclose or claim a foreign/missing item: %v", err)
	}
}

func TestRemoteSentinelErrorsSurviveTheWire(t *testing.T) {
	_, rs := remoteHarness(t)
	if _, err := rs.ClaimNext("nobody", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("want errors.Is(ErrNoWork) across HTTP, got %v", err)
	}
	if _, err := rs.Get("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want errors.Is(ErrNotFound) across HTTP, got %v", err)
	}
}

func TestRemoteLocalExportHonorsPerCallAndParentCancellation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		perCall    time.Duration
		parentWait time.Duration
		cancel     bool
	}{
		{name: "per-call ceiling", perCall: 200 * time.Millisecond, parentWait: time.Second},
		{name: "earlier parent deadline", perCall: time.Second, parentWait: 200 * time.Millisecond},
		{name: "parent cancellation", perCall: time.Second, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
			t.Cleanup(func() { _ = backend.Close() })
			h, err := Handler(backend, ServerOptions{Token: "t0k"})
			if err != nil {
				t.Fatalf("Handler: %v", err)
			}
			getStarted := make(chan struct{}, 1)
			getHandlerDone := make(chan struct{})
			releaseGetHandler := make(chan struct{})
			var gets, sends, exports atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch filepath.Base(r.URL.Path) {
				case "Get":
					defer close(getHandlerDone)
					_, drainErr := io.Copy(io.Discard, r.Body)
					closeErr := r.Body.Close()
					if drainErr != nil {
						t.Errorf("drain stalled Get request body: %v", drainErr)
						return
					}
					if closeErr != nil {
						t.Errorf("close stalled Get request body: %v", closeErr)
						return
					}
					gets.Add(1)
					select {
					case getStarted <- struct{}{}:
					default:
					}
					select {
					case <-r.Context().Done():
					case <-releaseGetHandler:
					}
					return
				case "SendGuarded":
					sends.Add(1)
				case "ExportItem":
					exports.Add(1)
				}
				h.ServeHTTP(w, r)
			}))
			t.Cleanup(func() {
				close(releaseGetHandler)
				server.Close()
			})
			rs := NewMemoryOnlyRemoteStore(server.URL, "t0k")
			// Seed directly in the isolated backend; only the projection path is
			// under test, and the sender is authorized to read this item.
			id, _, err := backend.SendGuarded(SendReq{From: rs.agent, To: "recipient", Title: "bounded projection", Instructions: "fixture"})
			if err != nil {
				t.Fatalf("seed committed item: %v", err)
			}
			if _, err := rs.ensureSession(context.Background()); err != nil {
				t.Fatalf("prepare authenticated session: %v", err)
			}
			rs.perCall = tc.perCall

			parentCtx := context.Background()
			var cancel context.CancelFunc
			if tc.cancel {
				parentCtx, cancel = context.WithCancel(parentCtx)
			} else {
				parentCtx, cancel = context.WithTimeout(parentCtx, tc.parentWait)
			}
			defer cancel()
			itemsDir := filepath.Join(t.TempDir(), "items")
			result := make(chan error, 1)
			started := time.Now()
			go func() {
				_, exportErr := rs.ExportItemLocalContext(parentCtx, itemsDir, id)
				result <- exportErr
			}()
			select {
			case <-getStarted:
			case <-time.After(1500 * time.Millisecond):
				cancel()
				t.Fatal("export did not reach the stalled authenticated Get")
			}
			if tc.cancel {
				cancel()
			}
			var exportErr error
			select {
			case exportErr = <-result:
			case <-time.After(time.Second):
				cancel()
				t.Fatal("bounded export did not return after its context ended")
			}
			select {
			case <-getHandlerDone:
			case <-time.After(time.Second):
				t.Fatal("stalled Get handler did not exit after the client request was canceled")
			}
			if tc.cancel {
				if !errors.Is(exportErr, context.Canceled) {
					t.Fatalf("parent cancellation error = %v, want context.Canceled", exportErr)
				}
			} else {
				if !errors.Is(exportErr, context.DeadlineExceeded) {
					t.Fatalf("deadline error = %v, want context.DeadlineExceeded", exportErr)
				}
				if elapsed := time.Since(started); elapsed >= 800*time.Millisecond {
					t.Fatalf("per-call budget took %v, want well below the parent deadline", elapsed)
				}
			}
			if gets.Load() != 1 || sends.Load() != 0 || exports.Load() != 0 {
				t.Fatalf("projection RPC counts: Get=%d SendGuarded=%d ExportItem=%d", gets.Load(), sends.Load(), exports.Load())
			}
			if _, err := os.Stat(filepath.Join(itemsDir, id+".md")); !os.IsNotExist(err) {
				t.Fatalf("canceled projection wrote an audit file: stat err=%v", err)
			}
			if item, err := backend.Get(id); err != nil || item.ID != id {
				t.Fatalf("stalled projection changed the canonical row: item=%+v err=%v", item, err)
			}
		})
	}
}

func TestRemoteWaitIsALongPollThatWakesOnSend(t *testing.T) {
	_, rs := remoteHarness(t)
	done := make(chan bool, 1)
	go func() {
		woke, err := rs.Wait(t.Context(), "claude-w", 2*time.Second)
		done <- woke && err == nil
	}()
	time.Sleep(150 * time.Millisecond)
	// SendGuarded is the production send (dispatch.Facade); it is the path that
	// notifies in-process waiters. Plain Send is the legacy import path.
	if _, _, err := rs.SendGuarded(SendReq{From: "x", To: "claude-w", Title: "wake", Type: "proposal", Instructions: "..."}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("Wait returned without waking")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not return after a Send")
	}
}

func TestRemoteRejectsBadTokenAndUnknownMethod(t *testing.T) {
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	h, err := Handler(backend, ServerOptions{Token: "right"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	wrong := NewRemoteStore(srv.URL, "wrong")
	wrong.sessionDir = ""
	if _, ierr := wrong.Inbox("a"); ierr == nil {
		t.Fatal("wrong token must be refused")
	}
	resp, err := http.Post(srv.URL+"/v1/call/NoSuchMethod", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated unknown method: want 401 before lookup, got %d", resp.StatusCode)
	}
	if _, err := Handler(backend, ServerOptions{}); err == nil {
		t.Fatal("Handler must refuse to serve without a token")
	}
}

// Every sentinel the package exports must be in the wire table, or a client
// loses errors.Is on it silently. Pins the closed set in remote.go.
func TestSentinelsRoundTrip(t *testing.T) {
	all := []error{ErrTaskResumeInput, ErrTaskResumeRefused, ErrInvalidInput, ErrLegacyThreadWriter, ErrRetirementIndexMissing, ErrTaskYieldRefused, ErrNotComplete, ErrBreakerOpen, ErrOverQuota, ErrRecipientSaturated, ErrIdentifierTaken, ErrNoWork, ErrLanePaused,
		ErrNoClaimableTask, ErrLeaseInvalid, ErrLeaseHeld, ErrTerminal, ErrBudgetExceeded, ErrReasonRequired,
		ErrIncompleteEvidence, ErrNotFound, ErrAlreadyClosed, ErrConcurrentTaskUpdate, ErrTaskExists,
		ErrSessionUnknown, ErrSessionRevoked, ErrNotOwner, ErrTokenUnknown, ErrTokenRevoked, ErrHostMismatch, ErrServiceUnavailable, ErrUnregistered, ErrThreadUnknown, ErrThreadAuthority, ErrWorkerAnswers, ErrLanePinMismatch, ErrReceiptInvalid, ErrReceiptUnverifiable, schedule.ErrWaiterFirst, schedule.ErrReservationRefused, schedule.ErrNotQueued}
	if len(all) != len(sentinelErrors) {
		t.Fatalf("sentinel table has %d entries, package exports %d", len(sentinelErrors), len(all))
	}
	for _, e := range all {
		if sentinelName(e) == "" {
			t.Fatalf("sentinel %v missing from the wire table", e)
		}
	}
}

// The Rule of Ra CLI identity hook (ADR-062 20b.2): when the environment
// carries no agent/thread, NewRemoteStore fills them from IdentityHook; the
// environment always wins; each field falls back independently.
func TestIdentityHookFillsAgentAndThreadWhenEnvUnset(t *testing.T) {
	prev := IdentityHook
	t.Cleanup(func() { IdentityHook = prev })
	IdentityHook = func() (string, string) { return "ra", "thr-abc" }

	// env unset → hook supplies both.
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	rs := NewRemoteStore("https://x", "t")
	if rs.agent != "ra" || rs.threadID != "thr-abc" {
		t.Fatalf("hook must fill both when env is empty: agent=%q thread=%q", rs.agent, rs.threadID)
	}

	// env wins for both.
	t.Setenv("SIRSI_AGENT_ID", "claude-io")
	t.Setenv("SIRSI_THREAD_ID", "thr-env")
	rs = NewRemoteStore("https://x", "t")
	if rs.agent != "claude-io" || rs.threadID != "thr-env" {
		t.Fatalf("env must win: agent=%q thread=%q", rs.agent, rs.threadID)
	}

	// coherence (SSA #731): a FOREIGN env agent must NOT inherit the marker's
	// thread (which names a different agent) — that would be an incoherent
	// (claude-io, ra's thread) pair. Left threadless until it supplies its own.
	t.Setenv("SIRSI_AGENT_ID", "claude-io")
	t.Setenv("SIRSI_THREAD_ID", "")
	rs = NewRemoteStore("https://x", "t")
	if rs.agent != "claude-io" || rs.threadID != "" {
		t.Fatalf("foreign env agent must stay threadless, not borrow the marker thread: agent=%q thread=%q", rs.agent, rs.threadID)
	}

	// but when the env agent AGREES with the marker agent, the thread is adopted.
	IdentityHook = func() (string, string) { return "claude-io", "thr-io" }
	t.Setenv("SIRSI_AGENT_ID", "claude-io")
	t.Setenv("SIRSI_THREAD_ID", "")
	rs = NewRemoteStore("https://x", "t")
	if rs.agent != "claude-io" || rs.threadID != "thr-io" {
		t.Fatalf("matching agent must adopt the marker thread: agent=%q thread=%q", rs.agent, rs.threadID)
	}
	// the session's own registered thread (same agent) beats an inherited env
	// thread: a dispatched child's env carries the dispatcher binding.
	IdentityHook = func() (string, string) { return "ra", "thr-abc" }
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "thr-dispatcher")
	rs = NewRemoteStore("https://x", "t")
	if rs.agent != "ra" || rs.threadID != "thr-abc" {
		t.Fatalf("own registered thread must beat the inherited env thread: agent=%q thread=%q", rs.agent, rs.threadID)
	}
	// a marker naming a different agent never replaces the env thread.
	t.Setenv("SIRSI_AGENT_ID", "claude-io")
	rs = NewRemoteStore("https://x", "t")
	if rs.agent != "claude-io" || rs.threadID != "thr-dispatcher" {
		t.Fatalf("foreign-agent marker must not override env thread: agent=%q thread=%q", rs.agent, rs.threadID)
	}

	// no hook installed → env-only, host fallback for agent, empty thread.
	// SIRSI_ROUTER_AGENT must be cleared too: NewRemoteStore falls back to it
	// before the hostname (the dispatch-contract fallback, TestAgentIDFallsBackToDispatchContract),
	// so a real dispatched worker's own exported SIRSI_ROUTER_AGENT leaks into
	// this "neither set" case otherwise and this assertion flakes outside CI.
	IdentityHook = nil
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("SIRSI_ROUTER_AGENT", "")
	rs = NewRemoteStore("https://x", "t")
	host, _ := os.Hostname()
	if rs.agent != host || rs.threadID != "" {
		t.Fatalf("without a hook, env-only: agent=%q (want host %q) thread=%q", rs.agent, host, rs.threadID)
	}
}

// The CLIENT per-call context must exceed the 30s spool wait, or it cancels a
// spool round-trip before the relay can answer; the old 5s also canceled a warm
// ~3-4s full-ledger read outright (SSA 2026-09-11). This is a client-side
// budget. ListAll's server-side QueryContext (rs-26) is a separate, independent
// bound enforced by serve.go's own per-request deadline — see
// TestServerListAllDeadlineEndsAnInFlightRead below.
func TestPerCallTimeoutExceedsSpoolWait(t *testing.T) {
	rs := NewRemoteStore("https://x", "t")
	st := newSpoolTransport(t.TempDir(), "a")
	if rs.perCall <= st.wait {
		t.Fatalf("client perCall %v must exceed the spool wait %v", rs.perCall, st.wait)
	}
	// And a comfortable ceiling for a slow warm read (was 5s, which canceled a 4s read).
	if rs.perCall < 20*time.Second {
		t.Fatalf("client perCall %v is too tight for a large ledger read", rs.perCall)
	}
}

// TestRemoteListAllSessionMintRacesCallerContext (SSA review, PR #746/#748): a
// caller's ctx must bound session acquisition, not just the eventual
// ListAll RPC. Before this fix, ensureSession/callUnsigned built their own
// context.Background(), so an already-canceled caller ctx still let
// MintSession run to completion against a slow/unresponsive server instead of
// failing fast. A plain fast local httptest server can't distinguish "ctx
// honored" from "ctx ignored" — both return near-instantly — so the mint
// route is deliberately delayed (mintDelay = 1s). rs.perCall is set LARGER
// than mintDelay (5s) so the client's OWN generic call budget cannot be what
// cuts the mint off first — that would pass for the wrong reason. Only a
// canceled ctx that is ACTUALLY wired into the mint's HTTP request aborts
// before mintDelay elapses; the assertion threshold (200ms) is far below both.
func TestRemoteListAllSessionMintRacesCallerContext(t *testing.T) {
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	real, err := Handler(backend, ServerOptions{Token: "t0k", MaxWait: time.Second})
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	const mintDelay = 1 * time.Second
	slowMint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "MintSession") {
			time.Sleep(mintDelay)
		}
		real.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(slowMint)
	t.Cleanup(srv.Close)
	rs := NewRemoteStore(srv.URL, "t0k")
	rs.sessionDir = ""           // no cached session — ListAll must mint
	rs.perCall = 5 * time.Second // longer than mintDelay: a ctx-ignoring mint would ride this out, not its own short budget

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err = rs.ListAll(ctx)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("ListAll(canceled ctx) with no cached session = nil error, want a context error from the mint path")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("ListAll(canceled ctx) took %v against a %v-delayed mint endpoint — session mint is not bound to the caller's ctx (SSA PR #746 finding)", elapsed, mintDelay)
	}
}

// TestServerListAllDeadlineEndsAnInFlightRead proves the SERVER actually
// terminates an in-flight ListAll read at its own deadline (rs-26) — not
// merely that QueryContext receives an already-expired ctx before starting
// (TestListAllHonorsContext covers that narrower claim). This closes SSA's
// review of the first version of this test (PR #748): the earlier version
// only checked "err != nil" and an elapsed-time ceiling, which a fast
// unrelated failure (a mint/auth/query error with no in-flight read at all)
// would also satisfy — not a proof the read had actually started.
//
// scanRowHook is a synchronous time.Sleep, NOT itself context-aware — it
// cannot be interrupted mid-sleep. database/sql's own ctx-cancellation only
// takes effect at the NEXT iterator boundary (the next Rows.Next()/Scan)
// after ctx.Done() fires, so cancellation is bounded by one hook cycle past
// the deadline, not instantaneous. The elapsed-time assertion reflects that:
// bounded by roughly one hookSleep beyond callTimeout, nowhere near the sum
// of all rows' hook sleeps (which is what an uncancelled read would take).
func TestServerListAllDeadlineEndsAnInFlightRead(t *testing.T) {
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	for i := 0; i < 3; i++ {
		// Distinct titles: Send's id is second-resolution timestamp + slugified
		// args, so identical calls within the same second collide and upsert
		// over each other — three "row" sends would silently collapse to one.
		if _, err := backend.Send("a", "b", fmt.Sprintf("row-%d", i), "review", "x"); err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	const callTimeout = 40 * time.Millisecond
	const hookSleep = 200 * time.Millisecond // >> callTimeout, so the deadline fires mid-sleep on row 1
	h, err := Handler(backend, ServerOptions{Token: "t0k", CallTimeout: callTimeout, MaxWait: time.Second})
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rs := NewRemoteStore(srv.URL, "t0k")
	rs.sessionDir = ""
	rs.perCall = 5 * time.Second // client budget stays generous; the SERVER deadline is what's under test

	var hookCalls atomic.Int32
	scanRowHook = func() { hookCalls.Add(1); time.Sleep(hookSleep) }
	t.Cleanup(func() { scanRowHook = nil })

	start := time.Now()
	_, err = rs.ListAll(context.Background())
	elapsed := time.Since(start)

	// Proof the read had actually STARTED before the deadline ended it: the
	// hook must have fired (rows.Next() returned at least one row) — a fast
	// failure before any row is read (bad session, bad query) would leave
	// this at zero and prove nothing about in-flight cancellation.
	if hookCalls.Load() == 0 {
		t.Fatal("scanRowHook never ran — the read never started, so this proves nothing about cutting off an IN-FLIGHT read")
	}
	if err == nil {
		t.Fatal("ListAll over a server read that outlives CallTimeout = nil error, want the server deadline to end it")
	}
	// The specific failure mode, not just "some error": a context deadline
	// (surfaced as plain text over the wire by writeCallErr, since it is not
	// a registered sentinel — see sentinelErrors in remote.go).
	if !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("ListAll error = %v, want it to name a context deadline, not an unrelated failure", err)
	}
	// Bounded by roughly one hook cycle past the deadline (cancellation takes
	// effect at the next iterator boundary, not mid-sleep) — NOT anywhere near
	// scanning all 3 rows uncancelled (3*hookSleep = 600ms).
	if elapsed > hookSleep+150*time.Millisecond {
		t.Fatalf("ListAll took %v — wanted roughly one hook cycle (%v) past the %v deadline, not the full %v of an uncancelled 3-row scan", elapsed, hookSleep, callTimeout, 3*hookSleep)
	}

	// The server-side connection must be released, not stuck mid-transaction —
	// prove it by making an ordinary, un-delayed call succeed right after.
	scanRowHook = nil
	items, err := rs.ListAll(context.Background())
	if err != nil {
		t.Fatalf("ListAll after the canceled read failed: %v — the prior cancellation may have left the connection unusable", err)
	}
	if len(items) != 3 {
		t.Fatalf("post-cancellation ListAll returned %d items, want 3 (backend state must be intact too)", len(items))
	}
}

// Losing caller binding is not permission to borrow whichever same-agent
// conversation last wrote the shared cache. Native provider markers must resolve
// the real thread; missing identity cannot be repaired by choosing a cache owner.
func TestThreadlessInvocationCannotBorrowThreadBoundSession(t *testing.T) {
	dir := t.TempDir()
	rs := NewRemoteStore("http://127.0.0.1:1", "t0k") // unreachable: any mint fails
	rs.sessionDir, rs.agent = dir, "codex-x"
	cached := Session{ID: "s1", Secret: "sec", RuntimeHash: rs.runtime, ThreadID: "thr-claim"}
	b, _ := json.Marshal(cached)
	if err := os.WriteFile(rs.sessionPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}

	rs.threadID = "" // thread unresolved on this invocation
	got, err := rs.ensureSession(context.Background())
	if err == nil || got.ID != "" {
		t.Fatal("threadless caller borrowed a thread-bound session instead of minting its own")
	}

	rs2 := NewRemoteStore("http://127.0.0.1:1", "t0k")
	rs2.sessionDir, rs2.agent, rs2.threadID = dir, "codex-x", "thr-other"
	if got, err := rs2.ensureSession(context.Background()); err == nil {
		t.Fatalf("a different thread must not borrow the cached session, got %+v", got)
	}
}

func TestBoundThreadCacheDoesNotOverwriteOrDeleteLegacySession(t *testing.T) {
	_, rs := remoteHarness(t)
	dir := t.TempDir()
	mk := func(thread string) *RemoteStore {
		c := NewRemoteStore(rs.base, "t0k")
		c.sessionDir, c.agent, c.threadID = dir, "codex-apollo", thread
		return c
	}
	legacy := mk("")
	if _, err := legacy.ensureSession(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(legacy.sessionPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{"attended", "coordination"} {
		c := mk(thread)
		if _, err := c.ensureSession(t.Context()); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(legacy.sessionPath())
		if err != nil || string(before) != string(after) {
			t.Fatal("bound thread overwrote the unrelated legacy cache")
		}
		c.dropSession()
		after, err = os.ReadFile(legacy.sessionPath())
		if err != nil || string(before) != string(after) {
			t.Fatal("bound thread invalidation deleted or changed the legacy cache")
		}
	}
}

// Exact reported shape: task metadata names the primary thread, but the old
// caller's authenticated session was threadless. A legitimate coordination
// caller must not replace that cached session or acquire its lease authority.
func TestLegacyClaimCacheSurvivesBoundCoordinationSession(t *testing.T) {
	backend, base := remoteHarness(t)
	dir := t.TempDir()
	mk := func(thread string) *RemoteStore {
		c := NewRemoteStore(base.base, "t0k")
		c.sessionDir, c.agent, c.threadID = dir, "codex-apollo", thread
		return c
	}
	if err := backend.AddTask(Task{Agent: "codex-apollo", TaskID: "legacy-primary", Subject: "preserve original session"}); err != nil {
		t.Fatal(err)
	}
	legacy := mk("")
	// Seed the pre-fix historical shape through the local fixture. New remote
	// threadless claims are refused; this test preserves EXISTING leases without
	// transferring them to a newly registered coordination thread.
	session, err := legacy.ensureSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lease, err := backend.ClaimTask("codex-apollo", "legacy-primary", "primary-worker", "attended", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.BindTaskSession("codex-apollo", "legacy-primary", session.ID); err != nil {
		t.Fatal(err)
	}
	coord := mk("coordination")
	if _, err := coord.ensureSession(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := coord.RenewTaskLease("codex-apollo", "legacy-primary", lease.Token, time.Minute); !errors.Is(err, ErrNotOwner) {
		t.Fatal("coordination must not adopt a threadless owner's task")
	}
	if err := mk("").RenewTaskLease("codex-apollo", "legacy-primary", lease.Token, time.Minute); err != nil {
		t.Fatalf("coordination clobbered the original legacy session: %v", err)
	}
	coord.dropSession()
	if err := mk("").RenewTaskLease("codex-apollo", "legacy-primary", lease.Token, time.Minute); err != nil {
		t.Fatalf("coordination invalidation erased the original legacy session: %v", err)
	}
}

func TestSameAgentSessionsKeepClaimOwnerAcrossCoordinationAndRemint(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	base := client("codex-apollo", "attended")
	dir := t.TempDir()
	mk := func(thread string) *RemoteStore {
		c := NewRemoteStore(base.base, "t0k")
		c.sessionDir, c.agent, c.threadID = dir, "codex-apollo", thread
		c.now = base.now
		return c
	}
	for _, thread := range []string{"attended", "coordination"} {
		register(t, backend, thread, "codex-apollo", base.host, "active", base.now())
	}
	if err := backend.AddTask(Task{Agent: "codex-apollo", TaskID: "primary", Subject: "actual primary work"}); err != nil {
		t.Fatal(err)
	}
	primary := mk("attended")
	lease, err := primary.ClaimTask("codex-apollo", "primary", "primary-worker", "attended", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	coord := mk("coordination")
	if _, err := coord.ensureSession(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The task token is insufficient for another thread, even on the same host.
	if err := coord.RenewTaskLease("codex-apollo", "primary", lease.Token, time.Minute); !errors.Is(err, ErrNotOwner) {
		t.Fatal("coordination thread must not renew primary's lease")
	}
	if err := mk("attended").RenewTaskLease("codex-apollo", "primary", lease.Token, time.Minute); err != nil {
		t.Fatalf("primary lost its own session across another thread's call: %v", err)
	}
	// Losing the primary cache may remint the SAME authenticated thread, which
	// the existing server permits; no owner-check relaxation is introduced.
	primary.dropSession()
	if err := mk("attended").RenewTaskLease("codex-apollo", "primary", lease.Token, time.Minute); err != nil {
		t.Fatalf("same-thread remint failed: %v", err)
	}
	if err := mk("coordination").RenewTaskLease("codex-apollo", "primary", lease.Token, time.Minute); !errors.Is(err, ErrNotOwner) {
		t.Fatal("primary invalidation must not turn coordination into its owner")
	}
}

// Two actors that both fell back to the hostname as agent id must not overwrite
// each other's cached session: a thread keeps ITS session across invocations
// even after another thread used the same agent id in between (both directions).
func TestSessionCacheIsPerThreadForSharedAgentID(t *testing.T) {
	dir := t.TempDir()
	mk := func(thread string) *RemoteStore {
		rs := NewRemoteStore("http://127.0.0.1:1", "t0k")
		rs.sessionDir, rs.agent, rs.threadID = dir, "Mac", thread
		return rs
	}
	seed := func(rs *RemoteStore, id string) {
		b, _ := json.Marshal(Session{ID: id, Secret: "s", RuntimeHash: rs.runtime, ThreadID: rs.threadID})
		for _, p := range rs.sessionPaths() {
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	a, b := mk("thr-aaa"), mk("thr-bbb")
	seed(a, "sess-a")
	seed(b, "sess-b") // b owns only its own path, not a latest-agent alias

	got, err := mk("thr-aaa").ensureSession(context.Background())
	if err != nil || got.ID != "sess-a" {
		t.Fatalf("thread aaa lost its session to thread bbb: %+v err=%v", got, err)
	}
	got, err = mk("thr-bbb").ensureSession(context.Background())
	if err != nil || got.ID != "sess-b" {
		t.Fatalf("thread bbb session wrong: %+v err=%v", got, err)
	}
	if got, err := mk("thr-ccc").ensureSession(context.Background()); err == nil {
		t.Fatalf("an unseen thread must mint its own, got %+v", got)
	}
}

// A dispatched consumer without SIRSI_AGENT_ID authenticates as the lane the wake
// loop named in SIRSI_ROUTER_AGENT, not as the hostname; an explicit SIRSI_AGENT_ID
// still wins; with neither, the hostname fallback is unchanged.
func TestAgentIDFallsBackToDispatchContract(t *testing.T) {
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_ROUTER_AGENT", "codex-lane")
	if got := NewRemoteStore("http://127.0.0.1:1", "t").agent; got != "codex-lane" {
		t.Fatalf("dispatch contract ignored: agent=%q", got)
	}
	t.Setenv("SIRSI_AGENT_ID", "explicit-lane")
	if got := NewRemoteStore("http://127.0.0.1:1", "t").agent; got != "explicit-lane" {
		t.Fatalf("explicit SIRSI_AGENT_ID must win: agent=%q", got)
	}
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_ROUTER_AGENT", "")
	host, _ := os.Hostname()
	if got := NewRemoteStore("http://127.0.0.1:1", "t").agent; got != host {
		t.Fatalf("neither set: want hostname %q, got %q", host, got)
	}
}
