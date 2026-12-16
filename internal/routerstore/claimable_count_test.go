package routerstore

import (
	"errors"
	"testing"
	"time"
)

// An exhausted task (attempts at the ceiling) is refused by claim, so it must
// not count as claimable/dispatchable or backfill a wake; it stays actionable
// and is reported in ExhaustedLedgerTasks so the lane is never read as COMPLETE.
func TestExhaustedTaskNotClaimableOrDispatchable(t *testing.T) {
	s := newTestStore(t)
	agent := "sirsi-software-admin"
	if err := s.MarkRequirementAudit(agent, "audit://empty"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: agent, TaskID: "exhausted", Subject: "x", ResponsibleParty: "self"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET attempts=? WHERE agent=? AND task_id='exhausted';`, MaxRetriesPerItem, agent); err != nil {
		t.Fatal(err)
	}

	st, err := s.RunnableFor(agent)
	if err != nil {
		t.Fatal(err)
	}
	if st.DispatchableLedgerTasks != 0 || st.ClaimableLedgerTasks != 0 {
		t.Fatalf("exhausted task counted: %+v", st)
	}
	if st.ActionableLedgerTasks != 1 || st.ExhaustedLedgerTasks != 1 || st.LeasedLedgerTasks != 0 || !st.Runnable {
		t.Fatalf("exhausted task must stay actionable/visible, not leased: %+v", st)
	}
	// The count now equals what claim would lease: nothing.
	if _, err = s.ClaimNextTask(agent, "w", "thr", time.Minute); !errors.Is(err, ErrNoClaimableTask) {
		t.Fatalf("claim = %v, want ErrNoClaimableTask", err)
	}
	// Reconcile must not backfill a wake for a task claim would refuse.
	rec, err := s.ReconcileOperationalState(agent, true)
	if err != nil {
		t.Fatal(err)
	}
	if rec.WakeEventsCreated != 0 {
		t.Fatalf("exhausted task backfilled a wake: %+v", rec)
	}
	// Reasons stay reachable through task why.
	if e, _ := s.TaskEligibility(agent, "exhausted"); e.Claimable || e.Dispatchable {
		t.Fatalf("eligibility disagrees with count: %+v", e)
	}
}

// Dispatchable count == what ClaimNextTask leases, across blocked, leased,
// owner-responsible and exhausted rows.
func TestDispatchableCountMatchesClaim(t *testing.T) {
	s := newTestStore(t)
	agent := "lane"
	if err := s.MarkRequirementAudit(agent, "audit://empty"); err != nil {
		t.Fatal(err)
	}
	add := func(id, party, blockedBy string) {
		t.Helper()
		if err := s.AddTask(Task{Agent: agent, TaskID: id, Subject: id, ResponsibleParty: party, BlockedBy: blockedBy}); err != nil {
			t.Fatal(err)
		}
	}
	add("ok", "self", "")
	add("exhausted", "self", "")
	add("blocked", "self", "waiting on owner")
	add("owner", "owner", "")
	if _, err := s.db.Exec(`UPDATE tasks SET attempts=? WHERE agent=? AND task_id='exhausted';`, MaxRetriesPerItem, agent); err != nil {
		t.Fatal(err)
	}
	st, _ := s.RunnableFor(agent)
	if st.DispatchableLedgerTasks != 1 {
		t.Fatalf("dispatchable = %d, want 1: %+v", st.DispatchableLedgerTasks, st)
	}
	if st.ExhaustedLedgerTasks != 1 {
		t.Fatalf("exhausted = %d, want 1: %+v", st.ExhaustedLedgerTasks, st)
	}
	l, err := s.ClaimNextTask(agent, "w", "thr", time.Minute)
	if err != nil || l.TaskID != "ok" {
		t.Fatalf("claim = %+v, %v; want ok", l, err)
	}
	st, _ = s.RunnableFor(agent)
	if st.DispatchableLedgerTasks != 0 || st.LeasedLedgerTasks != 1 || st.ExhaustedLedgerTasks != 1 {
		t.Fatalf("after claim: %+v", st)
	}
}
