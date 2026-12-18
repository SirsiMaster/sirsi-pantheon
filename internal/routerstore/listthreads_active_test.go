package routerstore

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// listCountingStore counts whole-registry reads so a test can prove a path no longer makes them.
type listCountingStore struct {
	Store
	full atomic.Int32
}

func (c *listCountingStore) ListThreads() ([]ThreadRecord, error) {
	c.full.Add(1)
	return c.Store.ListThreads()
}

// The service's own answer-role paths (the worker-answer hold on every answer verb, and keepAnswerRole on every
// thread write) used to list the whole registry, history included, on each call; they now read the one row.
func TestAnswerRolePathsDoNotListEveryThread(t *testing.T) {
	var logs strings.Builder
	counter := &listCountingStore{Store: newDst(t)}
	backend, client := ruleHarnessOn(t, "enforce", &logs, counter)
	host, _ := os.Hostname()
	base := time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC).Add(-time.Minute)
	registerThread(t, backend, "thr-worker", "lane-a", host, `{"surface":"worker"}`, base)
	registerThread(t, backend, "thr-granted", "lane-b", host, `{"surface":"worker","answer_role":true}`, base)

	id := func(to string) string {
		t.Helper()
		s, _, err := backend.SendGuarded(SendReq{From: "asker", To: to, Title: "q " + to, Type: "decision", Instructions: "a question?"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// workerAnswerHold: refused for the ungranted worker, allowed for the granted one.
	if err := client("lane-a", "thr-worker").CloseItem(id("lane-a"), "x"); err == nil {
		t.Fatal("ungranted worker must still be refused")
	}
	if err := client("lane-b", "thr-granted").CloseItem(id("lane-b"), "x"); err != nil {
		t.Fatalf("granted worker must still answer: %v", err)
	}
	// keepAnswerRole: a write with no answer_role key keeps the stored grant.
	rec := ThreadRecord{ThreadID: "thr-granted", Agent: "lane-b", Status: "active", Host: host,
		LastSeenAt: base.Add(time.Second).UTC().Format(time.RFC3339Nano), Payload: []byte(`{"surface":"worker"}`)}
	if ok, err := client("lane-b", "thr-granted").UpsertThreadCAS(rec); err != nil || !ok {
		t.Fatalf("old-style heartbeat: ok=%v err=%v", ok, err)
	}
	got, err := counter.Store.GetThreadRecord("thr-granted")
	if err != nil || !strings.Contains(string(got.Payload), `"answer_role":true`) {
		t.Fatalf("grant erased (err=%v): %s", err, got.Payload)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("service listed the whole thread registry %d times on answer-role paths, want 0", n)
	}
}

func TestListNonTerminalThreadsOmitsClosedAndReaped(t *testing.T) {
	s := newDst(t)
	host, _ := os.Hostname()
	now := time.Now()
	for _, st := range []string{"active", "idle", "blocked", "stale-heartbeat", "suspended", "quarantined", "closed", "reaped"} {
		register(t, s, "thr-"+st, "lane", host, st, now)
	}
	got, err := s.ListNonTerminalThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("got %d rows, want the 6 non-terminal ones", len(got))
	}
	for _, r := range got {
		if r.Status == "closed" || r.Status == "reaped" {
			t.Fatalf("terminal row %s returned", r.ThreadID)
		}
	}
	if all, _ := s.ListThreads(); len(all) != 8 {
		t.Fatalf("ListThreads must keep the full history: %d", len(all))
	}
}
