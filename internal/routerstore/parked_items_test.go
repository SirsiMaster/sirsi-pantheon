package routerstore

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// parkedFixture seeds one item to agent plus a same-id task row, then returns the
// parked count RunnableFor reports. Each case isolates ONE condition.
func parkedCount(t *testing.T, s *SQLiteStore, agent string) RunnableState {
	t.Helper()
	st, err := s.RunnableFor(agent)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func parkedItem(t *testing.T, s *SQLiteStore, to string, ack bool) string {
	t.Helper()
	id, err := s.Send("owner", to, "item "+to, "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if ack {
		if err = s.AckItem(id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func parkedRow(t *testing.T, s *SQLiteStore, agent, id, blockedBy string) {
	t.Helper()
	if err := s.AddTask(Task{Agent: agent, TaskID: id, Subject: id, ResponsibleParty: agent, BlockedBy: blockedBy}); err != nil {
		t.Fatal(err)
	}
}

func TestParkedOpenItemsEachConditionAlone(t *testing.T) {
	const agent = "lane-a"
	set := func(t *testing.T, s *SQLiteStore, id, col string, v any) {
		t.Helper()
		if _, err := s.exec(`UPDATE tasks SET `+col+`=? WHERE agent=? AND task_id=?;`, v, agent, id); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		ack   bool
		build func(t *testing.T, s *SQLiteStore, id string)
		want  int
	}{
		{"free-text blocker", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "Authorized installer from Ra")
		}, 1},
		{"blocker is an unfinished task", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, "dep", "")
			parkedRow(t, s, agent, id, "dep")
		}, 1},
		{"blocker is a finished task (resolved)", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, "dep", "")
			set(t, s, "dep", "status", "done")
			parkedRow(t, s, agent, id, "dep")
		}, 0},
		{"status blocked", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "")
			set(t, s, id, "status", "blocked")
		}, 1},
		{"in-progress with a blocker", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "x")
			set(t, s, id, "status", "in-progress")
		}, 1},
		{"retry ceiling", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "")
			set(t, s, id, "attempts", MaxRetriesPerItem)
		}, 1},
		{"below the retry ceiling", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "")
			set(t, s, id, "attempts", MaxRetriesPerItem-1)
		}, 0},
		{"unacknowledged item", false, func(t *testing.T, s *SQLiteStore, id string) { parkedRow(t, s, agent, id, "blocker") }, 0},
		{"no task row", true, func(t *testing.T, s *SQLiteStore, id string) {}, 0},
		{"claimable row", true, func(t *testing.T, s *SQLiteStore, id string) { parkedRow(t, s, agent, id, "") }, 0},
		{"another agent's row with the same id", true, func(t *testing.T, s *SQLiteStore, id string) {
			if err := s.AddTask(Task{Agent: "lane-b", TaskID: id, Subject: id, BlockedBy: "x"}); err != nil {
				t.Fatal(err)
			}
		}, 0},
		{"live lease on a blocked row", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "")
			if _, err := s.ClaimTask(agent, id, "w", "thr-1", 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateTask(agent, id, TaskUpdate{BlockedBy: "x", BlockedBySet: true}); err != nil {
				t.Fatal(err)
			}
		}, 0},
		{"expired lease on a blocked row", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "")
			if _, err := s.ClaimTask(agent, id, "w", "thr-1", 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateTask(agent, id, TaskUpdate{BlockedBy: "x", BlockedBySet: true}); err != nil {
				t.Fatal(err)
			}
			set(t, s, id, "lease_expires", "2000-01-01T00:00:00Z")
		}, 0},
	}
	for _, status := range []string{"done", "canceled", "withdrawn"} {
		cases = append(cases, struct {
			name  string
			ack   bool
			build func(t *testing.T, s *SQLiteStore, id string)
			want  int
		}{status + " row", true, func(t *testing.T, s *SQLiteStore, id string) {
			parkedRow(t, s, agent, id, "x")
			set(t, s, id, "attempts", MaxRetriesPerItem)
			set(t, s, id, "status", status)
		}, 0})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTestStore(t)
			id := parkedItem(t, s, agent, c.ack)
			c.build(t, s, id)
			st := parkedCount(t, s, agent)
			if st.ParkedOpenItems != c.want {
				t.Fatalf("parked = %d, want %d: %+v", st.ParkedOpenItems, c.want, st)
			}
			// The item stays open and counted everywhere else, parked or not.
			if st.OpenRouterItems != 1 {
				t.Fatalf("OpenRouterItems = %d, want 1 (parking must not change it): %+v", st.OpenRouterItems, st)
			}
		})
	}
}

