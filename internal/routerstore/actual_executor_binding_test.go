package routerstore

import (
	"strings"
	"testing"
	"time"
)

// A dispatched worker inherits the wake controller's SIRSI_THREAD_ID (the
// dispatcher binding) and then registers its ACTUAL session thread, which the
// session marker (IdentityHook) reports. Claims with the actual thread must be
// bound to it; the dispatcher env must not win.
func actualExecutorHarness(t *testing.T, hookAgent, hookThread string) (*SQLiteStore, *RemoteStore) {
	t.Helper()
	prev := IdentityHook
	t.Cleanup(func() { IdentityHook = prev })
	IdentityHook = func() (string, string) { return hookAgent, hookThread }
	var logs strings.Builder
	store, clients := ruleHarness(t, "enforce", &logs)
	backend := store.(*SQLiteStore)
	if err := backend.AddTask(Task{Agent: "lane", TaskID: "t1", Subject: "actual executor"}); err != nil {
		t.Fatal(err)
	}
	c := clients("lane", "thr-dispatcher")
	now := c.now()
	register(t, backend, "thr-dispatcher", "lane", c.host, "active", now)
	register(t, backend, "thr-child", "lane", c.host, "active", now)
	register(t, backend, "thr-foreign", "other-lane", c.host, "active", now)
	return backend, c
}

func TestDispatchedChildClaimFollowsRegisteredActualThread(t *testing.T) {
	backend, c := actualExecutorHarness(t, "lane", "thr-child")
	lease, err := c.ClaimTask("lane", "t1", "worker", "thr-child", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("claim with the actual registered thread refused (client bound %q): %v", c.threadID, err)
	}
	if owner, err := backend.TaskSession("lane", "t1"); err != nil || owner != c.session.ID {
		t.Fatalf("task not bound to the child's session: %v", err)
	}
}

func TestStandardWorkerStillClaimsWithDispatcherThread(t *testing.T) {
	_, c := actualExecutorHarness(t, "", "") // never registered: no marker
	if c.threadID != "thr-dispatcher" {
		t.Fatalf("client bound %q, want the dispatcher env thread", c.threadID)
	}
	if lease, err := c.ClaimTask("lane", "t1", "worker", "thr-dispatcher", time.Minute); err != nil || lease == nil {
		t.Fatalf("standard dispatcher-thread claim refused: %v", err)
	}
}

func TestChildCannotBindAnotherAgentsOrUnregisteredThread(t *testing.T) {
	for name, hook := range map[string][2]string{
		"marker agent differs from the lane": {"other-lane", "thr-foreign"},
		"marker thread of another agent":     {"lane", "thr-foreign"},
		"marker thread never registered":     {"lane", "thr-forged"},
	} {
		t.Run(name, func(t *testing.T) {
			backend, c := actualExecutorHarness(t, hook[0], hook[1])
			lease, err := c.ClaimTask("lane", "t1", "worker", hook[1], time.Minute)
			if err == nil || lease != nil {
				t.Fatalf("claim bound a thread the child did not register: %v", err)
			}
			if owner, _ := backend.TaskSession("lane", "t1"); owner != "" {
				t.Fatal("refused claim installed a session owner")
			}
		})
	}
}
