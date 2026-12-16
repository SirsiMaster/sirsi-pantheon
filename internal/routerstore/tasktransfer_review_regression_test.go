package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type callbackReceiptVerifier func(kind, value string) error

func (f callbackReceiptVerifier) Verify(_ context.Context, kind, value string) error {
	return f(kind, value)
}

func TestTransferRejectsStaleSourceWrites(t *testing.T) {
	for _, stale := range []Task{
		{Agent: "old", TaskID: "blocker", Subject: "reused identity"},
		{Agent: "old", TaskID: "late-child", Subject: "late dependent", BlockedBy: "blocker"},
	} {
		t.Run(stale.TaskID, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
				t.Fatal(err)
			}
			if err := s.AddTask(stale); err == nil {
				t.Fatalf("accepted stale source write: %+v", stale)
			}
			if err := s.AddTask(Task{Agent: "old", TaskID: "independent", Subject: "unrelated"}); err != nil {
				t.Fatalf("unrelated write rejected: %v", err)
			}
		})
	}
}

func TestReverseRejectsStaleSuccessorWrites(t *testing.T) {
	for _, stale := range []Task{
		{Agent: "new", TaskID: "blocker", Subject: "reused identity"},
		{Agent: "new", TaskID: "late-child", Subject: "late dependent", BlockedBy: "blocker"},
	} {
		t.Run(stale.TaskID, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
				t.Fatal(err)
			}
			if task, err := s.GetTask("old", "blocker"); err != nil || task.Subject != "original" {
				t.Fatalf("original not restored: %+v %v", task, err)
			}
			if err := s.AddTask(stale); err == nil {
				t.Fatalf("accepted stale successor write: %+v", stale)
			}
			if err := s.AddTask(Task{Agent: "new", TaskID: "independent", Subject: "unrelated"}); err != nil {
				t.Fatalf("unrelated write rejected: %v", err)
			}
		})
	}
}

func TestTransferRejectsStaleTaskWakeCreation(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%v", reverse), func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
				t.Fatal(err)
			}
			retired := "old"
			if reverse {
				if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
					t.Fatal(err)
				}
				retired = "new"
			}
			_, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES(?,?,?,?,?,?,'pending',?,?)`, "stale-id", "stale-key", retired, "ledger_task", "task", "stale", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
			if err == nil {
				t.Fatal("accepted a wake for retired task address")
			}
			_, err = s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES(?,?,?,?,?,?,'pending',?,?)`, "other-id", "other-key", "other", "ledger_task", "independent", "other", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
			if err != nil {
				t.Fatalf("unrelated wake rejected: %v", err)
			}
		})
	}
}

func TestDirectTaskMoveRejectsLiveLeases(t *testing.T) {
	for _, kind := range []string{"task", "wake"} {
		t.Run(kind, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if kind == "task" {
				if _, err := s.ClaimTask("old", "task", "worker", "thread", time.Minute); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.ClaimWakeEventFor("old", time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='task'`); err == nil {
				t.Fatal("direct SQL moved an actively leased task")
			}
			if _, err := s.GetTask("old", "task"); err != nil {
				t.Fatalf("leased task disappeared: %v", err)
			}
		})
	}
}

func TestDirectUnleasedTaskMoveRetiresOldAddress(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='blocker'`); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "late", Subject: "dependent", BlockedBy: "blocker"}); err == nil {
		t.Fatal("accepted a stale dependency after direct move")
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "replacement"}); err == nil {
		t.Fatal("accepted a replacement at the old address")
	}
}

func TestDirectMoveDoesNotResolveUnrelatedDestinationDependency(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "review", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "child", Subject: "unrelated", BlockedBy: "review"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='review'`); err != nil {
		t.Fatal(err)
	}
	before, err := s.TaskEligibility("new", "child")
	if err != nil || before.Claimable || before.BlockedByState != "external-reason" {
		t.Fatalf("fixture eligibility: %+v %v", before, err)
	}
	_, moveErr := s.exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='review'`)
	after, err := s.TaskEligibility("new", "child")
	if err != nil || after.Claimable || after.BlockedByState != "external-reason" {
		t.Fatalf("direct move rebound dependency: move=%v eligibility=%+v error=%v", moveErr, after, err)
	}
}

// A direct address update must not silently strand a dependent in its old lane.
// The planner's component handling does not cover callers that write SQL.
func TestDirectMoveDoesNotStrandSourceDependent(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "blocker", Subject: "original blocker"},
		{Agent: "old", TaskID: "child", Subject: "dependent", BlockedBy: "blocker"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	_, moveErr := s.exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='blocker'`)
	child, err := s.GetTask("old", "child")
	if err != nil {
		t.Fatal(err)
	}
	if child.BlockedBy != "blocker" {
		t.Fatalf("unexpected source dependency: %+v", child)
	}
	if _, err := s.GetTask("old", "blocker"); err != nil {
		t.Fatalf("direct move stranded the source dependent: move=%v, blocker lookup=%v", moveErr, err)
	}
}

func TestDirectDeleteCannotRebindMovedDependent(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "blocker", Subject: "original blocker"},
		{Agent: "old", TaskID: "child", Subject: "dependent", BlockedBy: "blocker"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "transfer", false); err != nil {
		t.Fatal(err)
	}
	_, deleteErr := s.exec(`DELETE FROM tasks WHERE agent='new' AND task_id='blocker'`)
	if deleteErr != nil {
		if !strings.Contains(deleteErr.Error(), "task") {
			t.Fatalf("unexpected delete error: %v", deleteErr)
		}
		return // Rejecting the unsafe delete preserves the dependency.
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "blocker", Subject: "unrelated replacement"}); err != nil {
		if !strings.Contains(err.Error(), "retired task address") {
			t.Fatalf("unexpected replacement error: %v", err)
		}
		return // A fenced address also prevents rebinding.
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='new' AND task_id='blocker'`); err != nil {
		t.Fatal(err)
	}
	eligibility, err := s.TaskEligibility("new", "child")
	if err != nil || eligibility.Claimable {
		t.Fatalf("moved dependent rebound to unrelated replacement: eligibility=%+v err=%v", eligibility, err)
	}
}

func TestDirectDeleteCannotRebindRestoredDependent(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "blocker", Subject: "original blocker"},
		{Agent: "old", TaskID: "child", Subject: "dependent", BlockedBy: "blocker"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`DELETE FROM tasks WHERE agent='old' AND task_id='blocker'`); err == nil || !strings.Contains(err.Error(), "cannot delete transferred task with dependents") {
		t.Fatalf("restored blocker delete was not rejected: %v", err)
	}
	eligibility, err := s.TaskEligibility("old", "child")
	if err != nil || eligibility.Claimable || eligibility.BlockedByState != "task:pending" {
		t.Fatalf("restored dependent no longer points at pending blocker: %+v %v", eligibility, err)
	}
}

func TestPostgresDependentInsertFencesMovedBlockerDelete(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "transfer", false); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated,blocked_by) VALUES('new','child','dependent','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','blocker')`); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.exec(`DELETE FROM tasks WHERE agent='new' AND task_id='blocker'`); err == nil {
		t.Fatal("concurrent delete bypassed the lane fence")
	} else if !strings.Contains(err.Error(), "lane transfer contention") {
		t.Fatalf("unexpected concurrent delete error: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.exec(`DELETE FROM tasks WHERE agent='new' AND task_id='blocker'`); err == nil || !strings.Contains(err.Error(), "cannot delete transferred task with dependents") {
		t.Fatalf("delete after dependency commit was not rejected: %v", err)
	}
}

func TestDeletedMovedTaskAddressCannotBeReused(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "transfer", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`DELETE FROM tasks WHERE agent='new' AND task_id='blocker'`); err != nil {
		t.Fatalf("fixture delete: %v", err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "child", Subject: "late", BlockedBy: "blocker"}); err == nil {
		t.Fatal("accepted dependency on deleted transferred identity")
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "blocker", Subject: "unrelated replacement"}); err == nil {
		t.Fatal("accepted replacement of deleted transferred identity")
	}
}

func TestDeletedRestoredTaskAddressCannotBeReused(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "transfer", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`DELETE FROM tasks WHERE agent='old' AND task_id='blocker'`); err != nil {
		t.Fatalf("fixture delete: %v", err)
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "child", Subject: "late", BlockedBy: "blocker"}); err == nil {
		t.Fatal("accepted dependency on deleted restored identity")
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "unrelated replacement"}); err == nil {
		t.Fatal("accepted replacement of deleted restored identity")
	}
}

func TestPostgresOldSnapshotCannotDeleteMovedBlocker(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "transfer", false); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM tasks WHERE agent='new' AND blocked_by='blocker'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("establish old snapshot: count=%d err=%v", n, err)
	}
	if err := peer.AddTask(Task{Agent: "new", TaskID: "child", Subject: "dependent", BlockedBy: "blocker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM tasks WHERE agent='new' AND task_id='blocker'`); err == nil {
		t.Fatal("old repeatable-read snapshot deleted a blocker after a dependent committed")
	}
}

func TestPostgresWithdrawRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, task := range []Task{
		{Agent: "lane", TaskID: "old", Subject: "duplicate"},
		{Agent: "lane", TaskID: "new", Subject: "successor"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := s.ClaimTask("lane", "old", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		finished <- peer.WithdrawTaskLease("lane", "old", lease.Token, "lane/new", "worker", "duplicate")
	}()
	select {
	case err := <-finished:
		t.Fatalf("withdraw returned before lane fence was released: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("withdraw failed after transient contention: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("withdraw did not finish after lane fence release")
	}
	task, err := s.GetTask("lane", "old")
	if err != nil || task.Status != "withdrawn" {
		t.Fatalf("withdraw did not commit: task=%+v err=%v", task, err)
	}
}

func TestPostgresOwnerTerminalRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, status := range []string{"done", "canceled"} {
		t.Run(status, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "task"}); err != nil {
				t.Fatal(err)
			}
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				if status == "done" {
					finished <- peer.CompleteTaskByOwner("lane", "task", "owner", "verified")
				} else {
					finished <- peer.CancelTask("lane", "task", "owner", "canceled")
				}
			}()
			select {
			case err := <-finished:
				t.Fatalf("operation returned before lane fence release: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatalf("owner operation failed after contention: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("owner operation did not finish")
			}
			task, err := s.GetTask("lane", "task")
			if err != nil || task.Status != status {
				t.Fatalf("owner operation did not commit: task=%+v err=%v", task, err)
			}
		})
	}
}

func TestPostgresItemTransitionsRetryWakeLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, action := range []string{"fail", "owner-reopen"} {
		t.Run(action, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			status := "open"
			if action == "owner-reopen" {
				status = "completed"
			}
			if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: status}); err != nil {
				t.Fatal(err)
			}
			var lease *Lease
			var err error
			if action == "fail" {
				lease, err = s.ClaimItem("lane", "item", time.Minute)
				if err != nil {
					t.Fatal(err)
				}
			}
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				if action == "fail" {
					finished <- peer.Fail("item", lease.Token, "fixture failure", "fixture")
				} else {
					finished <- peer.ForceOwner("item", "reopen", "fixture reason")
				}
			}()
			select {
			case err := <-finished:
				t.Fatalf("item transition returned before lane release: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatalf("item transition failed after contention: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("item transition did not finish")
			}
			item, err := s.Get("item")
			if err != nil || item.Status != "open" {
				t.Fatalf("item transition not committed: item=%+v err=%v", item, err)
			}
			var count int
			if action == "fail" {
				err = s.db.QueryRow(`SELECT attempts FROM items WHERE id='item'`).Scan(&count)
			} else {
				err = s.db.QueryRow(`SELECT COUNT(*) FROM state WHERE key LIKE 'audit:force-owner:%:item'`).Scan(&count)
			}
			if err != nil || count != 1 {
				t.Fatalf("item attempt or audit not recorded exactly once: count=%d err=%v", count, err)
			}
		})
	}
}

func TestPostgresItemCompletionRetriesDependentWakeContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, item := range []Item{
		{ID: "blocker", From: "source", To: "worker", Title: "blocker", Status: "open"},
		{ID: "child", From: "source", To: "lane", Title: "child", Status: "open", BlockedBy: "blocker"},
	} {
		if err := s.Put(item); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := s.ClaimItem("worker", "blocker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- peer.Complete("blocker", lease.Token, "fixture completed") }()
	select {
	case err := <-finished:
		t.Fatalf("completion returned before dependent lane release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("completion failed after contention: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("completion did not finish")
	}
	item, err := s.Get("blocker")
	if err != nil || item.Status != "completed" {
		t.Fatalf("completion was not committed: item=%+v err=%v", item, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM wake_events WHERE event_key='item:dependency-terminal:child:blocker'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dependent wake not recorded exactly once: count=%d err=%v", count, err)
	}
}

func TestPostgresItemCompletionRejectsLeaseExpiredDuringRowWait(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimItem("lane", "item", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	if err := tx.QueryRow(`SELECT id FROM items WHERE id='item' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- peer.Complete("item", lease.Token, "fixture") }()
	select {
	case err := <-finished:
		t.Fatalf("completion returned before row lock release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if delay := time.Until(lease.Expires.Add(time.Second)); delay > 0 {
		time.Sleep(delay)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, ErrLeaseInvalid) {
			t.Fatalf("expired item lease accepted after lock wait: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("completion did not finish after row lock release")
	}
}

func TestPostgresItemFailureRejectsLeaseExpiredDuringRowWait(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimItem("lane", "item", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	if err := tx.QueryRow(`SELECT id FROM items WHERE id='item' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- peer.Fail("item", lease.Token, "fixture", "fixture") }()
	select {
	case err := <-finished:
		t.Fatalf("failure returned before row lock release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if delay := time.Until(lease.Expires.Add(time.Second)); delay > 0 {
		time.Sleep(delay)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, ErrLeaseInvalid) {
			t.Fatalf("expired lease accepted: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("failure did not finish")
	}
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM items WHERE id='item'`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("expired failure changed attempts: %d %v", attempts, err)
	}
}

func TestPostgresItemMutationsRejectLeaseExpiredDuringRowWait(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, action := range []string{"renew", "start", "block"} {
		t.Run(action, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
				t.Fatal(err)
			}
			lease, err := s.ClaimItem("lane", "item", 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			var id string
			if err := tx.QueryRow(`SELECT id FROM items WHERE id='item' FOR UPDATE`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				switch action {
				case "renew":
					finished <- peer.RenewLease("item", lease.Token, time.Minute)
				case "start":
					finished <- peer.StartWork("item", lease.Token)
				case "block":
					finished <- peer.Block("item", lease.Token, "fixture")
				}
			}()
			select {
			case err := <-finished:
				t.Fatalf("mutation returned before row lock release: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if delay := time.Until(lease.Expires.Add(time.Second)); delay > 0 {
				time.Sleep(delay)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				if !errors.Is(err, ErrLeaseInvalid) {
					t.Fatalf("expired lease accepted: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("mutation did not finish")
			}
		})
	}
}

func TestItemRenewalRejectsDeadlineExpiredAfterClockSample(t *testing.T) {
	s := openTestStore(t)
	if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimItem("lane", "item", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.now = func() time.Time {
		calls++
		sample := time.Now().UTC()
		if calls == 2 {
			time.Sleep(3 * time.Second)
		}
		return sample
	}
	if err := s.RenewLease("item", lease.Token, 2*time.Second); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("renewal accepted an already expired new deadline: %v", err)
	}
	var expiry string
	if err := s.db.QueryRow(`SELECT lease_expires FROM items WHERE id='item'`).Scan(&expiry); err != nil || expiry != lease.Expires.Format(time.RFC3339) {
		t.Fatalf("failed renewal changed old expiry: expiry=%q err=%v", expiry, err)
	}
}

func TestPostgresConcurrentItemFailuresSpendLeaseOnce(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimItem("lane", "item", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	start, done := make(chan struct{}), make(chan error, 2)
	go func() { <-start; done <- s.Fail("item", lease.Token, "one", "fixture") }()
	go func() { <-start; done <- peer.Fail("item", lease.Token, "two", "fixture") }()
	close(start)
	success, refused := 0, 0
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err == nil {
				success++
			} else if errors.Is(err, ErrLeaseInvalid) {
				refused++
			} else {
				t.Fatalf("unexpected failure result: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("concurrent failures did not finish")
		}
	}
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM items WHERE id='item'`).Scan(&attempts); err != nil || attempts != 1 || success != 1 || refused != 1 {
		t.Fatalf("lease spent more than once: success=%d refused=%d attempts=%d err=%v", success, refused, attempts, err)
	}
}

func TestPostgresForceOwnerAuditsStatusAfterRowLockWait(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.Put(Item{ID: "item", From: "source", To: "lane", Title: "fixture", Status: "open"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE items SET status='blocked' WHERE id='item'`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- peer.ForceOwner("item", "complete", "fixture") }()
	select {
	case err := <-finished:
		t.Fatalf("owner action returned before row lock release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("owner action did not finish")
	}
	var audit string
	if err := s.db.QueryRow(`SELECT value FROM state WHERE key LIKE 'audit:force-owner:%:item'`).Scan(&audit); err != nil || !strings.Contains(audit, "prior_status=blocked") {
		t.Fatalf("owner audit did not record locked prior status: %q %v", audit, err)
	}
}

func TestPostgresReconcileRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		report ReconcileReport
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		report, err := peer.ReconcileOperationalState("lane", false)
		finished <- result{report, err}
	}()
	select {
	case got := <-finished:
		t.Fatalf("reconcile returned before lane fence release: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.err != nil || got.report.Agent != "lane" {
			t.Fatalf("reconcile failed after contention: %+v", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("reconcile did not finish after lane fence release")
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM wake_events WHERE agent='lane' AND source_kind='requirement_audit'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reconcile duplicated or lost its audit wake: count=%d err=%v", count, err)
	}
}

func TestPostgresSupersedeWakesRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "task"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='canceled' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		count int
		err   error
	}
	finished := make(chan result, 1)
	go func() { count, err := peer.SupersedeStaleWakes("lane"); finished <- result{count, err} }()
	select {
	case got := <-finished:
		t.Fatalf("supersede returned before lane fence release: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.err != nil || got.count != 1 {
			t.Fatalf("supersede failed after contention: %+v", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("supersede did not finish after lane fence release")
	}
}

// bindReceiptFixture uses the database owner only for an isolated synthetic
// test. It is not a production path for asserting receipt provenance.
func bindReceiptFixture(t *testing.T, s *SQLiteStore) receiptObservation {
	t.Helper()
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"pr","value":"SirsiMaster/fixture#1","tier":"router-verified"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=(SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task') WHERE key=?`, key); err != nil {
		t.Fatal(err)
	}
	obs, err := s.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func TestPostgresReceiptReopenRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	obs := bindReceiptFixture(t, s)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		reopened bool
		err      error
	}
	finished := make(chan result, 1)
	go func() {
		reopened, err := peer.reopenObservedReceipt("lane", "task", obs, errors.New("fixture invalid"))
		finished <- result{reopened, err}
	}()
	select {
	case got := <-finished:
		t.Fatalf("reopen returned before fence release: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.err != nil || !got.reopened {
			t.Fatalf("reopen after contention: %+v", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("reopen did not finish")
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM state WHERE key=?`, obs.key).Scan(&count); err != nil || count != 0 {
		t.Fatalf("receipt count=%d err=%v", count, err)
	}
	task, err := s.GetTask("lane", "task")
	if err != nil || task.Status != "pending" || len(task.Timeline) != 1 {
		t.Fatalf("reopen committed incorrectly: %+v %v", task, err)
	}
}

func TestReceiptReopenPreservesRefreshedReceiptAndCustody(t *testing.T) {
	for _, change := range []string{"receipt", "custody"} {
		t.Run(change, func(t *testing.T) {
			s := openTestStore(t)
			obs := bindReceiptFixture(t, s)
			if change == "receipt" {
				if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, obs.key); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.exec(`UPDATE tasks SET lease_token='live-token' WHERE agent='lane' AND task_id='task'`); err != nil {
				t.Fatal(err)
			}
			reopened, err := s.reopenObservedReceipt("lane", "task", obs, errors.New("invalid"))
			if err != nil || reopened {
				t.Fatalf("reopened after %s changed: %v %v", change, reopened, err)
			}
			task, err := s.GetTask("lane", "task")
			if err != nil || task.Status != "done" || len(task.Timeline) != 0 {
				t.Fatalf("task changed: %+v %v", task, err)
			}
			var value string
			if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, obs.key).Scan(&value); err != nil || value != obs.value {
				t.Fatalf("receipt changed: %q %v", value, err)
			}
		})
	}
}

func TestReceiptReopenDoesNotAdoptReplacementTask(t *testing.T) {
	s := openTestStore(t)
	obs := bindReceiptFixture(t, s)
	if _, err := s.exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "replacement"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	reopened, err := s.reopenObservedReceipt("lane", "task", obs, errors.New("invalid old receipt"))
	if err != nil || reopened {
		t.Fatalf("reopened replacement using old evidence: %v %v", reopened, err)
	}
}

func TestSQLiteRecheckDoesNotReopenReplacementDuringVerification(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "receipt-recheck.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTaskLease("lane", "task", lease.Token, "pr:SirsiMaster/fixture#1"); err != nil {
		t.Fatal(err)
	}
	useVerifier(t, callbackReceiptVerifier(func(kind, value string) error {
		if _, err := s.exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
			return err
		}
		if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "replacement"}); err != nil {
			return err
		}
		if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
			return err
		}
		return ErrReceiptInvalid
	}))
	report, err := s.RecheckTaskReceipts(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(report) != 1 || report[0].Reopened {
		t.Fatalf("replacement recheck outcome: %+v", report)
	}
	task, err := s.GetTask("lane", "task")
	if err != nil || task.Subject != "replacement" || task.Status != "done" {
		t.Fatalf("replacement changed: %+v %v", task, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM state WHERE key=?`, receiptKey("lane", "task")).Scan(&count); err != nil || count != 1 {
		t.Fatalf("old receipt lost: count=%d err=%v", count, err)
	}
}

func TestReceiptGenerationChangesOnIdenticalWritesAndReinsert(t *testing.T) {
	s := openTestStore(t)
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, "same"); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		var generation, bound string
		if err := s.db.QueryRow(`SELECT generation,bound_identity FROM receipt_check_generation WHERE key=?`, key).Scan(&generation, &bound); err != nil || generation == "" || bound != "" {
			t.Fatalf("receipt generation invalid: generation=%q bound=%q err=%v", generation, bound, err)
		}
		return generation
	}
	first := read()
	if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, key); err != nil {
		t.Fatal(err)
	}
	second := read()
	if first == second {
		t.Fatal("identical update kept the old receipt generation")
	}
	if _, err := s.exec(`DELETE FROM state WHERE key=?`, key); err != nil {
		t.Fatal(err)
	}
	deleted := read()
	if deleted == second {
		t.Fatal("delete did not advance the receipt generation")
	}
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, "same"); err != nil {
		t.Fatal(err)
	}
	if restored := read(); restored == deleted || restored == first {
		t.Fatal("reinsert reused an older receipt generation")
	}
}

func TestObserveReceiptRequiresCurrentBoundTask(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"pr","value":"SirsiMaster/fixture#1","tier":"router-verified"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("unbound legacy receipt was accepted: %v", err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
		t.Fatal(err)
	}
	obs, err := s.observeBoundReceipt("lane", "task")
	if err != nil || obs.rowIdentity != identity || obs.generation == "" || obs.epoch == "" {
		t.Fatalf("bound observation: %+v %v", obs, err)
	}
	if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("changed receipt kept its old binding: %v", err)
	}
}

func TestSQLiteCompletionBindsOnlyVerifiedReceipt(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "receipt-binding.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "task"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTaskLease("lane", "task", "wrong-token", "pr:SirsiMaster/fixture#1"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("invalid lease completion accepted: %v", err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM receipt_check_generation WHERE key=?`, receiptKey("lane", "task")).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid lease left a binding: count=%d err=%v", count, err)
	}
	if err := s.CompleteTaskLease("lane", "task", lease.Token, "pr:SirsiMaster/fixture#1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); err != nil {
		t.Fatalf("verified completion was not bound: %v", err)
	}
	if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, receiptKey("lane", "task")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("ordinary edit retained completion authority: %v", err)
	}
}

