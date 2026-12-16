package routerstore

import (
	"testing"
	"time"
)

func TestReconcileCreatesTaskForRequirementAndRejectsFalseDone(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	s.now = func() time.Time { return now }
	req, err := s.AddRequirement("event supervisor", "ADR-061", "R4", "codex-home")
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.ReconcileOperationalState("codex-home", true)
	if err != nil {
		t.Fatal(err)
	}
	if report.RequirementTasksCreated != 1 {
		t.Fatalf("missing requirement task repair: %+v", report)
	}
	if _, ifErr1 := s.db.Exec(`UPDATE tasks SET status='done',result_ref='' WHERE agent=? AND task_id=?`, "codex-home", "requirement/"+req.ID); ifErr1 != nil {
		t.Fatal(ifErr1)
	}
	now = now.Add(time.Second)
	report, err = s.ReconcileOperationalState("codex-home", true)
	if err != nil {
		t.Fatal(err)
	}
	if report.FalseDoneRejected != 1 {
		t.Fatalf("false done not rejected: %+v", report)
	}
	task, _ := s.GetTask("codex-home", "requirement/"+req.ID)
	if task.Status != "in-progress" {
		t.Fatalf("false done survived: %+v", task)
	}
}

func TestReconcileExpiresOrphanTaskAndWakeLeases(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	s.now = func() time.Time { return now }
	if ifErr2 := s.MarkRequirementAudit("codex-home", "audit://empty"); ifErr2 != nil {
		t.Fatal(ifErr2)
	}
	if ifErr3 := s.AddTask(Task{Agent: "codex-home", TaskID: "T", Subject: "work"}); ifErr3 != nil {
		t.Fatal(ifErr3)
	}
	if _, ifErr4 := s.ClaimNextTask("codex-home", "worker", "thread", time.Minute); ifErr4 != nil {
		t.Fatal(ifErr4)
	}
	// The real claim now acknowledges T's source. A wake orphan must belong
	// to different, still-unclaimed work rather than pin the old missing-ACK bug.
	if err := s.AddTask(Task{Agent: "codex-home", TaskID: "wake-only", Subject: "unclaimed wake work"}); err != nil {
		t.Fatal(err)
	}
	if wake, err := s.ClaimWakeEvent(time.Minute); err != nil || wake.SourceID != "wake-only" {
		t.Fatalf("independent wake orphan = %+v, %v", wake, err)
	}
	now = now.Add(2 * time.Minute)
	report, err := s.ReconcileOperationalState("codex-home", true)
	if err != nil {
		t.Fatal(err)
	}
	if report.ExpiredTaskLeases != 1 || report.ExpiredWakeLeases != 1 {
		t.Fatalf("orphan leases not expired: %+v", report)
	}
}

func TestReconcileRepairsLeaseOnNonActiveTask(t *testing.T) {
	s := newTestStore(t)
	now := time.Date(2026, 8, 6, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.MarkRequirementAudit("codex-home", "audit://empty"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "codex-home", TaskID: "poisoned", Subject: "repair", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	// Inject impossible ownership directly — simulates an older binary that
	// left ownership on a pending row after transitioning from in-progress.
	if _, err := s.db.Exec(`UPDATE tasks SET lease_token='stale-token',lease_expires=?,claimed_by='old-worker',thread_id='old-thread' WHERE agent='codex-home' AND task_id='poisoned';`, now.Add(-time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	report, err := s.ReconcileOperationalState("codex-home", true)
	if err != nil {
		t.Fatal(err)
	}
	if report.RepairedNonActiveLeases != 1 {
		t.Fatalf("doctor reconciliation did not report poison repair: %+v", report)
	}
	if report.ExpiredTaskLeases != 0 {
		t.Fatalf("repair incorrectly counted as expired lease: %+v", report)
	}
	// After reconciliation the row must be exactly claimable without operator
	// touching SQLite directly.
	if _, err := s.ClaimTask("codex-home", "poisoned", "new-worker", "new-thread", time.Minute); err != nil {
		t.Fatalf("reconciled task is not exactly claimable: %v", err)
	}
}
