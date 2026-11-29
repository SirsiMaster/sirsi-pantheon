package routerstore

import (
	"fmt"
	"testing"
	"time"
)

func wakeFor(t *testing.T, s *SQLiteStore, agent, kind, id string) WakeEvent {
	t.Helper()
	events, err := s.ListWakeEvents(agent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.SourceKind == kind && e.SourceID == id {
			return e
		}
	}
	t.Fatalf("no %s wake for %s", kind, id)
	return WakeEvent{}
}

func countWakes(t *testing.T, s *SQLiteStore) int {
	t.Helper()
	events, err := s.ListWakeEvents("")
	if err != nil {
		t.Fatal(err)
	}
	return len(events)
}

func TestSupersedeStaleWakes(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, s *SQLiteStore) (kind, id string)
		status string
		ref    string
	}{
		{"open item stays pending", func(t *testing.T, s *SQLiteStore) (string, string) {
			id, err := s.Send("a", "lane", "t", "proposal", "x")
			if err != nil {
				t.Fatal(err)
			}
			return "router_item", id
		}, "pending", ""},
		{"closed item superseded", func(t *testing.T, s *SQLiteStore) (string, string) {
			id, err := s.Send("a", "lane", "t", "proposal", "x")
			if err != nil {
				t.Fatal(err)
			}
			if err = s.CloseItem(id, "done"); err != nil {
				t.Fatal(err)
			}
			return "router_item", id
		}, "superseded", "superseded:source-closed"},
		{"acked item superseded", func(t *testing.T, s *SQLiteStore) (string, string) {
			id, err := s.Send("a", "lane", "t", "proposal", "x")
			if err != nil {
				t.Fatal(err)
			}
			if err = s.AckItem(id); err != nil {
				t.Fatal(err)
			}
			return "router_item", id
		}, "superseded", "superseded:source-acked"},
		{"pending task stays pending", func(t *testing.T, s *SQLiteStore) (string, string) {
			if err := s.AddTask(Task{Agent: "lane", TaskID: "p", Subject: "p"}); err != nil {
				t.Fatal(err)
			}
			return "ledger_task", "p"
		}, "pending", ""},
		{"done task superseded", func(t *testing.T, s *SQLiteStore) (string, string) {
			if err := s.AddTask(Task{Agent: "lane", TaskID: "d", Subject: "d"}); err != nil {
				t.Fatal(err)
			}
			l, err := s.ClaimTask("lane", "d", "w", "thr", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.CompleteTaskLease("lane", "d", l.Token, "pr:SirsiMaster/fixture#1"); err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`UPDATE wake_events SET status='pending',lease_token='',lease_expires='' WHERE source_id='d'`); err != nil {
				t.Fatal(err)
			}
			return "ledger_task", "d"
		}, "superseded", "superseded:source-done"},
		{"withdrawn task superseded", func(t *testing.T, s *SQLiteStore) (string, string) {
			if err := s.AddTask(Task{Agent: "lane", TaskID: "w", Subject: "w"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE tasks SET status='withdrawn' WHERE task_id='w'`); err != nil {
				t.Fatal(err)
			}
			return "ledger_task", "w"
		}, "superseded", "superseded:source-done"},
		{"leased wake for closed item untouched", func(t *testing.T, s *SQLiteStore) (string, string) {
			id, err := s.Send("a", "lane", "t", "proposal", "x")
			if err != nil {
				t.Fatal(err)
			}
			if err = s.CloseItem(id, "done"); err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`UPDATE wake_events SET status='leased',lease_token='tok',lease_expires='2999-01-01T00:00:00Z' WHERE source_id=?`, id); err != nil {
				t.Fatal(err)
			}
			return "router_item", id
		}, "leased", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			usePostgresFixtureClock(t, s)
			kind, id := tc.setup(t, s)
			before := countWakes(t, s)
			if _, err := s.SupersedeStaleWakes("lane"); err != nil {
				t.Fatal(err)
			}
			if after := countWakes(t, s); after != before {
				t.Fatalf("rows deleted/added: %d -> %d", before, after)
			}
			e := wakeFor(t, s, "lane", kind, id)
			if e.Status != tc.status || e.AckRef != tc.ref {
				t.Fatalf("status=%q ack_ref=%q want %q %q", e.Status, e.AckRef, tc.status, tc.ref)
			}
		})
	}
}

func TestSupersedeCoalescesLaneWakes(t *testing.T) {
	s := newTestStore(t)
	for i := 1; i <= 3; i++ {
		ts := fmt.Sprintf("2026-07-02T10:00:0%dZ", i)
		if _, err := s.db.Exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated) VALUES(?,?,?,?,?,?,?,?)`,
			fmt.Sprintf("e%d", i), fmt.Sprintf("k%d", i), "lane", "lane", "lane", "r", ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	// another agent's lane wake must not be coalesced against this agent's
	if _, err := s.db.Exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated) VALUES('x','kx','other','lane','other','r','2026-07-02T09:00:00Z','2026-07-02T09:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	n, err := s.SupersedeStaleWakes("lane")
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	got := map[string]string{}
	events, _ := s.ListWakeEvents("")
	for _, e := range events {
		got[e.EventID] = e.Status
	}
	want := map[string]string{"e1": "superseded", "e2": "superseded", "e3": "pending", "x": "pending"}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s=%q want %q (all %v)", k, got[k], v, got)
		}
	}
	// reconcile reports the count and is idempotent
	if n, _ = s.SupersedeStaleWakes("lane"); n != 0 {
		t.Fatalf("second pass n=%d", n)
	}
}

func TestReconcileReportsSuperseded(t *testing.T) {
	s := newTestStore(t)
	id, err := s.Send("a", "lane", "t", "proposal", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CloseItem(id, "done"); err != nil {
		t.Fatal(err)
	}
	rep, err := s.ReconcileOperationalState("lane", true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.WakeEventsSuperseded < 1 {
		t.Fatalf("WakeEventsSuperseded=%d", rep.WakeEventsSuperseded)
	}
}
