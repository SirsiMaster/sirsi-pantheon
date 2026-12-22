package dispatch

import (
	"bytes"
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
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func testFacade(t *testing.T) *Facade {
	t.Helper()
	// Every facade fixture owns a local SQLite store and file root. An ambient
	// router-service URL would intentionally force production into store-only
	// cutover mode, but it would make this isolated pre-cutover fixture test the
	// host configuration instead of the requested branch.
	t.Setenv("SIRSI_ROUTER_URL", "")
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	f := New(filepath.Join(t.TempDir(), "idea-router"), store)
	writeTestRegistry(t, f.root)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func writeTestRegistry(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	registry := `{
		"agents": {
			"a": {"id":"a","type":"test","cwd":"/tmp","workstream":"test","wake":{"mechanism":"none"}},
			"b": {"id":"b","type":"test","cwd":"/tmp","workstream":"test","wake":{"mechanism":"none"}},
			"supervisor": {"id":"supervisor","type":"service","cwd":"/tmp","workstream":"test","capabilities":["close:any"],"wake":{"mechanism":"none"}},
			"spawnable": {"id":"spawnable","type":"test","cwd":"/tmp","workstream":"test","wake":{"mechanism":"cli-spawn"}},
			"flooder": {"id":"flooder","type":"test","cwd":"/tmp","workstream":"test","wake":{"mechanism":"none"}},
			"victim": {"id":"victim","type":"test","cwd":"/tmp","workstream":"test","wake":{"mechanism":"none"}},
			"claude-finalwishes": {"id":"claude-finalwishes","type":"claude","cwd":"/tmp","workstream":"finalwishes","wake":{"mechanism":"none"}},
			"codex-pantheon": {"id":"codex-pantheon","type":"codex","cwd":"/tmp","workstream":"pantheon","wake":{"mechanism":"launchagent"}},
			"claude-pantheon": {"id":"claude-pantheon","type":"claude","cwd":"/tmp","workstream":"pantheon","wake":{"mechanism":"launchagent"}},
			"claude-home": {"id":"claude-home","type":"claude","cwd":"/tmp","workstream":"home","wake":{"mechanism":"launchagent"}},
			"owner": {"id":"owner","type":"human","repo":"/tmp","workstream":"portfolio","wake":{"mechanism":"owner-surface"}},
			"user": {"id":"user","type":"human","repo":"/tmp","workstream":"alias","wake":{"mechanism":"owner-surface"}}
		}
	}`
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAckItemRecipientPersistsAndIsIdempotent — sirsi-hardware-admin
// 20260913-071315, the POSITIVE case: the recipient's acknowledgement
// persists, surfaces as `acked_at:` in the rendered item, does NOT close the
// item, and a second ack keeps the first timestamp (no-op success).
func TestAckItemRecipientPersistsAndIsIdempotent(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "read me", "review", "please read this")
	if err != nil {
		t.Fatal(err)
	}
	if ackErr := f.AckItem("b", res.ID); ackErr != nil {
		t.Fatalf("recipient ack: %v", ackErr)
	}
	got, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AckedAt == "" {
		t.Fatal("acked_at was not persisted")
	}
	if got.Status != "open" {
		t.Fatalf("ack must not close the item: status=%q", got.Status)
	}
	first := got.AckedAt
	if againErr := f.AckItem("b", res.ID); againErr != nil {
		t.Fatalf("second ack must be a no-op success: %v", againErr)
	}
	again, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.AckedAt != first {
		t.Fatalf("first ack must win: %q -> %q", first, again.AckedAt)
	}
	// Item output: the store renderer is the post-cutover `router show` path.
	md, err := f.store.Render(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "acked_at: ") {
		t.Fatalf("acked_at missing from rendered item:\n%s", md)
	}
}

// TestAckItemRejectsNonRecipient — the NEGATIVE case: neither the sender nor
// a close:any holder may acknowledge on the recipient's behalf, and a
// rejected ack persists nothing.
func TestAckItemRejectsNonRecipient(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "read me", "review", "please read this")
	if err != nil {
		t.Fatal(err)
	}
	if senderErr := f.AckItem("a", res.ID); senderErr == nil {
		t.Fatal("the sender acknowledged the recipient's item")
	}
	if supErr := f.AckItem("supervisor", res.ID); supErr == nil {
		t.Fatal("close:any must not grant acknowledgement on another agent's behalf")
	}
	got, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AckedAt != "" {
		t.Fatalf("a rejected ack persisted a timestamp: %q", got.AckedAt)
	}
}

// TestSendCommitsStoreThenAuditFile: the store row is the authority and the
// items/<id>.md audit view carries the SAME id in the file router's format.
func TestSendCommitsStoreThenAuditFile(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("claude-pantheon", "codex-pantheon", "review the facade", "review", "please review")
	if err != nil {
		t.Fatal(err)
	}
	if res.Deduped || res.ID == "" || res.AuditPath == "" {
		t.Fatalf("unexpected result: %+v", res)
	}
	data, err := os.ReadFile(res.AuditPath)
	if err != nil {
		t.Fatalf("audit file missing: %v", err)
	}
	for _, want := range []string{`from: "claude-pantheon"`, `to: "codex-pantheon"`, `type: "review"`, "status: open", "## Instructions"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("audit file missing %q:\n%s", want, data)
		}
	}
	// The file router's own reader must see it — one id, both worlds.
	items, err := f.Inbox("codex-pantheon")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != res.ID {
		t.Fatalf("file router does not see the dispatched item: %+v", items)
	}
}

