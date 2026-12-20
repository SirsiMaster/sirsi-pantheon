package routerstore

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// dispatchMatrix builds a lane whose rows cover every input of the dispatchable
// rule. Lease states come from the real claim/release/yield methods; only the
// terminal statuses and the retry ceiling (which need a receipt / three failed
// runs) are written directly.
func dispatchMatrix(t *testing.T, s *SQLiteStore, agent string) {
	t.Helper()
	if err := s.MarkRequirementAudit(agent, "audit://empty"); err != nil {
		t.Fatal(err)
	}
	add := func(a, id, status, party, blockedBy string) {
		t.Helper()
		if err := s.AddTask(Task{Agent: a, TaskID: id, Subject: id, Status: status, ResponsibleParty: party, BlockedBy: blockedBy}); err != nil {
			t.Fatal(err)
		}
		if party == "" {
			if _, err := s.db.Exec(`UPDATE tasks SET responsible_party='' WHERE agent=? AND task_id=?;`, a, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	setDone := func(a, id string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE tasks SET status='done' WHERE agent=? AND task_id=?;`, a, id); err != nil {
			t.Fatal(err)
		}
	}
	add(agent, "dep-done", "pending", "self", "")
	setDone(agent, "dep-done")
	add(agent, "dep-open", "pending", "self", "")
	add("other", "only-other", "pending", "self", "")
	setDone("other", "only-other")

	n := 0
	deps := []string{"", "dep-done", "dep-open", "no-such-task", "waiting on owner", "only-other"}
	for _, status := range []string{"pending", "in-progress", "blocked", "done", "canceled", "withdrawn"} {
		for _, dep := range deps {
			for _, party := range []string{"", "self", agent, "owner", "other"} {
				n++
				id := fmt.Sprintf("m%03d", n)
				add(agent, id, "pending", party, dep)
				if status != "pending" { // terminal ones need a receipt through the API
					if _, err := s.db.Exec(`UPDATE tasks SET status=? WHERE agent=? AND task_id=?;`, status, agent, id); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}

	// Lease and attempts states, all otherwise dispatchable.
	for _, id := range []string{"lease-live", "lease-expired", "lease-owner", "released", "yielded", "two-attempts", "ceiling", "plain"} {
		party := "self"
		if id == "lease-owner" {
			party = "owner"
		}
		add(agent, id, "pending", party, "")
	}
	claim := func(id string, ttl time.Duration) *TaskLease {
		t.Helper()
		l, err := s.ClaimTask(agent, id, "w", "thr", ttl)
		if err != nil {
			t.Fatalf("claim %s: %v", id, err)
		}
		return l
	}
	claim("lease-live", 20*time.Minute)
	claim("lease-owner", 20*time.Minute)
	claim("lease-expired", time.Minute)
	l := claim("released", 20*time.Minute)
	if err := s.ReleaseTaskLease(agent, "released", l.Token, "retry"); err != nil {
		t.Fatal(err)
	}
	l = claim("yielded", 20*time.Minute)
	if err := s.YieldTaskLease(agent, "yielded", l.Token, "clean", "evidence", ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		l = claim("two-attempts", 20*time.Minute)
		if err := s.ReleaseTaskLease(agent, "two-attempts", l.Token, "retry"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET attempts=? WHERE agent=? AND task_id='ceiling';`, MaxRetriesPerItem, agent); err != nil {
		t.Fatal(err)
	}
	// Let the short lease lapse; the long ones stay live. No claim may follow:
	// a claim pass would clear the expired lease (that is what "recorded" means).
	fixed := s.clock()
	s.now = func() time.Time { return fixed.Add(10 * time.Minute) }
}

func ids(ts []Task) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.TaskID)
	}
	return out
}

func TestDispatchableTasksParityWithTaskEligibility(t *testing.T) {
	s := newTestStore(t)
	agent := "lane"
	dispatchMatrix(t, s, agent)

	// The full ledger, other agent included: the function must pick its agent.
	all, err := s.ListTasks("")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	byID := map[string]Task{}
	for _, tk := range all {
		if tk.Agent == agent {
			byID[tk.TaskID] = tk
		}
	}
	for _, tk := range all {
		if tk.Agent != agent {
			continue
		}
		e, eerr := s.TaskEligibility(agent, tk.TaskID)
		if eerr != nil {
			t.Fatal(eerr)
		}
		if e.Dispatchable {
			want = append(want, tk.TaskID)
			if !taskMayDispatch(tk, byID) {
				t.Errorf("%s is dispatchable but the local prefilter ruled it out", tk.TaskID)
			}
		}
	}
	st, err := s.RunnableFor(agent)
	if err != nil {
		t.Fatal(err)
	}
	if st.DispatchableLedgerTasks != len(want) || len(want) < 10 {
		t.Fatalf("sanity: RunnableFor=%d TaskEligibility=%d", st.DispatchableLedgerTasks, len(want))
	}
	// plain, released, yielded, two-attempts must be in; leases and ceiling out.
	in := map[string]bool{}
	for _, id := range want {
		in[id] = true
	}
	for id, wantIn := range map[string]bool{"plain": true, "released": true, "yielded": true, "two-attempts": true,
		"lease-live": false, "lease-expired": false, "lease-owner": false, "ceiling": false, "dep-done": false, "dep-open": true} {
		if in[id] != wantIn {
			t.Errorf("%s dispatchable=%v, want %v", id, in[id], wantIn)
		}
	}

	calls := 0
	eligible := func(id string) (bool, error) {
		calls++
		e, err := s.TaskEligibility(agent, id)
		return e.Dispatchable, err
	}
	for name, count := range map[string]func() (int, error){
		"service count": func() (int, error) { st, err := s.RunnableFor(agent); return st.DispatchableLedgerTasks, err },
		"no count":      func() (int, error) { return -1, nil }, // forces the per-row path
	} {
		calls = 0
		got, err := DispatchableTasks(all, agent, count, eligible)
		if err != nil {
			t.Fatal(err)
		}
		g, w := ids(got), append([]string(nil), want...)
		sort.Strings(g)
		sort.Strings(w)
		if fmt.Sprint(g) != fmt.Sprint(w) {
			t.Errorf("%s: local = %v\nTaskEligibility = %v", name, g, w)
		}
		t.Logf("%s: %d rows, %d per-row calls", name, len(got), calls)
	}
}

// With nothing leased or exhausted, the local rule plus one count settles the
// lane with no per-row call at all.
func TestDispatchableTasksOrdinaryLaneNeedsNoPerRowCall(t *testing.T) {
	s := newTestStore(t)
	agent := "lane"
	if err := s.MarkRequirementAudit(agent, "audit://empty"); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []Task{
		{Agent: agent, TaskID: "a", Subject: "a"},
		{Agent: agent, TaskID: "b", Subject: "b", BlockedBy: "a"},
		{Agent: agent, TaskID: "c", Subject: "c", BlockedBy: "waiting on owner"},
		{Agent: agent, TaskID: "d", Subject: "d", ResponsibleParty: "owner"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := s.ListTasks(agent)
	got, err := DispatchableTasks(all, agent,
		func() (int, error) { st, err := s.RunnableFor(agent); return st.DispatchableLedgerTasks, err },
		func(id string) (bool, error) { t.Errorf("per-row call for %s", id); return false, nil })
	if err != nil || fmt.Sprint(ids(got)) != "[a]" {
		t.Fatalf("got %v, %v; want [a]", ids(got), err)
	}
}
