package routerstore

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A trigger introduces a collision after the first moved row. It models the
// state that another connection can create between per-row transactions.
func TestTransferLateCollisionPreservesDependency(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("SQLite trigger fixture; PostgreSQL interleaving is covered separately")
	}
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"},
		{Agent: "old", TaskID: "z-blocker", Subject: "original blocker"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`CREATE TRIGGER fixture_late_collision AFTER UPDATE OF agent ON tasks
		WHEN OLD.agent='old' AND OLD.task_id='a-child' AND NEW.agent='new'
		BEGIN
			INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated)
			VALUES('new','z-blocker','unrelated successor','done','new','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
		END;`); err != nil {
		t.Fatal(err)
	}
	_, err := s.TransferAliasTasks("old", "new", "fixture", "review", false)
	if err != nil {
		if !strings.Contains(err.Error(), "appeared during transfer") {
			t.Fatalf("unexpected failure: %v", err)
		}
		if _, getErr := s.GetTask("old", "a-child"); getErr != nil {
			t.Fatalf("failed drain left child moved: %v", getErr)
		}
		if _, getErr := s.GetTask("old", "z-blocker"); getErr != nil {
			t.Fatalf("failed drain left blocker moved: %v", getErr)
		}
		if _, getErr := s.GetTask("new", "a-child"); !errors.Is(getErr, ErrNotFound) {
			t.Fatalf("partial child move survived: %v", getErr)
		}
		if n := len(transferAudits(t, s)); n != 0 {
			t.Fatalf("rollback retained %d audit rows", n)
		}
		return
	}
	child, err := s.GetTask("new", "a-child")
	if err != nil {
		t.Fatal(err)
	}
	elig, err := s.TaskEligibility("new", "a-child")
	if err != nil {
		t.Fatal(err)
	}
	if child.BlockedBy == "z-blocker" || elig.Claimable {
		t.Fatalf("dependency rebound to unrelated task: child=%+v eligibility=%+v", child, elig)
	}
}