func TestObservedReceiptRefreshPreservesBindingAndRejectsStale(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"pr","value":"SirsiMaster/fixture#1","tier":"router-verified","future":{"x":1}}`); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
		t.Fatal(err)
	}
	obs, err := s.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	fresh := Receipt{Kind: "pr", Value: "SirsiMaster/fixture#1", Tier: "router-verified", VerifiedAt: "2026-11-29T12:00:00Z"}
	forged := fresh
	forged.Tier = "owner"
	if _, err := s.refreshObservedReceipt("lane", "task", obs, forged); !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("refresh changed receipt authority: %v", err)
	}
	invalidTime := fresh
	invalidTime.VerifiedAt = "not-a-timestamp"
	if _, err := s.refreshObservedReceipt("lane", "task", obs, invalidTime); !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("refresh accepted invalid timestamp: %v", err)
	}
	ok, refreshErr := s.refreshObservedReceipt("lane", "task", obs, fresh)
	if refreshErr != nil || !ok {
		t.Fatalf("refresh failed: ok=%v err=%v", ok, refreshErr)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT value FROM state WHERE key=?`, key).Scan(&stored); err != nil || !strings.Contains(stored, `"future":{"x":1}`) {
		t.Fatalf("refresh discarded future receipt fields: %q %v", stored, err)
	}
	after, err := s.observeBoundReceipt("lane", "task")
	if err != nil || after.rowIdentity != identity || after.generation == obs.generation {
		t.Fatalf("trusted refresh failed to rebind new generation: %+v %v", after, err)
	}
	if ok, err := s.refreshObservedReceipt("lane", "task", obs, fresh); err != nil || ok {
		t.Fatalf("stale refresh was accepted: ok=%v err=%v", ok, err)
	}
	fresh.Value = "SirsiMaster/fixture#2"
	if _, err := s.refreshObservedReceipt("lane", "task", obs, fresh); !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("different receipt accepted: %v", err)
	}
}

func TestReceiptTierEditCannotRetainBinding(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "owner task"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='owner:fixture' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"owner","value":"fixture","tier":"owner"}`); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE state SET value=? WHERE key=?`, `{"kind":"owner","value":"fixture","tier":"router-verified"}`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("tier edit retained receipt authority: %v", err)
	}
}

func TestObservedOwnerReceiptCannotBeAutomaticallyReopened(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "owner task"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='owner:fixture' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"owner","value":"fixture","tier":"owner"}`); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
		t.Fatal(err)
	}
	obs, err := s.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	if reopened, err := s.reopenObservedReceipt("lane", "task", obs, errors.New("fixture")); reopened || !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("owner receipt was eligible for automatic reopening: reopened=%v err=%v", reopened, err)
	}
	task, err := s.GetTask("lane", "task")
	if err != nil || task.Status != "done" {
		t.Fatalf("owner task changed: %+v %v", task, err)
	}
}

func TestValidateReceiptJSONRejectsAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"ordinary", `{"kind":"pr","value":"fixture","tier":"router-verified","future":{"x":1}}`, true},
		{"case alias", `{"kind":"pr","value":"fixture","tier":"owner","Tier":"router-verified"}`, false},
		{"exact duplicate", `{"kind":"pr","kind":"tag"}`, false},
		{"nested duplicate", `{"kind":"pr","future":{"x":1,"x":2}}`, false},
		{"non object", `[]`, false},
		{"trailing data", `{"kind":"pr"} {}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateReceiptJSON(tc.raw)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestValidateReceiptObservationRejectsChangedEvidence(t *testing.T) {
	for _, change := range []string{"unchanged", "receipt", "task", "epoch", "completion-aba", "move-aba"} {
		t.Run(change, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
				t.Fatal(err)
			}
			key := receiptKey("lane", "task")
			if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"pr","value":"SirsiMaster/fixture#1","tier":"router-verified"}`); err != nil {
				t.Fatal(err)
			}
			var identity string
			if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
				t.Fatal(err)
			}
			obs, err := s.observeBoundReceipt("lane", "task")
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "receipt":
				if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, key); err != nil {
					t.Fatal(err)
				}
			case "task":
				if _, err := s.exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
				if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "replacement"}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
			case "epoch":
				if _, err := s.db.Exec(`UPDATE receipt_check_epoch SET epoch='new-epoch'`); err != nil {
					t.Fatal(err)
				}
			case "completion-aba":
				if _, err := s.exec(`UPDATE tasks SET status='pending' WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
				if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
			case "move-aba":
				for _, q := range []string{
					`UPDATE tasks SET agent='other' WHERE agent='lane' AND task_id='task'`,
					`UPDATE tasks SET status='pending' WHERE agent='other' AND task_id='task'`,
					`UPDATE tasks SET status='done' WHERE agent='other' AND task_id='task'`,
					`UPDATE tasks SET agent='lane' WHERE agent='other' AND task_id='task'`,
				} {
					if _, err := s.exec(q); err != nil {
						t.Fatal(err)
					}
				}
			}
			tx, err := s.beginImmediate()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			valid, err := validateReceiptObservationTx(tx, "lane", "task", obs)
			if err != nil || valid != (change == "unchanged") {
				t.Fatalf("validation for %s: valid=%v err=%v", change, valid, err)
			}
		})
	}
}