func TestRemoteSendProjectsAuditLocallyAfterSingleCommit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failGet    bool
		blockWrite bool
		duplicate  bool
		warnLoad   bool
		cancelGet  bool
		mismatch   bool
		storeWake  bool
	}{
		{name: "canonical local projection"},
		{name: "parent canceled after commit", cancelGet: true, warnLoad: true},
		{name: "mismatched canonical item", mismatch: true},
		{name: "store wake skips remote projection", storeWake: true},
		{name: "projection failure preserves backlog warning", failGet: true, warnLoad: true},
		{name: "Get failure preserves committed row", failGet: true},
		{name: "local write failure preserves committed row", blockWrite: true},
		{name: "duplicate Get failure preserves deduped result", failGet: true, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_URL", "")
			wake := "0"
			if tc.storeWake {
				wake = "1"
			}
			t.Setenv(routercfg.StoreWakeEnv, wake)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// Do not let the handler return an empty success response while
			// cancellation is still propagating to the HTTP client.
			releaseCanceledGet := make(chan struct{})
			defer close(releaseCanceledGet)
			root := filepath.Join(t.TempDir(), "idea-router")
			backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = backend.Close() })
			h, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "test-token"})
			if err != nil {
				t.Fatalf("Handler: %v", err)
			}
			var mu sync.Mutex
			calls := make(map[string]int)
			callerPathSent := false
			var blockerErr error
			failGetNow := tc.failGet && !tc.duplicate
			setBlockerErr := func(err error) {
				mu.Lock()
				blockerErr = err
				mu.Unlock()
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := filepath.Base(r.URL.Path)
				requestBody, readErr := io.ReadAll(r.Body)
				if readErr != nil {
					http.Error(w, "read request body", http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(requestBody))
				mu.Lock()
				calls[method]++
				callerPathSent = callerPathSent || bytes.Contains(requestBody, []byte(root))
				failGet := failGetNow && method == "Get"
				mu.Unlock()
				if method == "Get" && tc.cancelGet {
					cancel()
					<-releaseCanceledGet
					return
				}
				if method == "Get" && tc.mismatch {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"result":[{"ID":"wrong-id"}]}`))
					return
				}
				if failGet {
					http.Error(w, "inert Get failure", http.StatusServiceUnavailable)
					return
				}
				if tc.warnLoad && method == "RecipientLoad" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"result":[{"unacked":50,"stalled":0}]}`))
					return
				}
				// Keep the test response uncompressed so this inert wrapper can
				// install a write blocker after the real SendGuarded commit.
				r.Header.Del("Accept-Encoding")
				if !tc.blockWrite || method != "SendGuarded" {
					h.ServeHTTP(w, r)
					return
				}
				recorded := httptest.NewRecorder()
				h.ServeHTTP(recorded, r)
				var response struct {
					Result []json.RawMessage `json:"result"`
				}
				if err := json.Unmarshal(recorded.Body.Bytes(), &response); err != nil {
					setBlockerErr(fmt.Errorf("decode SendGuarded response: %w", err))
				} else if len(response.Result) == 0 {
					setBlockerErr(errors.New("SendGuarded response has no results"))
				} else {
					var id string
					if err := json.Unmarshal(response.Result[0], &id); err != nil {
						setBlockerErr(fmt.Errorf("decode committed id: %w", err))
					} else {
						setBlockerErr(os.Mkdir(filepath.Join(root, "items", id+".md"), 0o755))
					}
				}
				for key, values := range recorded.Header() {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.WriteHeader(recorded.Code)
				_, _ = w.Write(recorded.Body.Bytes())
			}))
			t.Cleanup(server.Close)
			remote := routerstore.NewMemoryOnlyRemoteStore(server.URL, "test-token")
			f := New(root, remote)
			writeTestRegistry(t, root)

			var priorID string
			if tc.duplicate {
				first, firstErr := f.Send("a", "b", "audit locally", "review", "preserve the committed row")
				if firstErr != nil || first.ID == "" || first.Deduped {
					t.Fatalf("initial send before duplicate projection failure: result=%+v err=%v", first, firstErr)
				}
				priorID = first.ID
				mu.Lock()
				failGetNow = true
				mu.Unlock()
			}
			res, sendErr := f.SendContext(ctx, "a", "b", "audit locally", "review", "preserve the committed row")
			mu.Lock()
			gotCalls := make(map[string]int, len(calls))
			for method, count := range calls {
				gotCalls[method] = count
			}
			gotBlockerErr := blockerErr
			gotCallerPathSent := callerPathSent
			mu.Unlock()
			wantSends := 1
			if tc.duplicate {
				wantSends = 2
			}
			if gotCalls["SendGuarded"] != wantSends || gotCalls["ExportItem"] != 0 || gotCallerPathSent {
				t.Fatalf("remote calls/path = calls:%+v callerPathSent:%t, want %d SendGuarded calls, no ExportItem RPC, and no caller directory on wire", gotCalls, gotCallerPathSent, wantSends)
			}
			if tc.warnLoad && !strings.Contains(res.Warning, "backlogged") {
				t.Fatalf("projection failure lost backlog warning: %+v", res)
			}
			if res.ID == "" || res.To != "b" || res.Deduped != tc.duplicate || (tc.duplicate && res.ID != priorID) {
				t.Fatalf("committed send result lost identity: %+v", res)
			}
			item, getErr := backend.Get(res.ID)
			if getErr != nil || item.ID != res.ID {
				t.Fatalf("canonical row was not retained after Send: item=%+v err=%v", item, getErr)
			}
			assertNoAuditFiles := func() {
				t.Helper()
				entries, err := os.ReadDir(filepath.Join(root, "items"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatalf("read audit directory: %v", err)
				}
				if len(entries) != 0 {
					t.Fatalf("unexpected audit entries: %v", entries)
				}
			}
			if tc.storeWake {
				if sendErr != nil || res.AuditPath != "" || gotCalls["Get"] != 0 {
					t.Fatalf("store wake projected audit: result=%+v calls=%+v err=%v", res, gotCalls, sendErr)
				}
				assertNoAuditFiles()
				return
			}
			if tc.cancelGet || tc.mismatch {
				if sendErr == nil || res.AuditPath != "" || gotCalls["Get"] != 1 {
					t.Fatalf("projection failure lost: result=%+v calls=%+v err=%v", res, gotCalls, sendErr)
				}
				if tc.cancelGet && !errors.Is(sendErr, context.Canceled) {
					t.Fatalf("cancellation lost: %v", sendErr)
				}
				if tc.mismatch && !strings.Contains(sendErr.Error(), "canonical Get returned item") {
					t.Fatalf("mismatch lost: %v", sendErr)
				}
				assertNoAuditFiles()
				return
			}
			if tc.failGet || tc.blockWrite {
				if sendErr == nil || !strings.Contains(sendErr.Error(), "local audit projection failed") || res.AuditPath != "" {
					t.Fatalf("projection failure was hidden: result=%+v err=%v", res, sendErr)
				}
				if tc.failGet && !strings.Contains(sendErr.Error(), "get canonical item") {
					t.Fatalf("Get failure context was lost: %v", sendErr)
				}
				if tc.blockWrite && !strings.Contains(sendErr.Error(), "ExportItem") {
					t.Fatalf("local write failure context was lost: %v", sendErr)
				}
				wantGets := 1
				if tc.duplicate {
					wantGets = 2
				}
				if tc.failGet && gotCalls["Get"] != wantGets {
					t.Fatalf("Get calls = %d, want %d", gotCalls["Get"], wantGets)
				}
				if tc.blockWrite && (gotCalls["Get"] != 1 || gotBlockerErr != nil) {
					t.Fatalf("write-failure fixture did not follow the commit: calls=%+v blockerErr=%v", gotCalls, gotBlockerErr)
				}
				return
			}
			if sendErr != nil {
				t.Fatalf("Send: %v", sendErr)
			}
			want, err := backend.Render(res.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(res.AuditPath)
			if err != nil || string(got) != want {
				t.Fatalf("client audit bytes differ from canonical renderer: err=%v", err)
			}
			if gotCalls["Get"] != 1 || res.AuditPath != filepath.Join(root, "items", res.ID+".md") {
				t.Fatalf("local projection used unexpected calls/path: calls=%+v result=%+v", gotCalls, res)
			}
		})
	}
}