// Closed items never count, and clearing the blocker un-parks with no new message.
func TestParkedOpenItemsClearedBlockerAndClosedItem(t *testing.T) {
	const agent = "lane-a"
	s := newTestStore(t)
	id := parkedItem(t, s, agent, true)
	parkedRow(t, s, agent, id, "waiting")
	if got := parkedCount(t, s, agent); got.ParkedOpenItems != 1 || !got.Runnable {
		t.Fatalf("parked item: %+v", got)
	}
	if _, err := s.UpdateTask(agent, id, TaskUpdate{BlockedBySet: true}); err != nil {
		t.Fatal(err)
	}
	if got := parkedCount(t, s, agent); got.ParkedOpenItems != 0 || got.DispatchableLedgerTasks != 1 {
		t.Fatalf("blocker cleared: %+v", got)
	}
	if _, err := s.UpdateTask(agent, id, TaskUpdate{BlockedBy: "again", BlockedBySet: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(id, "answered"); err != nil {
		t.Fatal(err)
	}
	if got := parkedCount(t, s, agent); got.ParkedOpenItems != 0 {
		t.Fatalf("closed item still parked: %+v", got)
	}
}

// Other counts and Runnable are exactly what they were: parking only adds a field.
func TestParkedOpenItemsLeavesOtherCountsAlone(t *testing.T) {
	const agent = "lane-a"
	s := newTestStore(t)
	if err := s.MarkRequirementAudit(agent, "audit://empty"); err != nil {
		t.Fatal(err)
	}
	id := parkedItem(t, s, agent, true)
	parkedRow(t, s, agent, id, "waiting")
	st := parkedCount(t, s, agent)
	if st.OpenRouterItems != 1 || st.ActionableLedgerTasks != 0 || st.ClaimableLedgerTasks != 0 || st.DispatchableLedgerTasks != 0 || !st.Runnable {
		t.Fatalf("existing counts changed: %+v", st)
	}
}

// Wire compatibility, all four combinations of old/new client and service.
func TestParkedOpenItemsWireCompatibility(t *testing.T) {
	// old service -> new client: the field is absent, the client reads 0 (old behavior)
	var fromOld RunnableState
	oldJSON := `{"agent":"a","open_router_items":3,"actionable_ledger_tasks":1,"claimable_ledger_tasks":1,"dispatchable_ledger_tasks":1,"leased_ledger_tasks":0,"exhausted_ledger_tasks":0,"unmet_requirements":0,"requirement_audit_needed":false,"runnable":true}`
	if err := json.Unmarshal([]byte(oldJSON), &fromOld); err != nil || fromOld.ParkedOpenItems != 0 || fromOld.OpenRouterItems != 3 {
		t.Fatalf("old service payload: %+v err=%v", fromOld, err)
	}
	// new service -> old client: an extra key is ignored by a struct without the field
	b, err := json.Marshal(RunnableState{Agent: "a", OpenRouterItems: 3, ParkedOpenItems: 2, Runnable: true})
	if err != nil || !strings.Contains(string(b), `"parked_open_items":2`) {
		t.Fatalf("new service payload: %s err=%v", b, err)
	}
	var oldClient struct {
		Agent           string `json:"agent"`
		OpenRouterItems int    `json:"open_router_items"`
		Runnable        bool   `json:"runnable"`
	}
	if err = json.Unmarshal(b, &oldClient); err != nil || oldClient.OpenRouterItems != 3 || !oldClient.Runnable {
		t.Fatalf("old client reading new payload: %+v err=%v", oldClient, err)
	}
}

// The real wire: a RemoteStore round trip carries the count end to end.
func TestRemoteRunnableForCarriesParkedOpenItems(t *testing.T) {
	const agent = "lane-a"
	backend, rs := remoteHarness(t)
	sq, ok := backend.(*SQLiteStore)
	if !ok {
		t.Skip("backend is not the concrete store")
	}
	id := parkedItem(t, sq, agent, true)
	parkedRow(t, sq, agent, id, "waiting")
	st, err := rs.RunnableFor(agent)
	if err != nil {
		t.Fatalf("RunnableFor over the wire: %v", err)
	}
	if st.ParkedOpenItems != 1 || st.OpenRouterItems != 1 {
		t.Fatalf("remote state: %+v", st)
	}
}