func TestObservedReceiptReopenFencesReplacementAndChanges(t *testing.T) {
	for _, change := range []string{"unchanged", "receipt", "task", "epoch", "custody"} {
		t.Run(change, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
				t.Fatal(err)
			}
			key := receiptKey("lane", "task")
			if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"kind":"pr","value":"SirsiMaster/fixture#1","tier":"router-verified"}`); err != nil {
				t.Fatal(err)
			}
			var identity string
			if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=?`, identity, key); err != nil {
				t.Fatal(err)
			}
			obs, err := s.observeBoundReceipt("lane", "task")
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "receipt":
				if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, key); err != nil {
					t.Fatal(err)
				}
			case "task":
				if _, err := s.exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
				if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "replacement"}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:SirsiMaster/fixture#1' WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
			case "epoch":
				if _, err := s.db.Exec(`UPDATE receipt_check_epoch SET epoch='new-epoch'`); err != nil {
					t.Fatal(err)
				}
			case "custody":
				if _, err := s.exec(`UPDATE tasks SET lease_token='retained' WHERE agent='lane' AND task_id='task'`); err != nil {
					t.Fatal(err)
				}
			}
			reopened, err := s.reopenObservedReceipt("lane", "task", obs, errors.New("fixture invalid"))
			if err != nil || reopened != (change == "unchanged") {
				t.Fatalf("reopen %s: reopened=%v err=%v", change, reopened, err)
			}
			var count int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM state WHERE key=?`, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if (change == "unchanged" && count != 0) || (change != "unchanged" && count != 1) {
				t.Fatalf("receipt count after %s = %d", change, count)
			}
		})
	}
}

func TestPostgresServiceCannotForgeReceiptGeneration(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	s.db.SetMaxOpenConns(1)
	if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	key := receiptKey("lane", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, "fixture"); err != nil {
		t.Fatalf("ordinary receipt write: %v", err)
	}
	if _, err := s.exec(`UPDATE receipt_check_generation SET generation='forged',bound_identity='forged' WHERE key=?`, key); err == nil {
		t.Fatal("service role directly forged a receipt generation")
	}
	if _, err := s.exec(`UPDATE receipt_check_epoch SET epoch='forged'`); err == nil {
		t.Fatal("service role directly forged the receipt epoch")
	}
}

func TestReceiptGenerationTracksMoveAndRollback(t *testing.T) {
	s := openTestStore(t)
	oldKey, newKey := receiptKey("old", "task"), receiptKey("new", "task")
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, oldKey, "fixture"); err != nil {
		t.Fatal(err)
	}
	var original string
	if err := s.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, oldKey).Scan(&original); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE state SET key=? WHERE key=?`, newKey, oldKey); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := s.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, oldKey).Scan(&after); err != nil || after != original {
		t.Fatalf("rollback changed old generation: %q %v", after, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM receipt_check_generation WHERE key=?`, newKey).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback retained new generation: %d %v", count, err)
	}
	if _, err := s.exec(`UPDATE state SET key=? WHERE key=?`, newKey, oldKey); err != nil {
		t.Fatal(err)
	}
	var oldGeneration, newGeneration string
	if err := s.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, oldKey).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, newKey).Scan(&newGeneration); err != nil {
		t.Fatal(err)
	}
	if oldGeneration == original || newGeneration == "" || newGeneration == oldGeneration {
		t.Fatalf("receipt move did not invalidate both addresses: old=%q new=%q", oldGeneration, newGeneration)
	}
}

func TestMigrationPreservesReceiptGenerationsAndTombstones(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for _, key := range []string{receiptKey("lane", "live"), receiptKey("lane", "deleted")} {
		if _, err := src.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := src.exec(`DELETE FROM state WHERE key=?`, receiptKey("lane", "deleted")); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("first import: %v", err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("reimport: %v", err)
	}
	for _, key := range []string{receiptKey("lane", "live"), receiptKey("lane", "deleted")} {
		var source, destination string
		if err := src.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, key).Scan(&source); err != nil {
			t.Fatal(err)
		}
		if err := dst.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, key).Scan(&destination); err != nil || destination != source {
			t.Fatalf("generation not preserved for %q: source=%q destination=%q err=%v", key, source, destination, err)
		}
	}
	var before, after string
	if err := dst.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, receiptKey("lane", "live")).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.exec(`UPDATE state SET value=value WHERE key=?`, receiptKey("lane", "live")); err != nil {
		t.Fatal(err)
	}
	if err := dst.db.QueryRow(`SELECT generation FROM receipt_check_generation WHERE key=?`, receiptKey("lane", "live")).Scan(&after); err != nil || after == before {
		t.Fatalf("import left receipt generation trigger inactive: before=%q after=%q err=%v", before, after, err)
	}
}

func TestReceiptEpochRotatesOnlyOnCommittedImport(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := openTestStore(t)
	readEpoch := func(s *SQLiteStore) string {
		t.Helper()
		var epoch string
		if err := s.db.QueryRow(`SELECT epoch FROM receipt_check_epoch`).Scan(&epoch); err != nil || epoch == "" {
			t.Fatalf("read epoch: %q %v", epoch, err)
		}
		return epoch
	}
	sourceEpoch, before := readEpoch(src), readEpoch(dst)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	first := readEpoch(dst)
	if first == before || readEpoch(src) != sourceEpoch {
		t.Fatal("committed import did not rotate only destination epoch")
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	second := readEpoch(dst)
	if second == first {
		t.Fatal("reimport did not invalidate prior observations")
	}
	if _, err := dst.exec(`INSERT INTO state(key,value) VALUES('extra-fixture','different')`); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil {
		t.Fatal("expected conflicting import to fail")
	}
	if readEpoch(dst) != second {
		t.Fatal("failed import changed verification epoch")
	}
}

func TestPostgresImportWaitsForReceiptObservationFence(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	tx, err := dst.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock_shared(hashtextextended('sirsi-receipt-epoch',782342))`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { _, err := MigrateStore(src, dst, MigrateOptions{}); finished <- err }()
	select {
	case err := <-finished:
		t.Fatalf("import passed an active observation fence: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("import after fence release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("import did not resume")
	}
}

func TestPostgresReceiptObservationRejectsOldSnapshotIsolation(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	obs := receiptObservation{key: receiptKey("lane", "task"), rowIdentity: "fixture", generation: "fixture", epoch: "fixture"}
	if _, err := validateReceiptObservationTx(tx, "lane", "task", obs); err == nil || !strings.Contains(err.Error(), "requires read committed isolation") {
		t.Fatalf("repeatable-read observation was not refused: %v", err)
	}
}

func TestPostgresExpiredLeaseReclaimRetriesLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "task"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET lease_expires='2020-01-01T00:00:00Z' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('lane',782341))`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		rows []ExpiredLeaseReclaim
		err  error
	}
	finished := make(chan result, 1)
	go func() { rows, err := peer.ReclaimExpiredTaskLeases(false); finished <- result{rows, err} }()
	select {
	case got := <-finished:
		t.Fatalf("reclaim returned before lane fence release: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.err != nil || len(got.rows) != 1 || got.rows[0].Agent != "lane" || got.rows[0].TaskID != "task" {
			t.Fatalf("reclaim did not report the committed row: %+v", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("reclaim did not finish after lane fence release")
	}
	var token string
	if err := s.db.QueryRow(`SELECT lease_token FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&token); err != nil || token != "" {
		t.Fatalf("expired lease not reclaimed: token=%q err=%v", token, err)
	}
}

func TestPostgresServiceCannotModifyLaneGeneration(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "original", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	s.db.SetMaxOpenConns(1)
	if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	if _, err := s.db.Exec(`UPDATE task_transfer_lane_guard SET generation=9223372036854775807 WHERE agent='lane'`); err == nil {
		t.Fatal("service role could directly alter the lane generation")
	}
	if err := s.AddTask(Task{Agent: "lane", TaskID: "normal", Subject: "normal service write"}); err != nil {
		t.Fatalf("protected generation blocked a normal service write: %v", err)
	}
	report, err := s.TransferAliasTasks("lane", "successor", "fixture", "transfer", false)
	if err != nil || report.Moved != 2 {
		t.Fatalf("protected generation blocked a service transfer: report=%+v err=%v", report, err)
	}
}

// Direct database writers and upserts must obey the same identity fence as
// AddTask. A fence implemented only in the Go API leaves these paths unsafe.
func TestTransferRejectsStaleDirectDependencyWrites(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, mode := range []string{"update", "upsert"} {
			t.Run(fmt.Sprintf("reverse=%v/%s", reverse, mode), func(t *testing.T) {
				s := openTestStore(t)
				for _, task := range []Task{
					{Agent: "old", TaskID: "blocker", Subject: "original"},
					{Agent: "old", TaskID: "independent", Subject: "independent"},
				} {
					if err := s.AddTask(task); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
					t.Fatal(err)
				}
				staleAgent := "old"
				if reverse {
					if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
						t.Fatal(err)
					}
					staleAgent = "new"
				}
				if err := s.AddTask(Task{Agent: staleAgent, TaskID: "later", Subject: "later"}); err != nil {
					t.Fatal(err)
				}
				upsert := `INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated,blocked_by) VALUES(?,?,?,'pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',?) ON CONFLICT(agent,task_id) DO UPDATE SET blocked_by=excluded.blocked_by`
				if mode == "upsert" {
					if _, err := s.exec(upsert, staleAgent, "later", "later", ""); err != nil {
						t.Fatalf("upsert control failed: %v", err)
					}
				}
				var err error
				if mode == "update" {
					_, err = s.exec(`UPDATE tasks SET blocked_by=? WHERE agent=? AND task_id=?`, "blocker", staleAgent, "later")
				} else {
					_, err = s.exec(upsert, staleAgent, "later", "later", "blocker")
				}
				if err == nil {
					t.Fatal("accepted stale direct dependency write")
				}
				got, err := s.GetTask(staleAgent, "later")
				if err != nil || got.BlockedBy != "" {
					t.Fatalf("rejected write changed task: %+v %v", got, err)
				}
			})
		}
	}
}