func TestSendRejectsUnregisteredRecipientBeforeDispatch(t *testing.T) {
	f := testFacade(t)

	if _, err := f.Send("claude-pantheon", "owner", "owner decision", "decision", "choose one"); err != nil {
		t.Fatalf("Send to declared owner escalation inbox must succeed: %v", err)
	}
	if _, err := f.Send("claude-pantheon", "user", "legacy alias", "decision", "choose one"); err == nil || !strings.Contains(err.Error(), "use declared identity \"owner\"") {
		t.Fatalf("new send to user must direct caller to owner: %v", err)
	}

	for _, recipient := range []string{"claude-deck", "codex"} {
		_, err := f.Send("claude-pantheon", recipient, "lost work", "review", "do not strand this")
		if err == nil {
			t.Fatalf("Send to unregistered recipient %q must fail", recipient)
		}
		if !strings.Contains(err.Error(), fmt.Sprintf(`%q`, recipient)) || !strings.Contains(err.Error(), "required fields") {
			t.Fatalf("unexpected error for %q: %v", recipient, err)
		}
	}

	inbox, inboxErr := f.Inbox("claude-deck")
	if inboxErr == nil || !strings.Contains(inboxErr.Error(), "acting agent") {
		t.Fatalf("undeclared pull must fail at actor boundary: %v", inboxErr)
	}
	if len(inbox) != 0 {
		t.Fatalf("unregistered recipient send wrote work: %+v", inbox)
	}
	all, allErr := f.ListAll()
	if allErr != nil {
		t.Fatal(allErr)
	}
	if len(all) != 1 || all[0].To != "owner" {
		t.Fatalf("rejected sends must create no item beyond the declared owner send, got %+v", all)
	}
	for _, item := range all {
		if !work.IsOwnerRecipient(item.To) {
			t.Fatalf("unexpected non-owner item after rejected sends: %+v", item)
		}
	}
}

func TestCheckCloseAuthority(t *testing.T) {
	f := testFacade(t)
	toB, err := f.Send("a", "b", "t", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	toOwner, err := f.Send("a", "owner", "t", "decision", "body")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, actor, id, wantErr string
		wantBehalf               bool
	}{
		{"recipient", "b", toB.ID, "", false},
		{"owner-addressed refused", "supervisor", toOwner.ID, "addressed to the owner", false},
		{"non-recipient without close:any", "a", toB.ID, "without capability close:any", false},
		{"non-recipient with close:any", "supervisor", toB.ID, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, getErr := f.Get(tc.id)
			if getErr != nil {
				t.Fatal(getErr)
			}
			behalf, authErr := f.CheckCloseAuthority(tc.actor, item)
			if tc.wantErr == "" && authErr != nil || tc.wantErr != "" && (authErr == nil || !strings.Contains(authErr.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", authErr, tc.wantErr)
			}
			if behalf != tc.wantBehalf {
				t.Fatalf("onBehalf = %v, want %v", behalf, tc.wantBehalf)
			}
		})
	}
}

func TestCloseItemEnforcesDeclaredActorAndAuditsDelegation(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "close authority", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := f.CloseItem("ghost", res.ID, "spoof"); closeErr == nil || !strings.Contains(closeErr.Error(), `acting agent "ghost"`) {
		t.Fatalf("undeclared actor error = %v", closeErr)
	}
	if closeErr := f.CloseItem("a", res.ID, "unauthorized delegation"); closeErr == nil || !strings.Contains(closeErr.Error(), "without capability close:any") {
		t.Fatalf("ordinary non-recipient close error = %v", closeErr)
	}
	if inbox, inboxErr := f.Inbox("b"); inboxErr != nil || len(inbox) != 1 {
		t.Fatalf("rejected actors mutated item: inbox=%+v err=%v", inbox, inboxErr)
	}
	if closeErr := f.CloseItem("supervisor", res.ID, "supervised close"); closeErr != nil {
		t.Fatalf("declared delegated actor close failed: %v", closeErr)
	}
	closed, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(closed.Result, "Closed by declared actor supervisor on behalf of recipient b.") || !strings.Contains(closed.Result, "supervised close") {
		t.Fatalf("delegated close lacks acting-identity audit: %q", closed.Result)
	}
}