func TestTransferLateCollisionRollsBackPostgres(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"},
		{Agent: "old", TaskID: "z-blocker", Subject: "original blocker"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	interleaved := false
	writer := make(chan error, 1)
	report, err := s.transferAliasTasks("old", "new", "fixture", "review", false, func(id string) {
		if id != "z-blocker" {
			return
		}
		interleaved = true
		go func() {
			writer <- peer.AddTask(Task{Agent: "new", TaskID: "z-blocker", Subject: "unrelated successor", ResponsibleParty: "new"})
		}()
		select {
		case err := <-writer:
			t.Fatalf("concurrent collision did not wait: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	})
	if !interleaved || err != nil || report.Moved != 2 {
		t.Fatalf("drain with serialized collision: interleaved=%v report=%+v err=%v", interleaved, report, err)
	}
	select {
	case err := <-writer:
		if err == nil {
			t.Fatal("concurrent collision replaced moved blocker")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent collision remained blocked")
	}
	elig, err := s.TaskEligibility("new", "a-child")
	if err != nil || elig.Claimable || elig.BlockedByState != "task:pending" {
		t.Fatalf("dependency changed: %+v %v", elig, err)
	}
}

func TestTransferDryRunDoesNotBlockConcurrentWriter(t *testing.T) {
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "sample", Subject: "before"}); err != nil {
		t.Fatal(err)
	}
	wrote := false
	rep, err := s.transferAliasTasks("old", "new", "fixture", "preview", true, func(id string) {
		if id != "" {
			return
		}
		if _, err := peer.exec(`UPDATE tasks SET subject='concurrent writer' WHERE agent='old' AND task_id='sample'`); err != nil {
			t.Fatalf("preview blocked concurrent writer: %v", err)
		}
		wrote = true
	})
	if err != nil || !wrote || !rep.DryRun || !rep.SnapshotOnly {
		t.Fatalf("dry run=%+v wrote=%v err=%v", rep, wrote, err)
	}
	if task, err := s.GetTask("old", "sample"); err != nil || task.Subject != "concurrent writer" {
		t.Fatalf("writer outcome=%+v err=%v", task, err)
	}
}

func TestReverseDryRunDoesNotBlockConcurrentWriter(t *testing.T) {
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "sample", Subject: "before"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil {
		t.Fatal(err)
	}
	wrote := false
	rep, err := s.reverseAliasTasks("old", "new", "fixture", "preview", true, func() {
		if _, err := peer.exec(`UPDATE tasks SET subject='concurrent writer' WHERE agent='new' AND task_id='sample'`); err != nil {
			t.Fatalf("reverse preview blocked concurrent writer: %v", err)
		}
		wrote = true
	})
	if err != nil || !wrote || !rep.DryRun || !rep.SnapshotOnly {
		t.Fatalf("dry run=%+v wrote=%v err=%v", rep, wrote, err)
	}
	if task, err := s.GetTask("new", "sample"); err != nil || task.Subject != "concurrent writer" {
		t.Fatalf("writer outcome=%+v err=%v", task, err)
	}
}

func TestTransferDoesNotRewriteLiveLeasedDependent(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "dup", Subject: "old blocker"},
		{Agent: "new", TaskID: "dup", Subject: "collision"},
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "dup"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='dup'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTask("old", "child", "fixture-worker", "fixture-thread", 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	_, _ = s.TransferAliasTasks("old", "new", "fixture", "review", false)
	child, err := s.GetTask("old", "child")
	if err != nil {
		t.Fatal(err)
	}
	if child.BlockedBy != "dup" || child.Status != "in-progress" {
		t.Fatalf("live leased dependent changed: %+v", child)
	}
}

func TestTransferDoesNotRebindMissingSourceDependency(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "external-review-pending"},
		{Agent: "new", TaskID: "external-review-pending", Subject: "unrelated successor task"},
		{Agent: "old", TaskID: "independent", Subject: "independent work"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='new' AND task_id='external-review-pending'`); err != nil {
		t.Fatal(err)
	}
	before, err := s.TaskEligibility("old", "child")
	if err != nil || before.Claimable {
		t.Fatalf("fixture must begin unresolved: %+v %v", before, err)
	}
	rep, err := s.TransferAliasTasks("old", "new", "fixture", "review", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Moved != 1 || rep.Skipped != 1 {
		t.Fatalf("independent work should move while unresolved dependency stays: %+v", rep)
	}
	child, err := s.GetTask("old", "child")
	if err != nil || child.BlockedBy != "external-review-pending" {
		t.Fatalf("unresolved child changed: %+v %v", child, err)
	}
	after, err := s.TaskEligibility("old", "child")
	if err != nil || after.Claimable || after.BlockedByState != "external-reason" {
		t.Fatalf("source dependency changed meaning: %+v %v", after, err)
	}
	if _, err := s.GetTask("new", "child"); err == nil {
		t.Fatal("unresolved child moved into successor namespace")
	}
}

func TestTransferRemapsDependentWhenBothIDsCollide(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "a-child", Subject: "dependent", BlockedBy: "z-blocker"},
		{Agent: "old", TaskID: "z-blocker", Subject: "actual blocker"},
		{Agent: "new", TaskID: "a-child", Subject: "unrelated child"},
		{Agent: "new", TaskID: "z-blocker", Subject: "unrelated blocker"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='new' AND task_id='z-blocker'`); err != nil {
		t.Fatal(err)
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "review", false); err != nil || rep.Moved != 2 {
		t.Fatalf("drain=%+v err=%v", rep, err)
	}
	child, err := s.GetTask("new", "a-child--from-old")
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := s.GetTask("new", "z-blocker--from-old")
	if err != nil || blocker.Subject != "actual blocker" {
		t.Fatalf("moved blocker not preserved: %+v %v", blocker, err)
	}
	elig, err := s.TaskEligibility("new", "a-child--from-old")
	if err != nil {
		t.Fatal(err)
	}
	if child.BlockedBy != "z-blocker--from-old" || elig.Claimable || elig.BlockedByState != "task:pending" {
		t.Fatalf("dependency rebound: child=%+v eligibility=%+v", child, elig)
	}
}

func TestTransferReservesNaturallyFreeIDsBeforeSuffixes(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "a", Subject: "colliding row"},
		{Agent: "old", TaskID: "a--from-old", Subject: "naturally free row"},
		{Agent: "new", TaskID: "a", Subject: "successor row"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "review", false); err != nil || rep.Moved != 2 {
		t.Fatalf("drain=%+v err=%v", rep, err)
	}
	if natural, err := s.GetTask("new", "a--from-old"); err != nil || natural.Subject != "naturally free row" {
		t.Fatalf("natural ID not preserved: %+v %v", natural, err)
	}
	if collision, err := s.GetTask("new", "a--from-old-2"); err != nil || collision.Subject != "colliding row" {
		t.Fatalf("collision suffix not allocated safely: %+v %v", collision, err)
	}
}

func TestReverseDoesNotRebindDependencyToReusedOrigin(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "new", TaskID: "z-blocker", Subject: "successor collision"},
		{Agent: "old", TaskID: "z-blocker", Subject: "original blocker"},
		{Agent: "old", TaskID: "a-child", Subject: "dependent", BlockedBy: "z-blocker"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
		t.Fatalf("forward: %+v %v", rep, err)
	}
	if err := s.AddTask(Task{Agent: "old", TaskID: "z-blocker", Subject: "unrelated reused origin"}); err == nil {
		t.Fatal("retired address was accepted by a normal writer")
	}
	// Reproduce a pre-existing conflicting row from a legacy or privileged
	// writer. This isolated fixture temporarily disables only the insert guard
	// inside its transaction, then restores it before testing reversal.
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	restore := `ALTER TABLE tasks ENABLE TRIGGER tasks_retired_address_guard`
	if s.dialect().name == "sqlite" {
		if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='tasks_fence_retired_insert'`).Scan(&restore); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`DROP TRIGGER tasks_fence_retired_insert`); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := tx.Exec(`ALTER TABLE tasks DISABLE TRIGGER tasks_retired_address_guard`); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.insertTask(tx.Exec, Task{Agent: "old", TaskID: "z-blocker", Subject: "unrelated reused origin", Status: "blocked"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(restore); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET status='done' WHERE agent='old' AND task_id='z-blocker'`); err != nil {
		t.Fatal(err)
	}
	_, reverseErr := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if reverseErr != nil {
		t.Fatalf("reverse: %v", reverseErr)
	}
	child, err := s.GetTask("old", "a-child")
	if errors.Is(err, ErrNotFound) {
		if _, sourceErr := s.GetTask("new", "a-child"); sourceErr != nil {
			t.Fatalf("dependent lost: %v", sourceErr)
		}
		return
	} // leaving the dependent with its original blocker is safe
	if err != nil {
		t.Fatal(err)
	}
	elig, err := s.TaskEligibility("old", "a-child")
	if err != nil {
		t.Fatal(err)
	}
	if elig.Claimable {
		t.Fatalf("reverse rebound dependency to unrelated completed origin: child=%+v eligibility=%+v", child, elig)
	}
}