// Timeline is ordinary editable task data, so it cannot be the sole durable
// evidence that a particular row is the one a transfer moved.
func TestReverseRetainsIdentityAfterTimelineEdit(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask("new", "task", TaskUpdate{TimelineSet: true, Timeline: []TimelineEntry{}}); err != nil {
		t.Fatal(err)
	}
	report, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil {
		t.Fatal(err)
	}
	if task, err := s.GetTask("old", "task"); err != nil || task.Subject != "original" {
		t.Fatalf("timeline edit lost transferred identity: report=%+v task=%+v error=%v", report, task, err)
	}
}

func TestReverseDoesNotAdoptReplacementWithCopiedTimeline(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	original, err := s.GetTask("new", "task")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate replacement by a separate writer preserving copied public
	// timeline content. A matching label is not proof of row identity.
	if _, err := s.exec(`DELETE FROM tasks WHERE agent=? AND task_id=?`, "new", "task"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "replacement", Timeline: original.Timeline}); err != nil {
		if !strings.Contains(err.Error(), "retired task address") {
			t.Fatal(err)
		}
		return // The stronger address fence rejects the replacement outright.
	}
	report, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Moved != 0 {
		t.Fatalf("reversed unrelated replacement: %+v", report)
	}
	if task, err := s.GetTask("new", "task"); err != nil || task.Subject != "replacement" {
		t.Fatalf("replacement moved or changed: %+v %v", task, err)
	}
}

func TestTaskRowIdentityAssignedAndImmutable(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "one", Subject: "one"}); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent=? AND task_id=?`, "lane", "one").Scan(&identity); err != nil || identity == "" {
		t.Fatalf("identity missing: %q %v", identity, err)
	}
	if _, err := s.exec(`UPDATE tasks SET row_identity=? WHERE agent=? AND task_id=?`, "forged", "lane", "one"); err == nil {
		t.Fatal("identity was mutable")
	}
	if _, err := s.exec(`DELETE FROM tasks WHERE agent=? AND task_id=?`, "lane", "one"); err != nil {
		t.Fatal(err)
	}
	_, err := s.exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated,row_identity) VALUES(?,?,?,'pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',?)`, "lane", "one", "replacement", identity)
	if err == nil {
		t.Fatal("replacement was allowed to supply the old identity")
	}
	if err := s.AddTask(Task{Agent: "lane", TaskID: "one", Subject: "replacement"}); err != nil {
		t.Fatal(err)
	}
	var replacement string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent=? AND task_id=?`, "lane", "one").Scan(&replacement); err != nil || replacement == "" || replacement == identity {
		t.Fatalf("replacement identity = %q: %v", replacement, err)
	}
}

func TestTaskResumeVersionIncludesRowIdentity(t *testing.T) {
	var original, replacement taskResumeSnapshot
	original[29].String, original[29].Valid = "original", true
	replacement[29].String, replacement[29].Valid = "replacement", true
	if original.version() == replacement.version() {
		t.Fatal("replacement row reused a resume version")
	}
}

func TestMigrationRestoresIdentityGuardOnCommitAndRollback(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%v", conflict), func(t *testing.T) {
			src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			if err := src.AddTask(Task{Agent: "lane", TaskID: "one", Subject: "source"}); err != nil {
				t.Fatal(err)
			}
			dst := openTestStore(t)
			if conflict {
				if err := dst.AddTask(Task{Agent: "lane", TaskID: "one", Subject: "conflict"}); err != nil {
					t.Fatal(err)
				}
			}
			_, err = MigrateStore(src, dst, MigrateOptions{})
			if (err != nil) != conflict {
				t.Fatalf("migration conflict=%v: %v", conflict, err)
			}
			_, err = dst.exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated,row_identity) VALUES(?,?,?,'pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',?)`, "lane", "forged", "forged", "supplied-identity")
			if err == nil {
				t.Fatal("migration left task identity guard disabled")
			}
			if err := dst.AddTask(Task{Agent: "lane", TaskID: "ordinary", Subject: "ordinary"}); err != nil {
				t.Fatalf("normal writes broken after migration: %v", err)
			}
		})
	}
}

func TestMigrationPreservesTransferReversal(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := MigrateStore(src, dst, MigrateOptions{})
	if err != nil || second.Wrote["task_transfer_custody"] != 0 {
		t.Fatalf("custody reimport was not idempotent: %+v %v", second, err)
	}
	report, err := dst.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil {
		t.Fatal(err)
	}
	if task, err := dst.GetTask("old", "task"); err != nil || task.Subject != "original" {
		t.Fatalf("migration lost reversal custody: report=%+v task=%+v error=%v", report, task, err)
	}
}

func TestReverseReportsUnverifiedLegacyTransfer(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "existing"}); err != nil {
		t.Fatal(err)
	}
	legacy := `{"from_agent":"old","from_task_id":"task","to_agent":"new","to_task_id":"task","status":"pending"}`
	if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, "2026-01-01T00:00:00Z", "task", "new", TaskTransferOp, "", "", "", "transferred", legacy); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", dry)
		if err != nil || rep.Moved != 0 || rep.Skipped != 1 || len(rep.Transfers) != 1 || rep.Transfers[0].Outcome != "skipped-identity" {
			t.Fatalf("dry=%v legacy custody: %+v %v", dry, rep, err)
		}
	}
	if task, err := s.GetTask("new", "task"); err != nil || task.Subject != "existing" {
		t.Fatalf("legacy row changed: %+v %v", task, err)
	}
}

func TestReverseReportsMalformedLegacyEvidence(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "existing"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, "2026-01-01T00:00:00Z", "task", "new", TaskTransferOp, "", "", "", "transferred", "{broken"); err != nil {
		t.Fatal(err)
	}
	rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", true)
	if err != nil || !rep.LegacyEvidenceIncomplete || rep.Moved != 0 {
		t.Fatalf("malformed legacy evidence omitted: %+v %v", rep, err)
	}
}

func TestReverseReportsAmbiguousLegacyAddressReuse(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "later unrelated work"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ ts, agent, op, reason string }{
		{"2026-01-01T00:00:00Z", "new", TaskTransferOp, `{"from_agent":"old","from_task_id":"task","to_agent":"new","to_task_id":"task"}`},
		{"2026-01-01T00:00:01Z", "old", TaskTransferReverseOp, `{"from_agent":"new","from_task_id":"task","to_agent":"old","to_task_id":"task"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, row.ts, "task", row.agent, row.op, "", "", "", "transferred", row.reason); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", true)
	// Legacy audit rows do not contain a stable identity or transfer ID. A
	// later reverse alone cannot bind today's replacement to either record.
	if err != nil || rep.Skipped != 1 || len(rep.Transfers) != 1 || rep.Transfers[0].Outcome != "skipped-identity" {
		t.Fatalf("ambiguous legacy address not reported: %+v %v", rep, err)
	}
}

func TestMigrationRetainsLegacyTransferWarning(t *testing.T) {
	path := seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db"))
	src, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.AddTask(Task{Agent: "new", TaskID: "task", Subject: "existing"}); err != nil {
		t.Fatal(err)
	}
	legacy := `{"from_agent":"old","from_task_id":"task","to_agent":"new","to_task_id":"task"}`
	if _, err := src.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, "2026-01-01T00:00:00Z", "task", "new", TaskTransferOp, "", "", "", "transferred", legacy); err != nil {
		t.Fatal(err)
	}
	rewindTaskIdentityV31(t, src)
	if _, err := src.db.Exec(`PRAGMA user_version=30`); err != nil {
		t.Fatal(err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	src, err = OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	rep, err := dst.ReverseAliasTasks("old", "new", "fixture", "reverse", true)
	if err != nil || rep.Skipped != 1 || len(rep.Transfers) != 1 || rep.Transfers[0].Outcome != "skipped-identity" {
		t.Fatalf("migration lost legacy warning: %+v %v", rep, err)
	}
}

func TestUpgradeFencesLegacyTransferAddresses(t *testing.T) {
	path := seedFromTemplate(t, filepath.Join(t.TempDir(), "legacy.db"))
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "blocker", Subject: "moved before upgrade"}); err != nil {
		t.Fatal(err)
	}
	legacy := `{"from_agent":"old","from_task_id":"blocker","to_agent":"new","to_task_id":"blocker"}`
	if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, "2026-01-01T00:00:00Z", "blocker", "new", TaskTransferOp, "", "", "", "transferred", legacy); err != nil {
		t.Fatal(err)
	}
	rewindTaskIdentityV31(t, s)
	if _, err := s.db.Exec(`PRAGMA user_version=30`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, stale := range []Task{{Agent: "old", TaskID: "blocker", Subject: "replacement"}, {Agent: "old", TaskID: "late", Subject: "dependent", BlockedBy: "blocker"}} {
		if err := s.AddTask(stale); err == nil {
			t.Fatalf("legacy retired address accepted: %+v", stale)
		}
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "independent", Subject: "unrelated"}); err != nil {
		t.Fatalf("unrelated task blocked: %v", err)
	}
}

func TestUpgradeKeepsReversedLegacyTaskWakeUsable(t *testing.T) {
	path := seedFromTemplate(t, filepath.Join(t.TempDir(), "legacy.db"))
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "already restored"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ ts, agent, op, reason string }{
		{"2026-01-01T00:00:00Z", "new", TaskTransferOp, `{"from_agent":"old","from_task_id":"task","to_agent":"new","to_task_id":"task"}`},
		{"2026-01-01T00:00:01Z", "old", TaskTransferReverseOp, `{"from_agent":"new","from_task_id":"task","to_agent":"old","to_task_id":"task"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`, row.ts, "task", row.agent, row.op, "", "", "", "transferred", row.reason); err != nil {
			t.Fatal(err)
		}
	}
	rewindTaskIdentityV31(t, s)
	if _, err := s.db.Exec(`PRAGMA user_version=30`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wake, err := s.ClaimWakeEventFor("old", time.Minute)
	if err != nil || wake == nil || wake.SourceID != "task" {
		t.Fatalf("restored legacy task wake unavailable: %+v %v", wake, err)
	}
}

func TestAmbiguousLegacyWakeDoesNotStarveIndependentWork(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"},
		{Agent: "lane", TaskID: "independent", Subject: "independent work"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE wake_events SET created=CASE source_id WHEN 'ambiguous' THEN '2026-01-01T00:00:00Z' ELSE '2026-01-01T00:00:01Z' END WHERE agent='lane' AND source_kind='ledger_task'`); err != nil {
		t.Fatal(err)
	}
	_, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil || wake.SourceID != "independent" {
		t.Fatalf("ambiguous legacy wake blocked unrelated work: wake=%+v err=%v", wake, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE agent='lane' AND source_id='ambiguous'`).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("ambiguous wake evidence changed: status=%q err=%v", status, err)
	}
}

func TestExpiredAmbiguousLegacyWakeDoesNotStarveIndependentWork(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"},
		{Agent: "lane", TaskID: "independent", Subject: "independent work"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='old-token',lease_expires='2020-01-01T00:00:00Z' WHERE agent='lane' AND source_id='ambiguous'`); err != nil {
		t.Fatal(err)
	}
	_, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil || wake.SourceID != "independent" {
		t.Fatalf("ambiguous expired lease blocked unrelated work: wake=%+v err=%v", wake, err)
	}
	var status, token, lastError string
	if err := s.db.QueryRow(`SELECT status,lease_token,last_error FROM wake_events WHERE agent='lane' AND source_id='ambiguous'`).Scan(&status, &token, &lastError); err != nil || status != "pending" || token != "" || lastError != "wake lease expired without a store acknowledgment" {
		t.Fatalf("ambiguous lease expiry not recorded: status=%q token=%q lastError=%q err=%v", status, token, lastError, err)
	}
}

func TestLoneExpiredAmbiguousWakeIsReconciled(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
		want     string
	}{{"retry", 1, "pending"}, {"terminal", MaxWakeAttempts, "terminal_failed"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`UPDATE wake_events SET status='leased',attempts=?,lease_token='old-token',lease_expires='2020-01-01T00:00:00Z' WHERE agent='lane' AND source_id='ambiguous'`, tc.attempts); err != nil {
				t.Fatal(err)
			}
			_, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
				"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
				t.Fatalf("claim returned %v, want no work", err)
			}
			var status, token, lastError string
			if err := s.db.QueryRow(`SELECT status,lease_token,last_error FROM wake_events WHERE agent='lane' AND source_id='ambiguous'`).Scan(&status, &token, &lastError); err != nil || status != tc.want || token != "" || lastError != "wake lease expired without a store acknowledgment" {
				t.Fatalf("expiry not retained: status=%q token=%q lastError=%q err=%v", status, token, lastError, err)
			}
		})
	}
}