// TestCloseItemRefusesOwnerRecipient guards the defect reported in router item
// 20260807-211340: a bulk "transfer" (close, then re-send elsewhere) silently
// closed five items addressed to the owner, deleting decision requests from
// the owner's board without an answer. The fix must refuse the close at this
// single choke point regardless of the acting agent's close:any capability,
// so no future caller (close, respond, a transfer) can reopen the hole.
func TestCloseItemRefusesOwnerRecipient(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "owner", "pick a reviewer", "decision", "body")
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := f.CloseItem("supervisor", res.ID, "transferred elsewhere"); closeErr == nil ||
		!strings.Contains(closeErr.Error(), "addressed to the owner") {
		t.Fatalf("close of owner-addressed item error = %v, want owner-recipient refusal", closeErr)
	}
	inbox, err := f.Inbox("owner")
	if err != nil || len(inbox) != 1 {
		t.Fatalf("owner item must remain open after refused close: inbox=%+v err=%v", inbox, err)
	}
	// A non-owner item with the same acting agent still closes fine — the guard
	// is scoped to owner recipients only, not a blanket close:any regression.
	other, err := f.Send("a", "b", "ordinary item", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := f.CloseItem("supervisor", other.ID, "done"); closeErr != nil {
		t.Fatalf("ordinary delegated close should still work: %v", closeErr)
	}
}

// TestCompleteItemClosesALiveClaim reproduces the exact producer/claim/
// complete chain codex-pantheon's independent review used to reject PR944
// (router item 20261001-131036): Send → ClaimNext → the MCP router_close
// path. Before the fix, router_close called CloseItem (guarded on
// status='open') against an item ClaimNext had already moved to 'claimed',
// so a legitimately live claim could never close. CompleteItem must succeed
// on the SAME lease that CloseItem would refuse. Forced store-only
// (StoreWakeEnv=1) to match the real MCP server's post-cutover path codex
// tested — pre-cutover dual-write would let CloseItem's file-world mutation
// mask the store result this test exists to pin.
func TestCompleteItemClosesALiveClaim(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)
	res, err := f.Send("a", "b", "claimed work", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.Store().ClaimNext("b", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("ClaimNext() = %v, %v", lease, err)
	}
	// The defect this guards: CloseItem's status='open' guard rejects the
	// claimed item outright, independent of any token.
	if closeErr := f.CloseItem("b", res.ID, "wrong verb"); closeErr == nil {
		t.Fatalf("CloseItem on a claimed item unexpectedly succeeded — guard regressed")
	}
	if completeErr := f.CompleteItem("b", res.ID, lease.Token, "done"); completeErr != nil {
		t.Fatalf("CompleteItem() on a live claim = %v, want success", completeErr)
	}
	item, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != "completed" || item.Result != "done" {
		t.Fatalf("item after CompleteItem = %+v, want status=completed result=done", item)
	}
}

// TestCompleteItemRefusesStaleTokenAfterReclaim is the negative control: once
// a lease expires and ClaimNext hands it to a second claimant, the FIRST
// claimant's token must no longer complete it — the single atomic UPDATE
// (token+expiry+status) is what makes this safe without a separate
// verify-then-act window.
func TestCompleteItemRefusesStaleTokenAfterReclaim(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)
	res, err := f.Send("a", "b", "reclaimed work", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	firstLease, err := f.Store().ClaimNext("b", time.Nanosecond)
	if err != nil || firstLease == nil {
		t.Fatalf("first ClaimNext() = %v, %v", firstLease, err)
	}
	time.Sleep(time.Millisecond)
	secondLease, err := f.Store().ClaimNext("b", time.Minute)
	if err != nil || secondLease == nil {
		t.Fatalf("reclaim ClaimNext() = %v, %v", secondLease, err)
	}
	if firstLease.Token == secondLease.Token {
		t.Fatalf("reclaim minted the same token; test cannot distinguish stale from live")
	}
	if completeErr := f.CompleteItem("b", res.ID, firstLease.Token, "stale"); !errors.Is(completeErr, routerstore.ErrLeaseInvalid) {
		t.Fatalf("CompleteItem with the superseded token = %v, want ErrLeaseInvalid", completeErr)
	}
	if completeErr := f.CompleteItem("b", res.ID, secondLease.Token, "fresh"); completeErr != nil {
		t.Fatalf("CompleteItem with the live reclaimed token = %v, want success", completeErr)
	}
}

