package routerstore

import "testing"

func addTaskWithStatus(t *testing.T, s *SQLiteStore, id, status, blockedBy string) {
	t.Helper()
	if err := s.AddTask(Task{Agent: "codex-home", TaskID: id, Subject: id, Status: status, BlockedBy: blockedBy}); err != nil {
		t.Fatal(err)
	}
}

// Clearing the reason on a blocked row must make it claimable (it used to stay
// status=blocked with no reason: stranded, no worker ever claims it).
func TestClearBlockedByOnBlockedRowMakesItClaimable(t *testing.T) {
	s := newTestStore(t)
	addTaskWithStatus(t, s, "B1", "blocked", "waiting on owner")

	got, err := s.UpdateTask("codex-home", "B1", TaskUpdate{BlockedBySet: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || got.BlockedBy != "" {
		t.Fatalf("want pending/no reason, got %q/%q", got.Status, got.BlockedBy)
	}
	lease, err := s.ClaimNextTask("codex-home", "w", "th", 60_000_000_000)
	if err != nil || lease == nil || lease.TaskID != "B1" {
		t.Fatalf("cleared row must be claimable: lease=%v err=%v", lease, err)
	}
}

func TestClearBlockedByStatusRules(t *testing.T) {
	s := newTestStore(t)
	addTaskWithStatus(t, s, "E1", "blocked", "x")
	addTaskWithStatus(t, s, "P1", "pending", "other")
	addTaskWithStatus(t, s, "B2", "blocked", "x")

	// explicit --status wins
	if got, err := s.UpdateTask("codex-home", "E1", TaskUpdate{BlockedBySet: true, Status: "blocked"}); err != nil || got.Status != "blocked" {
		t.Fatalf("explicit status must win: %v %v", got.Status, err)
	}
	// non-blocked status unaffected
	if got, err := s.UpdateTask("codex-home", "P1", TaskUpdate{BlockedBySet: true}); err != nil || got.Status != "pending" || got.BlockedBy != "" {
		t.Fatalf("pending row: %+v %v", got, err)
	}
	// setting a non-empty reason leaves a blocked row blocked
	if got, err := s.UpdateTask("codex-home", "B2", TaskUpdate{BlockedBySet: true, BlockedBy: "new reason"}); err != nil || got.Status != "blocked" || got.BlockedBy != "new reason" {
		t.Fatalf("non-empty reason: %+v %v", got, err)
	}
	// not setting blocked-by at all leaves a blocked row blocked
	if got, err := s.UpdateTask("codex-home", "B2", TaskUpdate{Phase: "p"}); err != nil || got.Status != "blocked" {
		t.Fatalf("unrelated update: %+v %v", got, err)
	}
}

// At the attempt limit the row becomes pending but is still not claimable:
// claim rules are unchanged.
func TestClearBlockedByAtAttemptLimitStaysUnclaimable(t *testing.T) {
	s := newTestStore(t)
	addTaskWithStatus(t, s, "X1", "blocked", "x")
	if _, err := s.db.Exec(`UPDATE tasks SET attempts=? WHERE task_id='X1';`, MaxRetriesPerItem); err != nil {
		t.Fatal(err)
	}
	got, err := s.UpdateTask("codex-home", "X1", TaskUpdate{BlockedBySet: true})
	if err != nil || got.Status != "pending" {
		t.Fatalf("%+v %v", got, err)
	}
	if lease, err := s.ClaimNextTask("codex-home", "w", "th", 60_000_000_000); err == nil && lease != nil {
		t.Fatalf("exhausted row must stay unclaimable, claimed %v", lease.TaskID)
	}
}
