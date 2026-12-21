package routerstore

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The sandboxed (codex-compasspoint-contract) child can write no marker anywhere,
// so IdentityHook yields nothing. Its actual thread must still be found from the
// service's own record, by the session id it registered with.
func lookupHarness(t *testing.T, sessionID string) (*SQLiteStore, *RemoteStore) {
	t.Helper()
	prevID, prevSess := IdentityHook, SessionIDHook
	t.Cleanup(func() { IdentityHook, SessionIDHook = prevID, prevSess })
	IdentityHook = func() (string, string) { return "", "" } // both marker dirs unwritable/empty
	SessionIDHook = func() string { return sessionID }
	var logs strings.Builder
	store, clients := ruleHarness(t, "enforce", &logs)
	backend := store.(*SQLiteStore)
	if err := backend.AddTask(Task{Agent: "lane", TaskID: "t1", Subject: "lookup"}); err != nil {
		t.Fatal(err)
	}
	c := clients("lane", "thr-dispatcher")
	now := c.now()
	reg := func(thread, agent, session string, seen time.Time) {
		if err := backend.UpsertThreads([]ThreadRecord{{ThreadID: thread, Agent: agent, Status: "active",
			LastSeenAt: seen.UTC().Format(time.RFC3339Nano), Host: c.host,
			Payload: []byte(fmt.Sprintf(`{"session_id":%q}`, session))}}); err != nil {
			t.Fatal(err)
		}
	}
	reg("thr-dispatcher", "lane", "", now)
	reg("thr-child", "lane", "sess-child", now)
	reg("thr-foreign", "other-lane", "sess-child", now)
	reg("thr-other-session", "lane", "sess-other", now)
	reg("thr-stale", "lane", "sess-stale", now.Add(-time.Hour))
	return backend, c
}

func TestLookupBindsChildToItsRegisteredSessionThread(t *testing.T) {
	backend, c := lookupHarness(t, "sess-child")
	lease, err := c.ClaimTask("lane", "t1", "worker", "thr-child", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("claim with the registered session thread refused (bound %q): %v", c.threadID, err)
	}
	if owner, err := backend.TaskSession("lane", "t1"); err != nil || owner != c.session.ID {
		t.Fatalf("task not bound to the child's session: %v", err)
	}
}

func TestInheritedProviderHintCanOverrideExecutorWithoutMarker(t *testing.T) {
	_, c := lookupHarness(t, "sess-child")
	lease, err := c.ClaimTask("lane", "t1", "worker", "thr-dispatcher", time.Minute)
	if err == nil || lease != nil || c.threadID != "thr-child" {
		t.Fatalf("expected inherited provider lookup to rebind and refuse original thread: bound=%q err=%v", c.threadID, err)
	}
}

func TestLookupLeavesStandardWorkersOnDispatcherThread(t *testing.T) {
	for name, sid := range map[string]string{"no session id": "", "session registered nothing": "sess-none"} {
		t.Run(name, func(t *testing.T) {
			_, c := lookupHarness(t, sid)
			if lease, err := c.ClaimTask("lane", "t1", "worker", "thr-dispatcher", time.Minute); err != nil || lease == nil {
				t.Fatalf("dispatcher-thread claim refused: %v", err)
			}
		})
	}
}

func TestLookupNeverAdoptsForeignOtherSessionOrStaleThreads(t *testing.T) {
	for name, tc := range map[string]struct{ session, thread string }{
		"other agent's thread, same session id": {"sess-child", "thr-foreign"},
		"thread of a different session":         {"sess-nope", "thr-other-session"},
		"stale thread of this session":          {"sess-stale", "thr-stale"},
	} {
		t.Run(name, func(t *testing.T) {
			backend, c := lookupHarness(t, tc.session)
			lease, err := c.ClaimTask("lane", "t1", "worker", tc.thread, time.Minute)
			if err == nil || lease != nil {
				t.Fatalf("claim bound a thread this session may not hold: %v", err)
			}
			if owner, _ := backend.TaskSession("lane", "t1"); owner != "" {
				t.Fatal("refused claim installed a session owner")
			}
		})
	}
}