// TestCompleteItemStaleTokenNeverTouchesTheFile is the pre-cutover mirror of
// the split-outcome defect codex-pantheon's PR944 review caught in CloseItem
// (store refusal, but the file had already been marked closed): a stale or
// superseded token must fail BEFORE any file mutation, not after.
func TestCompleteItemStaleTokenNeverTouchesTheFile(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0") // pre-cutover: dual-write, file exists
	f := testFacade(t)
	res, err := f.Send("a", "b", "stale token", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.Store().ClaimNext("b", time.Nanosecond)
	if err != nil || lease == nil {
		t.Fatalf("ClaimNext() = %v, %v", lease, err)
	}
	time.Sleep(time.Millisecond)
	if _, reclaimErr := f.Store().ClaimNext("b", time.Minute); reclaimErr != nil {
		t.Fatalf("reclaim ClaimNext() = %v", reclaimErr)
	}
	if completeErr := f.CompleteItem("b", res.ID, lease.Token, "stale"); !errors.Is(completeErr, routerstore.ErrLeaseInvalid) {
		t.Fatalf("CompleteItem with the superseded token = %v, want ErrLeaseInvalid", completeErr)
	}
	before, err := work.Get(f.root, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Status == "closed" {
		t.Fatalf("file was closed by a refused store completion: %+v", before)
	}
}

// TestCompleteItemRefusesOwnerRecipient is CompleteItem's mirror of
// TestCloseItemRefusesOwnerRecipient (router item 20260807-211340): the
// owner-recipient guard at facade.go:549 is unconditional and must refuse
// BEFORE any token check, so a caller cannot route around the owner-board
// protection just by calling the completion verb CloseItem doesn't serve for
// a claimed item (router item 20261001-140902, codex-pantheon's PR944
// retained-gap request for owner-recipient coverage on the actual
// CompleteItem path).
func TestCompleteItemRefusesOwnerRecipient(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "owner", "pick a reviewer", "decision", "body")
	if err != nil {
		t.Fatal(err)
	}
	// The guard fires before token validation — a bogus token still proves the
	// owner-recipient refusal is the first gate, not a side effect of a failed
	// claim.
	if completeErr := f.CompleteItem("supervisor", res.ID, "bogus-token", "transferred elsewhere"); completeErr == nil ||
		!strings.Contains(completeErr.Error(), "addressed to the owner") {
		t.Fatalf("CompleteItem of owner-addressed item error = %v, want owner-recipient refusal", completeErr)
	}
	inbox, err := f.Inbox("owner")
	if err != nil || len(inbox) != 1 {
		t.Fatalf("owner item must remain open after refused CompleteItem: inbox=%+v err=%v", inbox, err)
	}
}

// TestCompleteItemEnforcesDeclaredActorAndAuditsDelegation is CompleteItem's
// mirror of TestCloseItemEnforcesDeclaredActorAndAuditsDelegation: an
// undeclared actor is refused outright, a declared non-recipient actor
// without close:any is refused, and a declared actor WITH close:any
// completes on the recipient's behalf with the delegation audited into the
// result text — exercised through the actual token-fenced completion path
// (ClaimNext → CompleteItem), not CloseItem's status='open' guard.
func TestCompleteItemEnforcesDeclaredActorAndAuditsDelegation(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)
	res, err := f.Send("a", "b", "delegated completion", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.Store().ClaimNext("b", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("ClaimNext() = %v, %v", lease, err)
	}
	if completeErr := f.CompleteItem("ghost", res.ID, lease.Token, "spoof"); completeErr == nil ||
		!strings.Contains(completeErr.Error(), `acting agent "ghost"`) {
		t.Fatalf("undeclared actor error = %v", completeErr)
	}
	if completeErr := f.CompleteItem("a", res.ID, lease.Token, "unauthorized delegation"); completeErr == nil ||
		!strings.Contains(completeErr.Error(), "without capability close:any") {
		t.Fatalf("ordinary non-recipient complete error = %v", completeErr)
	}
	item, err := f.Get(res.ID)
	if err != nil || item.Status == "completed" {
		t.Fatalf("rejected actors completed the item: item=%+v err=%v", item, err)
	}
	if completeErr := f.CompleteItem("supervisor", res.ID, lease.Token, "supervised completion"); completeErr != nil {
		t.Fatalf("declared delegated actor CompleteItem failed: %v", completeErr)
	}
	completed, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != "completed" ||
		!strings.Contains(completed.Result, "Closed by declared actor supervisor on behalf of recipient b.") ||
		!strings.Contains(completed.Result, "supervised completion") {
		t.Fatalf("delegated completion lacks acting-identity audit: %+v", completed)
	}
}

// TestCompleteItemUnknownItemFailsClosed is the Facade-layer negative
// control for the "read failure" shape at the actual CompleteItem/MCP path
// (codex-pantheon's PR944 retained-gap request, item 20261001-145640):
// f.Get(id) inside CompleteItem must refuse an unknown id before any
// ownership or token logic runs, never a false success.
func TestCompleteItemUnknownItemFailsClosed(t *testing.T) {
	f := testFacade(t)
	if err := f.CompleteItem("b", "does-not-exist", "any-token", "result"); err == nil {
		t.Fatal("CompleteItem against an unknown item id must fail, not succeed")
	}
}

// TestDismissOwnerItem covers the follow-up claude-home raised against
// TestCloseItemRefusesOwnerRecipient: with CloseItem's owner guard
// unconditional and the owner alias absent from agents.json (so
// ValidateAgent rejects it as an actor), nothing could close an
// owner-addressed item at all. DismissOwnerItem is the narrow exemption —
// scoped to require BOTH the actor and the item's recipient to resolve to an
// owner alias, so it cannot become a general close:any bypass.
func TestDismissOwnerItem(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "owner", "pick a reviewer", "decision", "body")
	if err != nil {
		t.Fatal(err)
	}
	// A non-owner actor is refused even though it would pass CloseItem's
	// close:any check — dismiss is not a relabeled CloseItem.
	if dismissErr := f.DismissOwnerItem("supervisor", res.ID, "no"); dismissErr == nil ||
		!strings.Contains(dismissErr.Error(), "requires an owner alias") {
		t.Fatalf("non-owner actor error = %v, want owner-alias requirement", dismissErr)
	}
	// An owner alias may not use dismiss to close a non-owner item — that
	// would make it a backdoor around CloseItem's actor/capability rules.
	other, err := f.Send("a", "b", "ordinary item", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if dismissErr := f.DismissOwnerItem("owner", other.ID, "no"); dismissErr == nil ||
		!strings.Contains(dismissErr.Error(), "not the owner") {
		t.Fatalf("owner-actor-on-non-owner-item error = %v, want recipient guard", dismissErr)
	}
	// The legacy "user" alias works too — IsOwnerRecipient covers it.
	if dismissErr := f.DismissOwnerItem("user", res.ID, "reviewed, no action needed"); dismissErr != nil {
		t.Fatalf("owner dismiss of their own item failed: %v", dismissErr)
	}
	inbox, err := f.Inbox("owner")
	if err != nil || len(inbox) != 0 {
		t.Fatalf("owner item should be closed after dismiss: inbox=%+v err=%v", inbox, err)
	}
	closed, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.Result != "reviewed, no action needed" {
		t.Fatalf("dismiss result = %q, want the literal result (no delegated-actor wrapping)", closed.Result)
	}
}

func TestValidateAgentAcceptsExplicitCLISpawn(t *testing.T) {
	f := testFacade(t)
	if err := f.ValidateAgent("recipient", "spawnable"); err != nil {
		t.Fatalf("explicit cli-spawn must remain routable: %v", err)
	}
}

func TestIdentityAdmissionRejectsSenderAndTaskPartiesBeforeWrite(t *testing.T) {
	f := testFacade(t)

	if _, err := f.Send("ghost", "b", "spoof", "review", "body"); err == nil || !strings.Contains(err.Error(), "sender \"ghost\"") {
		t.Fatalf("undeclared sender error = %v", err)
	}
	all, err := f.ListAll()
	if err != nil || len(all) != 0 {
		t.Fatalf("rejected sender mutated items: items=%+v err=%v", all, err)
	}

	err = f.AddTask(routerstore.Task{Agent: "ghost", TaskID: "t1", Subject: "bad owner", ResponsibleParty: "b"})
	if err == nil || !strings.Contains(err.Error(), "task owner \"ghost\"") {
		t.Fatalf("undeclared task owner error = %v", err)
	}
	err = f.AddTask(routerstore.Task{Agent: "b", TaskID: "t2", Subject: "bad responsible", ResponsibleParty: "ghost"})
	if err == nil || !strings.Contains(err.Error(), "responsible party \"ghost\"") {
		t.Fatalf("undeclared responsible party error = %v", err)
	}
	if err = f.AddTask(routerstore.Task{Agent: "b", TaskID: "t3", Subject: "self resolves", ResponsibleParty: "self"}); err != nil {
		t.Fatal(err)
	}
	task, err := f.Store().GetTask("b", "t3")
	if err != nil {
		t.Fatal(err)
	}
	if task.ResponsibleParty != "b" {
		t.Fatalf("responsible party = %q, want normalized owner b", task.ResponsibleParty)
	}
}

// TestStoreWakeCutover exercises the full post-cutover steady state: with
// SIRSI_ROUTER_STORE_WAKE=1, Send writes NO items/<id>.md (the store row is the
// record), yet Show/Inbox/Close all work store-only. This is what makes it safe
// to stop writing files — the whole read/close path is store-capable.
func TestStoreWakeCutover(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)

	res, err := f.Send("a", "b", "cutover item", "review", "do it")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	// No audit file written, and none on disk.
	if res.AuditPath != "" {
		t.Fatalf("StoreWake Send should not write an audit file, got %q", res.AuditPath)
	}
	if _, statErr := os.Stat(filepath.Join(f.root, "items", res.ID+".md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected no items/%s.md on disk, stat err = %v", res.ID, statErr)
	}
	// Inbox surfaces it (from the store).
	inbox, err := f.Inbox("b")
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	if len(inbox) != 1 || inbox[0].ID != res.ID {
		t.Fatalf("Inbox store-only = %+v, want the one item", inbox)
	}
	// Show renders from the store (no file).
	md, err := f.Show(res.ID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	for _, want := range []string{`from: "a"`, `to: "b"`, "## Instructions", "do it"} {
		if !strings.Contains(md, want) {
			t.Fatalf("store-rendered Show missing %q:\n%s", want, md)
		}
	}
	// Close lands in the store even with no file.
	if err := f.CloseItem("b", res.ID, "done"); err != nil {
		t.Fatalf("CloseItem store-only: %v", err)
	}
	if remaining, _ := f.Inbox("b"); len(remaining) != 0 {
		t.Fatalf("after close, inbox = %d, want 0", len(remaining))
	}
	// Closing a genuinely unknown id still errors (exists nowhere).
	if err := f.CloseItem("b", "20260101-000000-x-y-nope", "x"); err == nil {
		t.Fatal("CloseItem(unknown) should error, got nil")
	}
}

// TestSetWakeRoutesToStoreForFilelessItem covers the wake-authority gap the
// review flagged: post-cutover WakePass must be able to annotate a store-only
// item (no file), or it loses idempotency and re-wakes every pass. SetWake must
// route to the store when there is no file, and that annotation must read back.
func TestSetWakeRoutesToStoreForFilelessItem(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	f := testFacade(t)

	res, err := f.Send("a", "b", "fileless wake", "review", "do it")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	// No file was written (cutover mode) — SetWake must still land, on the store.
	if werr := f.SetWake(res.ID, work.WakeAnnotation{Status: "wake-attempted", AttemptedAt: "2026-07-10T00:00:00Z", Adapter: "launchagent"}); werr != nil {
		t.Fatalf("SetWake store-only: %v", werr)
	}
	inbox, err := f.Inbox("b")
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	if len(inbox) != 1 {
		t.Fatalf("inbox = %d, want 1", len(inbox))
	}
	if got := inbox[0].WakeStatus; got != "wake-attempted" {
		t.Fatalf("WakeStatus = %q, want wake-attempted (annotation did not persist to the store)", got)
	}
	if got := inbox[0].WakeAdapter; got != "launchagent" {
		t.Fatalf("WakeAdapter = %q, want launchagent", got)
	}
	// An unknown id has neither file nor row — the store reports not-found.
	if werr := f.SetWake("20260101-000000-x-y-nope", work.WakeAnnotation{Status: "armed"}); werr == nil {
		t.Fatal("SetWake(unknown) should error, got nil")
	}
}

// TestWaitDetectsStoreOnlyItem proves the wake path survives the ADR-036
// file-write cutover: with the store row present but NO items/<id>.md audit
// file (the steady state after file writes stop), Wait must still surface the
// work from the store union — not block until timeout waiting for a file that
// will never be written. This is what lets a `/loop` watcher move off the
// items/ directory-watch onto `sirsi router wait` (the store FIFO).
func TestWaitDetectsStoreOnlyItem(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "store-only wake", "", "body")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate post-cutover: the store holds the dispatch, the audit file is gone.
	if res.AuditPath == "" {
		t.Fatalf("expected an audit file to remove: %+v", res)
	}
	if rmErr := os.Remove(res.AuditPath); rmErr != nil {
		t.Fatalf("remove audit file: %v", rmErr)
	}
	// The file inbox is now empty — the pre-fix Wait (work.ListInbox) would hang.
	files, err := work.ListInbox(f.root, "b")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("expected empty file inbox after audit removal, got %d", len(files))
	}
	// Wait returns the item from the store union, well within the timeout.
	items, err := f.Wait(context.Background(), "b", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != res.ID {
		t.Fatalf("Wait did not surface the store-only item: %+v", items)
	}
}

