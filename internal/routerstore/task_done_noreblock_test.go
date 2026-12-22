package routerstore

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type doneSnapshot struct {
	status, ref string
	attempts    int
}

func doneTask(t *testing.T) (*SQLiteStore, doneSnapshot) {
	t.Helper()
	s := newTestStore(t)
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.AddTask(Task{Agent: "codex-home", TaskID: "D1", Subject: "done once"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimNextTask("codex-home", "w", "th", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTaskLease(lease.Agent, lease.TaskID, lease.Token, "pr:SirsiMaster/fixture#1"); err != nil {
		t.Fatal(err)
	}
	return s, snapDone(t, s)
}

func snapDone(t *testing.T, s *SQLiteStore) doneSnapshot {
	t.Helper()
	var d doneSnapshot
	if err := s.db.QueryRow(`SELECT status,result_ref,attempts FROM tasks WHERE agent='codex-home' AND task_id='D1'`).Scan(&d.status, &d.ref, &d.attempts); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestUpdateTaskRefusesReblockingDoneTask(t *testing.T) {
	for name, u := range map[string]TaskUpdate{
		"status-blocked": {Status: "blocked", BlockedBy: "x", BlockedBySet: true},
		"blocked-by":     {BlockedBy: "waiting on something", BlockedBySet: true},
		"clear-blocked":  {BlockedBy: "", BlockedBySet: true},
		"status-pending": {Status: "pending"},
	} {
		t.Run(name, func(t *testing.T) {
			s, before := doneTask(t)
			_, err := s.UpdateTask("codex-home", "D1", u)
			if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "terminal tasks cannot be re-blocked") {
				t.Fatalf("want refusal, got %v", err)
			}
			if after := snapDone(t, s); after != before || after.status != "done" {
				t.Fatalf("task changed: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestUpdateTaskOutlineOnDoneTaskStillWorks(t *testing.T) {
	s, before := doneTask(t)
	got, err := s.UpdateTask("codex-home", "D1", TaskUpdate{OutlineSet: true, Outline: "post-hoc notes"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Outline == nil || *got.Outline != "post-hoc notes" {
		t.Fatalf("outline not set: %+v", got.Outline)
	}
	if after := snapDone(t, s); after != before {
		t.Fatalf("receipt/status/attempts changed: %+v -> %+v", before, after)
	}
}