func TestRetiredWakeExclusionAllowsSchema30Bridge(t *testing.T) {
	s := openTestStore(t)
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	setVersion := `PRAGMA user_version=30`
	if tx.d.name == "postgres" {
		setVersion = `UPDATE router.schema_version SET version=30`
	}
	if _, err := tx.Exec(setVersion); err != nil {
		t.Fatal(err)
	}
	exclusion, err := retiredTaskWakeExclusion(tx)
	if err != nil || exclusion != "" {
		t.Fatalf("schema 30 bridge requires no v31 view: exclusion=%q err=%v", exclusion, err)
	}
}

func TestPostgresRetiredWakeSchemaReadFencesUpgrade(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := retiredTaskWakeExclusion(tx); err != nil {
		t.Fatal(err)
	}
	started, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		_, err := peer.db.Exec(`UPDATE router.schema_version SET version=version`)
		finished <- err
	}()
	<-started
	select {
	case err := <-finished:
		t.Fatalf("schema update passed the held version fence: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("schema update did not proceed after fence release")
	}
}

func TestActiveLegacyWakeCanReportFailureAfterUpgrade(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"}); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil {
		t.Fatalf("initial wake claim: %+v %v", wake, err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FailWakeEvent(wake.EventID, wake.LeaseToken, "fixture delivery failed"); err != nil {
		t.Fatalf("existing wake delivery could not report failure: %v", err)
	}
	var status, lastError string
	if err := s.db.QueryRow(`SELECT status,last_error FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &lastError); err != nil || status != "pending" || lastError != "fixture delivery failed" {
		t.Fatalf("wake failure not retained: status=%q lastError=%q err=%v", status, lastError, err)
	}
	if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("ambiguous wake was eligible for redelivery: %v", err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased' WHERE event_id=?`, wake.EventID); err == nil {
		t.Fatal("direct write re-leased an ambiguous wake")
	}
}

func TestActiveLegacyWakeFinalFailureRemainsTerminal(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"}); err != nil {
		t.Fatal(err)
	}
	// Seed the prior attempts while pending; the real claim increments to Max.
	if _, err := s.exec(`UPDATE wake_events SET attempts=? WHERE agent='lane' AND source_id='ambiguous' AND status='pending'`, MaxWakeAttempts-1); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil {
		t.Fatalf("initial wake claim: %+v %v", wake, err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FailWakeEvent(wake.EventID, wake.LeaseToken, "final failure"); err != nil {
		t.Fatal(err)
	}
	var status, lastError string
	if err := s.db.QueryRow(`SELECT status,last_error FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &lastError); err != nil || status != "terminal_failed" || lastError != "final failure" {
		t.Fatalf("final failure not retained: status=%q lastError=%q err=%v", status, lastError, err)
	}
}

func TestDirectWriteCannotReleaseActiveLegacyWake(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "legacy occupant"}); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil {
		t.Fatalf("initial wake claim: %+v %v", wake, err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='pending',lease_token='',lease_expires='',last_error='forged' WHERE event_id=?`, wake.EventID); err == nil {
		t.Fatal("direct write released an active wake and changed its evidence")
	}
}

func TestClaimDoesNotAcknowledgeAmbiguousLegacyWake(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "current occupant"}); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil {
		t.Fatalf("initial wake claim: %+v %v", wake, err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTask("lane", "ambiguous", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	var status, token, ack string
	if err := s.db.QueryRow(`SELECT status,lease_token,ack_ref FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &token, &ack); err != nil || status != "leased" || token != wake.LeaseToken || ack != "" {
		t.Fatalf("claim misattributed legacy wake: status=%q token=%q ack=%q err=%v", status, token, ack, err)
	}
}

func TestExplicitAckDoesNotAttributeAmbiguousLegacyWake(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "ambiguous", Subject: "current occupant"}); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake == nil {
		t.Fatalf("initial wake claim: %+v %v", wake, err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "ambiguous", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckWakeEvent(wake.EventID, wake.LeaseToken, "task-lease:lane:ambiguous:"+lease.Token); err == nil {
		t.Fatal("explicit acknowledgment attributed an ambiguous wake to the current occupant")
	}
	var status, token, ack string
	if err := s.db.QueryRow(`SELECT status,lease_token,ack_ref FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &token, &ack); err != nil || status != "leased" || token != wake.LeaseToken || ack != "" {
		t.Fatalf("ambiguous wake evidence changed: status=%q token=%q ack=%q err=%v", status, token, ack, err)
	}
}

func TestDirectInsertCannotForgeRetiredWakeAck(t *testing.T) {
	s := openTestStore(t)
	_, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "ambiguous", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"ambiguous","to_agent":"other","to_task_id":"ambiguous"}`)
	if err != nil {
		t.Fatal(err)
	}
	if pgTestDSN() != "" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,ack_ref,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"control", "control", "other-lane", "ledger_task", "independent", "fixture", "acked", "fixture", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("control insert should be allowed: %v", err)
	}
	_, err = s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,ack_ref,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"forged", "forged", "lane", "ledger_task", "ambiguous", "forged", "acked", "task-lease:lane:ambiguous:fake", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	if err == nil {
		t.Fatal("accepted forged acknowledgment at a retired address")
	}
}

func TestMigrationReimportsHistoricalRetiredWakeAck(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,ack_ref,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"historic", "historic", "lane", "ledger_task", "old", "historic", "acked", "old-receipt", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"legacy", "2025-12-01T00:00:00Z", "old", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"old","to_agent":"other","to_task_id":"old"}`); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("first import: %v", err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("idempotent import of historical acknowledgment: %v", err)
	}
	if _, err := dst.exec(`UPDATE wake_events SET reason='different' WHERE event_id='historic'`); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil {
		t.Fatal("import accepted a conflicting historical wake")
	}
	var reason string
	if err := dst.db.QueryRow(`SELECT reason FROM wake_events WHERE event_id='historic'`).Scan(&reason); err != nil || reason != "different" {
		t.Fatalf("failed import changed destination: reason=%q err=%v", reason, err)
	}
}

func TestMigrationRestoresMissingHistoricalWakeWithExistingAudit(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,ack_ref,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"historic", "historic", "lane", "ledger_task", "old", "historic", "acked", "old-receipt", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	audit := `INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?,?)`
	auditArgs := []any{"legacy", "2025-12-01T00:00:00Z", "old", "other", TaskTransferOp, "", "", "", "transferred", `{"from_agent":"lane","from_task_id":"old","to_agent":"other","to_task_id":"old"}`}
	if _, err := src.exec(audit, auditArgs...); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	if _, err := dst.exec(audit, auditArgs...); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("import into destination with matching existing audit: %v", err)
	}
	assertGuard := func() {
		t.Helper()
		if _, err := dst.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,ack_ref,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			"forged", "forged", "lane", "ledger_task", "old", "forged", "acked", "fake", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err == nil {
			t.Fatal("import left the retired wake insert guard disabled")
		}
	}
	assertGuard()
	if _, err := dst.exec(`UPDATE wake_events SET reason='different' WHERE event_id='historic'`); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil {
		t.Fatal("expected conflicting import to roll back")
	}
	assertGuard()
}