// TestSendRefusalDispatchesNothing: a guard refusal (over quota) leaves NO
// new audit file — no store row, no dispatch (§2b axiom 8).
func TestSendRefusalDispatchesNothing(t *testing.T) {
	f := testFacade(t)
	oldQ := routerstore.MaxSendsPerSenderPerWindow
	routerstore.MaxSendsPerSenderPerWindow = 2
	t.Cleanup(func() { routerstore.MaxSendsPerSenderPerWindow = oldQ })

	for i := 0; i < 2; i++ {
		if _, err := f.Send("flooder", "victim", "spam "+strings.Repeat("x", i+1), "", "body"); err != nil {
			t.Fatal(err)
		}
	}
	_, err := f.Send("flooder", "victim", "spam three", "", "body")
	if !errors.Is(err, routerstore.ErrOverQuota) {
		t.Fatalf("third send must be refused over quota, got %v", err)
	}
	items, err := f.Inbox("victim")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("refused send must not create an audit item: %d items", len(items))
	}
}

// TestSendDedupesRephrasedRetry: same subject key → one item, deduped result.
func TestSendDedupesRephrasedRetry(t *testing.T) {
	f := testFacade(t)
	r1, err := f.Send("a", "b", "deploy failed #1", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	// Rephrased title, same logical send via explicit subject key path:
	// the facade passes titles through, so same title = same key here.
	r2, err := f.Send("a", "b", "deploy failed #1", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Deduped || r2.ID != r1.ID {
		t.Fatalf("retry must dedupe to the same item: %+v vs %+v", r1, r2)
	}
	items, _ := f.Inbox("b")
	if len(items) != 1 {
		t.Fatalf("dedupe must not append: %d items", len(items))
	}
}

// TestCloseMirrorsToStore: closing the file item closes the store row too,
// and re-closing is a clean error from the file layer (unchanged semantics).
func TestCloseMirrorsToStore(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "close me", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.CloseItem("b", res.ID, "done"); err != nil {
		t.Fatal(err)
	}
	items, _ := f.Inbox("b")
	if len(items) != 0 {
		t.Fatalf("closed item still in inbox: %+v", items)
	}
	// Audit file shows the close; store row is closed too.
	text, err := f.Show(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "status: closed") || !strings.Contains(text, "## Result") {
		t.Fatalf("audit file not closed:\n%s", text)
	}
}

// TestClosePreFacadeItemStillWorks: an item written by the legacy file path
// (no store row) closes fine — the store mirror is best-effort by design.
func TestClosePreFacadeItemStillWorks(t *testing.T) {
	f := testFacade(t)
	if err := work.EnsureRoot(f.root); err != nil {
		t.Fatal(err)
	}
	id, err := work.SendTyped(f.root, "old", "b", "pre-facade item", "", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.CloseItem("b", id, "handled"); err != nil {
		t.Fatalf("closing a pre-store item must succeed: %v", err)
	}
}

// TestOpenCreatesStoreDirOnFreshHome: a brand-new HOME (CI runners, first
// run on a new machine) has no ~/.sirsi — Open must create the store's
// parent directory instead of failing SQLITE_CANTOPEN (the CI-only
// TestRouterPullModelRoundtrip failure this reproduces).
func TestOpenCreatesStoreDirOnFreshHome(t *testing.T) {
	// This fixture proves the explicit local-store override. The developer
	// workstation can legitimately be enrolled in the Ra router service, but a
	// test that is constructing a disposable SIRSI_ROUTER_DB must not inherit
	// that service endpoint and send its audit export to another process.
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "nested", "never-made", "router.db"))
	f, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open on a fresh home must create the store dir: %v", err)
	}
	defer func() { _ = f.Close() }()
	writeTestRegistry(t, f.root)
	if _, err := f.Send("a", "b", "first ever send", "", "x"); err != nil {
		t.Fatalf("send on fresh store: %v", err)
	}
}