func TestPostgresServiceRoleCannotImportTaskIdentity(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	dst.db.SetMaxOpenConns(1)
	if _, err := dst.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = dst.db.Exec(`RESET ROLE`) }()
	_, err = MigrateStore(src, dst, MigrateOptions{})
	if err == nil || !(strings.Contains(err.Error(), "requires the task table owner") || strings.Contains(err.Error(), "requires the wake table owner") || strings.Contains(err.Error(), "historical wake import requires router_migrator")) {
		t.Fatalf("service-role import should be refused: %v", err)
	}
	var rows int
	if err := dst.db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("refused import left task rows: %d %v", rows, err)
	}
}

func TestPostgresImportRejectsNonstandardGuardMode(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, tc := range []struct{ table, trigger string }{
		{"wake_events", "wakes_retired_address_guard"},
		{"tasks", "tasks_identity_guard"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			if err := src.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "source"}); err != nil {
				t.Fatal(err)
			}
			dst := openTestStore(t)
			if _, err := dst.db.Exec(`ALTER TABLE ` + tc.table + ` ENABLE ALWAYS TRIGGER ` + tc.trigger); err != nil {
				t.Fatal(err)
			}
			if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil || !strings.Contains(err.Error(), "unexpected enable mode") {
				t.Fatalf("import should reject nonstandard trigger mode: %v", err)
			}
			var mode string
			if err := dst.db.QueryRow(`SELECT tgenabled::text FROM pg_catalog.pg_trigger WHERE tgrelid=?::regclass AND tgname=?`, "router."+tc.table, tc.trigger).Scan(&mode); err != nil || mode != "A" {
				t.Fatalf("trigger mode changed after rejected import: mode=%q err=%v", mode, err)
			}
		})
	}
}

func TestPostgresMigratorRoleCanImportTaskIdentity(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "src.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	dst.db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`ALTER TABLE router.tasks OWNER TO router_migrator`,
		`ALTER TABLE router.task_transfer_custody OWNER TO router_migrator`,
		`GRANT USAGE ON SCHEMA router TO router_migrator`,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA router TO router_migrator`,
		`SET ROLE router_migrator`,
	} {
		if _, err := dst.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = dst.db.Exec(`RESET ROLE`) }()
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("migration-role import: %v", err)
	}
	second, err := MigrateStore(src, dst, MigrateOptions{})
	if err != nil || second.Wrote["task_transfer_custody"] != 0 {
		t.Fatalf("migration-role repeat: %v", err)
	}
	rep, err := dst.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("post-import reversal: %+v %v", rep, err)
	}
}

func TestTaskDependencySurvivesRepeatedTransferAndReversal(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{{Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"}, {Agent: "old", TaskID: "z-blocker", Subject: "original blocker"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	for cycle := 0; cycle < 2; cycle++ {
		forward, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false)
		if err != nil || forward.Moved != 2 {
			t.Fatalf("cycle %d forward: %+v %v", cycle, forward, err)
		}
		elig, err := s.TaskEligibility("new", "a-child")
		if err != nil || elig.Claimable || elig.BlockedByState != "task:pending" {
			t.Fatalf("cycle %d moved dependency: %+v %v", cycle, elig, err)
		}
		reverse, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
		if err != nil || reverse.Moved != 2 {
			t.Fatalf("cycle %d reverse: %+v %v", cycle, reverse, err)
		}
		elig, err = s.TaskEligibility("old", "a-child")
		if err != nil || elig.Claimable || elig.BlockedByState != "task:pending" {
			t.Fatalf("cycle %d restored dependency: %+v %v", cycle, elig, err)
		}
	}
}

func TestPostgresTaskWriterThenWakeDoesNotDeadlockTransfer(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := peer.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE tasks SET subject=subject WHERE agent='old' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		rep TaskTransferReport
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := peer.TransferAliasTasks("old", "new", "fixture", "forward", false)
		done <- result{rep, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := s.db.QueryRow(`SELECT COALESCE((SELECT wait_event_type='Lock' FROM pg_stat_activity WHERE pid=?),false)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case result := <-done:
			t.Fatalf("transfer did not wait for writer: %+v", result)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("transfer did not reach lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	until := s.clock().UTC().Add(time.Minute).Format(time.RFC3339)
	if _, err := tx.Exec(`UPDATE wake_events SET status='leased',lease_token='fixture',lease_expires=? WHERE agent='old' AND source_kind='ledger_task' AND source_id='task'`, until); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || result.rep.Moved != 0 || result.rep.Skipped != 1 {
			t.Fatalf("transfer ignored live wake: %+v %v", result.rep, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transfer deadlocked after writer committed")
	}
}

func TestPostgresServiceCannotEraseTransferCustody(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = peer.db.Exec(`RESET ROLE`) }()
	if _, err := peer.db.Exec(`DELETE FROM task_transfer_custody WHERE from_agent='old' AND from_task_id='task'`); err == nil {
		t.Fatal("ordinary service role could erase transfer custody")
	}
}

func TestPostgresServiceCanTransferAndReverseWithProtectedCustody(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = peer.db.Exec(`RESET ROLE`) }()
	forward, err := peer.TransferAliasTasks("old", "new", "fixture", "forward", false)
	if err != nil || forward.Moved != 1 {
		t.Fatalf("service transfer: %+v %v", forward, err)
	}
	reverse, err := peer.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil || reverse.Moved != 1 {
		t.Fatalf("service reversal: %+v %v", reverse, err)
	}
	if task, err := peer.GetTask("old", "task"); err != nil || task.Subject != "original" {
		t.Fatalf("service reversal lost task: %+v %v", task, err)
	}
}

func TestPostgresServiceCannotForgeTransferCustody(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "unrelated"}); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='new' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = peer.db.Exec(`RESET ROLE`) }()
	if _, err := peer.db.Exec(`SELECT router.record_task_transfer(?,?,?,?,?,?,?,?)`, "forged", identity, "old", "task", "new", "task", "self", 0); err == nil {
		t.Fatal("service created custody without a corresponding move")
	}
	if _, err := peer.db.Exec(`INSERT INTO task_transfer_custody(transfer_id,row_identity,from_agent,from_task_id,to_agent,to_task_id,responsible_party,collision,active) VALUES(?,?,?,?,?,?,?,?,1)`, "forged", identity, "old", "task", "new", "task", "self", 0); err == nil {
		t.Fatal("service inserted forged custody directly")
	}
}

func TestPostgresTransferDoesNotBlockUnrelatedLane(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "source"}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	var interrupted bool
	_, err := s.transferAliasTasks("old", "new", "fixture", "forward", false, func(id string) {
		if id != "" {
			return
		}
		go func() {
			finished <- peer.AddTask(Task{Agent: "unrelated", TaskID: "independent", Subject: "independent"})
		}()
		select {
		case err := <-finished:
			if err != nil {
				t.Errorf("unrelated write failed: %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			interrupted = true
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if interrupted {
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("unrelated write never recovered")
		}
		t.Fatal("transfer blocked an unrelated lane")
	}
}

func TestPostgresTransferDoesNotBlockUnrelatedWakeClaim(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, task := range []Task{{Agent: "old", TaskID: "old-task", Subject: "old"}, {Agent: "other", TaskID: "other-task", Subject: "other"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='expired',lease_expires='2000-01-01T00:00:00Z' WHERE agent='old' AND source_kind='ledger_task' AND source_id='old-task'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		wake *WakeEvent
		err  error
	}
	done := make(chan result, 1)
	var blocked bool
	_, err := s.transferAliasTasks("old", "new", "fixture", "forward", false, func(id string) {
		if id != "" {
			return
		}
		go func() { wake, err := peer.ClaimWakeEventFor("other", time.Minute); done <- result{wake, err} }()
		select {
		case result := <-done:
			if result.err != nil || result.wake == nil || result.wake.Agent != "other" {
				t.Errorf("unrelated wake claim: %+v %v", result.wake, result.err)
			}
		case <-time.After(500 * time.Millisecond):
			blocked = true
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if blocked {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("wake did not recover")
		}
		t.Fatal("transfer blocked unrelated wake claim")
	}
}

func TestScopedWakeClaimOnlyExpiresItsOwnLane(t *testing.T) {
	s := openTestStore(t)
	for _, agent := range []string{"lane-a", "lane-b"} {
		if err := s.AddTask(Task{Agent: agent, TaskID: "task", Subject: agent}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='expired',lease_expires='2000-01-01T00:00:00Z' WHERE source_kind='ledger_task'`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil || wake == nil || wake.Agent != "lane-a" {
		t.Fatalf("scoped claim: %+v %v", wake, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE agent='lane-b' AND source_kind='ledger_task'`).Scan(&status); err != nil || status != "leased" {
		t.Fatalf("other lane unexpectedly swept: %q %v", status, err)
	}
	wake, err = s.ClaimWakeEvent(time.Minute)
	if err != nil || wake == nil || wake.Agent != "lane-b" {
		t.Fatalf("unscoped recovery: %+v %v", wake, err)
	}
}

func TestPostgresTransferRejectsOldRepeatableReadWriter(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	writer, err := peer.db.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	var n int
	if err := writer.QueryRow(`SELECT count(*) FROM router.tasks WHERE agent='old'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("snapshot setup: %d %v", n, err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	_, err = writer.Exec(`INSERT INTO router.tasks(agent,task_id,subject,status,responsible_party,blocked_by,created,updated) VALUES('old','late','late','pending','self','blocker','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 40001") {
		t.Fatalf("old snapshot did not abort: %v", err)
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetTask("old", "late"); err == nil {
		t.Fatal("stale task committed")
	}
}

func TestPostgresTransitionAcceptsV30ButRefusesTransfer(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if _, err := s.db.Exec(`UPDATE router.schema_version SET version=30`); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenPostgres(pgTestDSN())
	if err != nil {
		t.Fatalf("transition binary rejected v30 schema stamp: %v", err)
	}
	defer opened.Close()
	if _, err := opened.TransferAliasTasks("old", "new", "fixture", "forward", false); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("requires schema %d", postgresSchemaVersion)) {
		t.Fatalf("v30 transfer was not refused: %v", err)
	}
}

func TestPostgresTransitionAcrossActualV30AndV31(t *testing.T) {
	dsn := pgTestDSN()
	oldSchemaPath := os.Getenv("TASK_V30_SCHEMA")
	if dsn == "" || oldSchemaPath == "" {
		t.Skip("requires isolated PostgreSQL and v30 schema fixture")
	}
	oldSchema, err := os.ReadFile(oldSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", postgresDSN(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(oldSchema)} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v30 setup: %v", err)
		}
	}
	s, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("open actual v30: %v", err)
	}
	defer s.Close()
	if version, err := s.LedgerSchemaVersion(); err != nil || version != 30 {
		t.Fatalf("v30 readback: %d %v", version, err)
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("requires schema %d", postgresSchemaVersion)) {
		t.Fatalf("v30 transfer was not refused: %v", err)
	}
	var oldSnapshot taskResumeSnapshot
	if err := s.withTaskEvidenceTx(context.Background(), func(tx taskEvidenceTx) error {
		var err error
		oldSnapshot, err = taskResumeRead(context.Background(), tx, "old", "task", true)
		return err
	}); err != nil || oldSnapshot[29].Valid {
		t.Fatalf("v30 resume snapshot: %+v %v", oldSnapshot[29], err)
	}
	if _, err := db.Exec(PostgresSchemaSQL); err != nil {
		t.Fatalf("upgrade to v31: %v", err)
	}
	if version, err := s.LedgerSchemaVersion(); err != nil || version != postgresSchemaVersion {
		t.Fatalf("live schema readback: %d %v", version, err)
	}
	var newSnapshot taskResumeSnapshot
	if err := s.withTaskEvidenceTx(context.Background(), func(tx taskEvidenceTx) error {
		var err error
		newSnapshot, err = taskResumeRead(context.Background(), tx, "old", "task", true)
		return err
	}); err != nil || !newSnapshot[29].Valid || oldSnapshot.version() == newSnapshot.version() {
		t.Fatalf("v31 resume identity: %+v %v", newSnapshot[29], err)
	}
	rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("v31 transfer: %+v %v", rep, err)
	}
}

func TestPostgresReceiptGenerationUpgradeFencesLegacyWriter(t *testing.T) {
	dsn, oldSchemaPath := pgTestDSN(), os.Getenv("TASK_V30_SCHEMA")
	if dsn == "" || oldSchemaPath == "" {
		t.Skip("requires isolated PostgreSQL and v30 schema fixture")
	}
	oldSchema, err := os.ReadFile(oldSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", postgresDSN(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(oldSchema)} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.Exec(`INSERT INTO router.state(key,value) VALUES('task-receipt:lane/before','fixture')`); err != nil {
		t.Fatal(err)
	}
	ready, commitUpgrade, finished := make(chan error, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		tx, err := db.Begin()
		if err != nil {
			ready <- err
			return
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(PostgresSchemaSQL); err != nil {
			ready <- err
			return
		}
		ready <- nil
		<-commitUpgrade
		finished <- tx.Commit()
	}()
	select {
	case err := <-ready:
		t.Fatalf("upgrade did not wait for preexisting writer: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("upgrade did not complete its statements")
	}
	late := make(chan error, 1)
	go func() {
		_, err := db.Exec(`INSERT INTO router.state(key,value) VALUES('task-receipt:lane/after','fixture')`)
		late <- err
	}()
	select {
	case err := <-late:
		t.Fatalf("legacy writer passed uncommitted upgrade: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(commitUpgrade)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("upgrade commit did not finish")
	}
	select {
	case err := <-late:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("legacy writer did not resume")
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM router.receipt_check_generation WHERE key IN ('task-receipt:lane/before','task-receipt:lane/after') AND generation<>'' AND bound_identity=''`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("upgrade lost or falsely bound receipt generations: count=%d err=%v", count, err)
	}
}

func TestPostgresSchemaUpgradeWaitsBeforeLockingTaskTable(t *testing.T) {
	dsn := pgTestDSN()
	oldSchemaPath := os.Getenv("TASK_V30_SCHEMA")
	if dsn == "" || oldSchemaPath == "" {
		t.Skip("requires isolated PostgreSQL and v30 schema fixture")
	}
	oldSchema, err := os.ReadFile(oldSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", postgresDSN(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(oldSchema)} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	peer, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	peer.db.SetMaxOpenConns(1)
	var pid int
	if err := peer.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SET LOCAL lock_timeout='1s'`); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := tx.QueryRow(`SELECT version FROM router.schema_version FOR SHARE`).Scan(&version); err != nil || version != 30 {
		t.Fatalf("version lock: %d %v", version, err)
	}
	done := make(chan error, 1)
	go func() { _, err := peer.db.Exec(PostgresSchemaSQL); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := s.db.QueryRow(`SELECT COALESCE((SELECT wait_event_type='Lock' FROM pg_stat_activity WHERE pid=?),false)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("upgrade did not wait for active operation: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("upgrade did not reach lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var count int
	err = tx.QueryRow(`SELECT count(*) FROM router.tasks`).Scan(&count)
	if err != nil {
		t.Fatalf("upgrade locked task table while waiting for active operation: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upgrade did not finish")
	}
}

func TestTransferCreatesWakeAfterCompletedBlockerMoves(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{{Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"}, {Agent: "old", TaskID: "z-blocker", Subject: "blocker"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='z-blocker'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "review", false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id='a-child' AND status='pending'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("transferred actionable child has %d pending wakes; want 1", n)
	}
}

func TestReverseCreatesWakeAfterCompletedBlockerMoves(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{{Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"}, {Agent: "old", TaskID: "z-blocker", Subject: "blocker"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='z-blocker'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='a-child' AND status='pending'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("restored actionable child has %d pending wakes; want 1", n)
	}
}

func TestReverseHoldsBlockerWithSuccessorOwnedDependent(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "blocker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "child", Subject: "child", BlockedBy: "blocker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetTask("new", "blocker"); err != nil {
		t.Fatalf("reversed blocker still needed by successor task: %v", err)
	}
}

func TestTransferDoesNotResolveDestinationExternalReason(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "review", Subject: "source task"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "new", TaskID: "child", Subject: "unrelated destination work", BlockedBy: "review"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='review'`); err != nil {
		t.Fatal(err)
	}
	before, err := s.TaskEligibility("new", "child")
	if err != nil || before.Claimable || before.BlockedByState != "external-reason" {
		t.Fatalf("invalid fixture: %+v %v", before, err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "review", false); err != nil {
		t.Fatal(err)
	}
	after, err := s.TaskEligibility("new", "child")
	if err != nil || after.Claimable || after.BlockedByState != "external-reason" {
		t.Fatalf("destination external reason changed: %+v %v", after, err)
	}
}

func TestTransferDoesNotStrandConcurrentSourceDependentPostgres(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	started, finished := make(chan struct{}), make(chan error, 1)
	_, err := s.transferAliasTasks("old", "new", "fixture", "review", false, func(id string) {
		if id != "" {
			return
		}
		go func() {
			close(started)
			finished <- peer.AddTask(Task{Agent: "old", TaskID: "late-child", Subject: "late", BlockedBy: "blocker"})
		}()
		<-started
		select {
		case <-finished:
			t.Fatal("writer escaped the transfer fence")
		case <-time.After(100 * time.Millisecond):
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			return
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not resolve after transfer")
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "unrelated reused id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='blocker'`); err != nil {
		t.Fatal(err)
	}
	elig, err := s.TaskEligibility("old", "late-child")
	if err != nil {
		t.Fatal(err)
	}
	if elig.Claimable {
		t.Fatal("late dependent was rebound to unrelated completed work")
	}
}

// This scratch-only experiment tests PostgreSQL snapshot refresh after a trigger
// waits for a guard row. It does not install a production fence.
func TestPostgresVolatileFenceSeesReservationAfterWait(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE fence_experiment_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_experiment_guard VALUES (1,0);`,
		`CREATE TABLE fence_experiment_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_experiment_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_experiment_guard WHERE id=1 FOR UPDATE; IF EXISTS (SELECT 1 FROM fence_experiment_reservation WHERE agent=NEW.agent AND task_id IN (NEW.task_id,NEW.blocked_by)) THEN RAISE EXCEPTION 'reserved transferred identity'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_experiment_check BEFORE INSERT ON tasks FOR EACH ROW EXECUTE FUNCTION fence_experiment_check();`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	var pid int
	if err := peer.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE fence_experiment_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO fence_experiment_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		finished <- peer.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "blocker"})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := s.db.QueryRow(`SELECT COALESCE((SELECT wait_event_type='Lock' FROM pg_stat_activity WHERE pid=$1),false)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("writer did not wait: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("writer never reached lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("writer ignored committed reservation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not finish")
	}
	if err := peer.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "reused"}); err == nil {
		t.Fatal("reserved ID was reused")
	}
	if err := peer.AddTask(Task{Agent: "other", TaskID: "free", Subject: "unrelated"}); err != nil {
		t.Fatalf("unrelated writer failed: %v", err)
	}
}