// TestPhantomOpenStoreRowHiddenAndHealable: a file closed file-only by a
// pre-facade binary leaves a stale open store row. Inbox must not resurface
// it (phantom-open), and CloseItem must heal the store mirror instead of
// failing with "already closed" (the A28 divergence, 2026-07-22).
func TestPhantomOpenStoreRowHiddenAndHealable(t *testing.T) {
	f := testFacade(t)
	res, err := f.Send("a", "b", "diverge me", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	// Close the FILE only (what a pre-facade binary did) — store row stays open.
	if err = work.Close(f.root, res.ID, "file-only close"); err != nil {
		t.Fatal(err)
	}
	items, err := f.Inbox("b")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("phantom-open store row resurfaced a closed item: %+v", items)
	}
	// Re-close through the facade: must heal the store, not error.
	if err = f.CloseItem("b", res.ID, "heal"); err != nil {
		t.Fatalf("CloseItem on already-closed file must heal the store: %v", err)
	}
	rows, err := f.store.Inbox("b")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("store row still open after heal: %+v", rows)
	}
}

// TestGetReadsStoreOnlyItem: Get must resolve items that exist only as store
// rows — the post-cutover steady state that broke the file-based respond
// wrapper ("item not found" for every new item).
func TestGetReadsStoreOnlyItem(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1") // store-only: Send writes no audit file
	f := testFacade(t)
	res, err := f.Send("claude-finalwishes", "claude-home", "bind PR #105", "review", "please bind")
	if err != nil {
		t.Fatal(err)
	}
	if res.AuditPath != "" {
		t.Fatalf("cutover-on Send should not write an audit file, got %q", res.AuditPath)
	}
	it, err := f.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if it.From != "claude-finalwishes" || it.To != "claude-home" || it.Title != "bind PR #105" || it.Status != "open" {
		t.Fatalf("unexpected item: %+v", it)
	}
	if _, err := f.Get("20260101-000000-nobody-nobody-missing"); err == nil {
		t.Fatal("Get of a nonexistent id must error")
	}
}

// TestStoreWakeIgnoresFrozenOpenFile is the phantom-resurrection regression
// (P0, 2026-07-24). Post-cutover `close` writes the STORE only, so any
// items/<id>.md left over from before the cutover stays frozen at
// `status: open` forever. While the reads unioned files with the store, that
// frozen copy outranked its own closed store row: 34 long-closed items came
// back as open on this host, `router status` reported 47 open against the
// store's 9, and `pull` handed agents work finished five weeks earlier. With
// the cutover live the store is the sole authority — the file is ignored.
func TestStoreWakeIgnoresFrozenOpenFile(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0") // send pre-cutover so the audit FILE exists
	f := testFacade(t)

	res, err := f.Send("a", "b", "phantom item", "review", "do it")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	filePath := filepath.Join(f.root, "items", res.ID+".md")
	if _, statErr := os.Stat(filePath); statErr != nil {
		t.Fatalf("pre-cutover Send should write the audit file: %v", statErr)
	}

	// Close it from a DIFFERENT router root over the SAME store — exactly how it
	// happens on the host, where a close run from a git worktree finds no file at
	// its own root and updates the store alone. The original file is never
	// touched and stays frozen at `status: open`.
	t.Setenv(routercfg.StoreWakeEnv, "1")
	otherRoot := t.TempDir()
	agents, readErr := os.ReadFile(filepath.Join(f.root, "agents.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if writeErr := os.WriteFile(filepath.Join(otherRoot, "agents.json"), agents, 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	other := New(otherRoot, f.store)
	if closeErr := other.CloseItem("b", res.ID, "done"); closeErr != nil {
		t.Fatalf("CloseItem from another root: %v", closeErr)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read audit file: %v", err)
	}

	if inbox, inboxErr := f.Inbox("b"); inboxErr != nil || len(inbox) != 0 {
		t.Errorf("Inbox = %d items (err %v), want 0 — the frozen file must not resurrect a closed item", len(inbox), inboxErr)
	}
	all, err := f.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	for _, it := range all {
		if it.ID == res.ID && it.Status != "closed" {
			t.Errorf("ListAll reports %s as %q, want closed (store is the authority)", it.ID, it.Status)
		}
	}
	if got, err := f.Get(res.ID); err != nil || got.Status != "closed" {
		t.Errorf("Get status = %q (err %v), want closed", got.Status, err)
	}

	// Guard the premise: if the file ever stops being frozen-open, this test is
	// passing for the wrong reason and must be re-derived, not deleted.
	if !strings.Contains(string(raw), "status: open") {
		t.Fatal("premise broke: the audit file is no longer frozen at `status: open`")
	}
}

// TestCutoverReadsAreExactlyTheStore is codex-pantheon's requested verification
// of the losslessness premise (#315 review). The cutover marker asserts that the
// Phase-4 migration COMPLETED — every file has a store row. This fixture holds
// all three ways the two sources can diverge and proves post-cutover reads
// return exactly the store's ids and statuses, with no reconciliation of
// file-only rows back into the store during a read.
func TestCutoverReadsAreExactlyTheStore(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0") // seed pre-cutover so audit files exist
	f := testFacade(t)
	otherRoot := t.TempDir()
	agents, readErr := os.ReadFile(filepath.Join(f.root, "agents.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if writeErr := os.WriteFile(filepath.Join(otherRoot, "agents.json"), agents, 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	other := New(otherRoot, f.store) // closes store-side only (the worktree split)

	// (a) store-closed / file-open — the phantom that started this.
	phantom, err := f.Send("a", "b", "phantom", "review", "x")
	if err != nil {
		t.Fatal(err)
	}
	// (b) store-open / file-closed — the inverse: a file closed by a pre-facade
	//     binary while its store row stayed open.
	inverse, err := f.Send("a", "b", "inverse", "review", "x")
	if err != nil {
		t.Fatal(err)
	}
	// (c) file-only open — no store row at all (a pre-importer leftover).
	const orphan = "20260101-000000-a-b-file-only-open"
	orphanBody := "---\nfrom: \"a\"\nto: \"b\"\ntitle: \"file only\"\nstatus: open\nopened: 2026-01-01T00:00:00Z\n---\n\n## Instructions\n\nx\n"
	if werr := os.WriteFile(filepath.Join(f.root, "items", orphan+".md"), []byte(orphanBody), 0o644); werr != nil {
		t.Fatal(werr)
	}

	if cerr := other.CloseItem("b", phantom.ID, "done"); cerr != nil { // store only
		t.Fatal(cerr)
	}
	if cerr := work.Close(f.root, inverse.ID, "done"); cerr != nil { // file only
		t.Fatal(cerr)
	}

	// Pre-cutover: the union is unchanged — the file wins where it exists, and
	// the file-only orphan is visible.
	pre, err := f.Inbox("b")
	if err != nil {
		t.Fatal(err)
	}
	preIDs := map[string]bool{}
	for _, it := range pre {
		preIDs[it.ID] = true
	}
	if !preIDs[phantom.ID] || !preIDs[orphan] || preIDs[inverse.ID] {
		t.Errorf("pre-cutover inbox = %v; want the file-open phantom and the file-only orphan, not the file-closed inverse", preIDs)
	}

	// Post-cutover: exactly the store's open rows. The phantom is gone (store
	// says closed), the inverse IS present (store says open), and the file-only
	// orphan is invisible — and stays absent from the store: no read reconciles.
	t.Setenv(routercfg.StoreWakeEnv, "1")
	post, err := f.Inbox("b")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(post))
	for _, it := range post {
		got = append(got, it.ID)
	}
	if len(got) != 1 || got[0] != inverse.ID {
		t.Errorf("post-cutover inbox = %v, want exactly [%s] (the one row the store calls open)", got, inverse.ID)
	}
	if _, serr := f.store.Get(orphan); serr == nil {
		t.Error("a read reconciled the file-only row into the store — reads must never write")
	}
}
