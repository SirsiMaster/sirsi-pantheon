package routerstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrototypeScopedCycleCollisionReverse(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "a", Subject: "a", BlockedBy: "b"},
		{Agent: "old", TaskID: "b", Subject: "b", BlockedBy: "a"},
		{Agent: "new", TaskID: "a", Subject: "unrelated a"},
		{Agent: "new", TaskID: "b", Subject: "unrelated b"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET agent='new',task_id='other' WHERE agent='old' AND task_id='a'`); err == nil {
		t.Fatal("standalone cycle move accepted")
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "preview", true); err != nil || rep.WouldMove != 2 {
		t.Fatalf("preview: %+v %v", rep, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM task_transfer_scope`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("preview scope=%d %v", n, err)
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
		t.Fatalf("forward: %+v %v", rep, err)
	}
	for id, want := range map[string]string{"a--from-old": "b--from-old", "b--from-old": "a--from-old"} {
		task, err := s.GetTask("new", id)
		if err != nil || task.BlockedBy != want {
			t.Fatalf("moved %s: %+v %v", id, task, err)
		}
	}
	if rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil || rep.Moved != 2 {
		t.Fatalf("reverse: %+v %v", rep, err)
	}
	for id, want := range map[string]string{"a": "b", "b": "a"} {
		task, err := s.GetTask("old", id)
		if err != nil || task.BlockedBy != want {
			t.Fatalf("restored %s: %+v %v", id, task, err)
		}
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM task_transfer_scope`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("scope after commit=%d %v", n, err)
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "again", false); err != nil || rep.Moved != 2 {
		t.Fatalf("repeat forward: %+v %v", rep, err)
	}
	for _, id := range []string{"a--from-old", "b--from-old"} {
		if _, err := s.GetTask("new", id); err != nil {
			t.Fatalf("same identity did not return to %s: %v", id, err)
		}
	}
}

func TestPrototypeScopeDoesNotSurviveFailedTransaction(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "a", Subject: "a", BlockedBy: "external"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	if err := scopedTaskMove(tx, "old", "a", "new", "a", "external"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM task_transfer_scope`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("scope after rollback=%d %v", n, err)
	}
	if _, err := s.exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='a'`); err == nil || !strings.Contains(err.Error(), "dependency move requires component transfer") {
		t.Fatalf("standalone move after rollback: %v", err)
	}
}

func TestPrototypeCycleSurvivesMigrationAndReversal(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "source.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for _, task := range []Task{{Agent: "old", TaskID: "a", Subject: "a", BlockedBy: "b"}, {Agent: "old", TaskID: "b", Subject: "b", BlockedBy: "a"}, {Agent: "new", TaskID: "a", Subject: "other a"}, {Agent: "new", TaskID: "b", Subject: "other b"}} {
		if err := src.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := src.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
		t.Fatalf("source transfer: %+v %v", rep, err)
	}
	dst := openTestStore(t)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	rep, err := dst.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
	if err != nil || rep.Moved != 2 {
		t.Fatalf("migrated reverse: %+v %v", rep, err)
	}
	for id, want := range map[string]string{"a": "b", "b": "a"} {
		task, err := dst.GetTask("old", id)
		if err != nil || task.BlockedBy != want {
			t.Fatalf("migrated %s: %+v %v", id, task, err)
		}
	}
}
func TestPrototypePostgresServiceScopedCycle(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	for _, task := range []Task{{Agent: "old", TaskID: "a", Subject: "a", BlockedBy: "b"}, {Agent: "old", TaskID: "b", Subject: "b", BlockedBy: "a"}, {Agent: "new", TaskID: "a", Subject: "other a"}, {Agent: "new", TaskID: "b", Subject: "other b"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = peer.db.Exec(`RESET ROLE`) }()
	if rep, err := peer.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
		t.Fatalf("service transfer: %+v %v", rep, err)
	}
	if rep, err := peer.ReverseAliasTasks("old", "new", "fixture", "reverse", false); err != nil || rep.Moved != 2 {
		t.Fatalf("service reverse: %+v %v", rep, err)
	}
}

func TestPrototypePostgresDirectMoveRacingDependent(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "blocker"}); err != nil {
		t.Fatal(err)
	}
	peer := taskEvidencePeer(t, s)
	tx, err := peer.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,blocked_by,created,updated) VALUES('old','child','child','pending','self','blocker','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='blocker'`); err == nil || !strings.Contains(err.Error(), "SR001") {
		t.Fatalf("concurrent move did not fail with lane contention: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET agent='new' WHERE agent='old' AND task_id='blocker'`); err == nil || !strings.Contains(err.Error(), "dependency move requires component transfer") {
		t.Fatalf("committed dependent did not fence move: %v", err)
	}
	if _, err := s.GetTask("old", "blocker"); err != nil {
		t.Fatalf("blocker moved: %v", err)
	}
}

func TestReverseHoldsLiveWakeComponentButMovesIndependentTask(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "blocker", Subject: "blocker"},
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "blocker"},
		{Agent: "old", TaskID: "independent", Subject: "independent"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 3 {
		t.Fatalf("forward: %+v %v", rep, err)
	}
	expires := time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
	res, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='active-wake',lease_expires=? WHERE agent='new' AND source_kind='ledger_task' AND source_id='blocker' AND status='pending'`, expires)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("wake fixture rows=%d", n)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", dry)
		if err != nil || rep.Skipped != 2 || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
			t.Fatalf("dry=%v report=%+v err=%v", dry, rep, err)
		}
	}
	for _, id := range []string{"blocker", "child"} {
		if _, err := s.GetTask("new", id); err != nil {
			t.Fatalf("held %s: %v", id, err)
		}
	}
	if _, err := s.GetTask("old", "independent"); err != nil {
		t.Fatalf("independent task not reversed: %v", err)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id='blocker' AND lease_token='active-wake'`).Scan(&status, &token); err != nil || status != "leased" || token != "active-wake" {
		t.Fatalf("live wake changed: %q %q %v", status, token, err)
	}
}

func TestTransferPlansAroundRetiredDestinationAddresses(t *testing.T) {
	for _, suffix := range []bool{false, true} {
		t.Run(fmt.Sprintf("suffix=%v", suffix), func(t *testing.T) {
			s := openTestStore(t)
			retiredID := "task"
			if suffix {
				retiredID = "task--from-old"
			}
			if err := s.AddTask(Task{Agent: "new", TaskID: retiredID, Subject: "prior"}); err != nil {
				t.Fatal(err)
			}
			if rep, err := s.TransferAliasTasks("new", "archive", "fixture", "prior", false); err != nil || rep.Moved != 1 {
				t.Fatalf("retire prior: %+v %v", rep, err)
			}
			if suffix {
				if err := s.AddTask(Task{Agent: "new", TaskID: "task", Subject: "occupied"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "source"}); err != nil {
				t.Fatal(err)
			}
			want := "task--from-old"
			if suffix {
				want += "-2"
			}
			for _, dry := range []bool{true, false} {
				rep, err := s.TransferAliasTasks("old", "new", "fixture", "move", dry)
				if err != nil || len(rep.Transfers) != 1 || rep.Transfers[0].ToTaskID != want || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
					t.Fatalf("dry=%v want=%s report=%+v err=%v", dry, want, rep, err)
				}
			}
			moved, err := s.GetTask("new", want)
			if err != nil || moved.Subject != "source" {
				t.Fatalf("moved task: %+v %v", moved, err)
			}
		})
	}
}

func TestTransferHoldsUncertainWakeComponentButMovesIndependentTask(t *testing.T) {
	for _, expires := range []string{"", "not-a-time"} {
		t.Run(fmt.Sprintf("expiry=%q", expires), func(t *testing.T) {
			s := openTestStore(t)
			for _, task := range []Task{{Agent: "old", TaskID: "blocker", Subject: "blocker"}, {Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "blocker"}, {Agent: "old", TaskID: "independent", Subject: "independent"}} {
				if err := s.AddTask(task); err != nil {
					t.Fatal(err)
				}
			}
			res, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='uncertain-wake',lease_expires=? WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker' AND status='pending'`, expires)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n != 1 {
				t.Fatalf("wake fixture rows=%d", n)
			}
			for _, dry := range []bool{true, false} {
				rep, err := s.TransferAliasTasks("old", "new", "fixture", "move", dry)
				if err != nil || rep.Skipped != 2 || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
					t.Fatalf("dry=%v report=%+v err=%v", dry, rep, err)
				}
			}
			for _, id := range []string{"blocker", "child"} {
				if _, err := s.GetTask("old", id); err != nil {
					t.Fatalf("held %s: %v", id, err)
				}
			}
			if _, err := s.GetTask("new", "independent"); err != nil {
				t.Fatalf("independent task not moved: %v", err)
			}
			var status, token, stored string
			if err := s.db.QueryRow(`SELECT status,lease_token,lease_expires FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker' AND lease_token='uncertain-wake'`).Scan(&status, &token, &stored); err != nil || status != "leased" || token != "uncertain-wake" || stored != expires {
				t.Fatalf("wake changed: %q %q %q %v", status, token, stored, err)
			}
		})
	}
}

func TestTransferWakePlanningUsesConservativeClock(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%v", reverse), func(t *testing.T) {
			s := openTestStore(t)
			for _, task := range []Task{{Agent: "old", TaskID: "blocked", Subject: "blocked"}, {Agent: "old", TaskID: "independent", Subject: "independent"}} {
				if err := s.AddTask(task); err != nil {
					t.Fatal(err)
				}
			}
			agent := "old"
			if reverse {
				if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
					t.Fatalf("forward: %+v %v", rep, err)
				}
				agent = "new"
			}
			expires := time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
			res, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='live-wake',lease_expires=? WHERE agent=? AND source_kind='ledger_task' AND source_id='blocked' AND status='pending'`, expires, agent)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n != 1 {
				t.Fatalf("wake fixture rows=%d", n)
			}
			s.now = func() time.Time { return time.Now().UTC().Add(10 * time.Minute) }
			s.databaseNow = func() time.Time { return time.Now().UTC() }
			for _, dry := range []bool{true, false} {
				var rep TaskTransferReport
				var err error
				if reverse {
					rep, err = s.ReverseAliasTasks("old", "new", "fixture", "reverse", dry)
				} else {
					rep, err = s.TransferAliasTasks("old", "new", "fixture", "forward", dry)
				}
				if err != nil || rep.Skipped != 1 || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
					t.Fatalf("dry=%v report=%+v err=%v", dry, rep, err)
				}
			}
			var status, token string
			if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE agent=? AND source_kind='ledger_task' AND source_id='blocked' AND lease_token='live-wake'`, agent).Scan(&status, &token); err != nil || status != "leased" || token != "live-wake" {
				t.Fatalf("wake changed: %q %q %v", status, token, err)
			}
		})
	}
}

func TestTransferAndReverseHandleOffsetLeaseExpiries(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	// The instant is expired, but its +14 local representation sorts after
	// the current UTC text and exposes incorrect lexical comparisons.
	expired := time.Now().UTC().Add(-time.Hour).In(time.FixedZone("offset", 14*60*60)).Format(time.RFC3339)
	if _, err := s.exec(`UPDATE tasks SET lease_token='expired-task',lease_expires=? WHERE agent='old' AND task_id='task'`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='expired-wake',lease_expires=? WHERE agent='old' AND source_kind='ledger_task' AND source_id='task'`, expired); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", dry)
		if err != nil || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
			t.Fatalf("forward dry=%v: %+v %v", dry, rep, err)
		}
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='task'`).Scan(&status); err != nil || status != "superseded" {
		t.Fatalf("old wake not superseded: %q %v", status, err)
	}
	// Seed a distinct successor wake to exercise reverse supersession. The
	// task's intentionally poisoned pending lease suppresses automatic wake
	// creation, so clear it before constructing this isolated control.
	if _, err := s.exec(`UPDATE tasks SET lease_token='',lease_expires='' WHERE agent='new' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	if err := insertAliasTransferWake(tx, "new", "task", time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET lease_token='expired-task',lease_expires=? WHERE agent='new' AND task_id='task'`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='expired-new',lease_expires=? WHERE agent='new' AND source_kind='ledger_task' AND source_id='task' AND status='pending'`, expired); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.ReverseAliasTasks("old", "new", "fixture", "reverse", dry)
		if err != nil || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
			t.Fatalf("reverse dry=%v: %+v %v", dry, rep, err)
		}
	}
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id='task'`).Scan(&status); err != nil || status != "superseded" {
		t.Fatalf("new wake not superseded: %q %v", status, err)
	}
}

func TestTransferReclaimsExpiredTaskAndWakesSuccessor(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, offset := range []bool{false, true} {
			for _, exhausted := range []bool{false, true} {
				t.Run(fmt.Sprintf("reverse=%v/offset=%v/exhausted=%v", reverse, offset, exhausted), func(t *testing.T) {
					s := openTestStore(t)
					if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "fixture"}); err != nil {
						t.Fatal(err)
					}
					from, to := "old", "new"
					if reverse {
						if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 1 {
							t.Fatalf("initial forward: %+v %v", rep, err)
						}
						from, to = "new", "old"
					}
					lease, err := s.ClaimTask(from, "task", "worker", "thread", time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					expired := time.Now().UTC().Add(-time.Hour)
					if offset {
						expired = expired.In(time.FixedZone("offset", 14*60*60))
					}
					attempts := lease.Attempt
					if exhausted {
						attempts = MaxRetriesPerItem
					}
					if _, err := s.exec(`UPDATE tasks SET lease_expires=?,attempts=? WHERE agent=? AND task_id='task' AND lease_token=?`, expired.Format(time.RFC3339), attempts, from, lease.Token); err != nil {
						t.Fatal(err)
					}
					var rep TaskTransferReport
					if reverse {
						rep, err = s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
					} else {
						rep, err = s.TransferAliasTasks("old", "new", "fixture", "forward", false)
					}
					if err != nil || rep.Moved != 1 {
						t.Fatalf("transfer: %+v %v", rep, err)
					}
					var status, token string
					var gotAttempts int
					if err := s.db.QueryRow(`SELECT status,lease_token,attempts FROM tasks WHERE agent=? AND task_id='task'`, to).Scan(&status, &token, &gotAttempts); err != nil {
						t.Fatal(err)
					}
					if token != "" || gotAttempts != attempts {
						t.Fatalf("expired custody not reconciled: status=%q token=%q attempts=%d", status, token, gotAttempts)
					}
					var wakes int
					if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent=? AND source_kind='ledger_task' AND source_id='task' AND status='pending'`, to).Scan(&wakes); err != nil {
						t.Fatal(err)
					}
					if exhausted {
						if status != "blocked" || wakes != 0 {
							t.Fatalf("exhausted task status=%q wakes=%d", status, wakes)
						}
						return
					}
					if status != "in-progress" || wakes != 1 {
						t.Fatalf("actionable task status=%q wakes=%d", status, wakes)
					}
					next, err := s.ClaimTask(to, "task", "worker2", "thread2", time.Minute)
					if err != nil || next.Attempt != attempts+1 {
						t.Fatalf("successor claim: %+v %v", next, err)
					}
				})
			}
		}
	}
}

func TestTaskReclaimUnderstandsOffsetAndRejectsMalformedExpiry(t *testing.T) {
	for _, mode := range []string{"claim", "reclaim", "malformed", "date-only", "relative", "missing-seconds", "bad-date", "space-z", "space-offset"} {
		t.Run(mode, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
				t.Fatal(err)
			}
			lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			expires := time.Now().UTC().Add(-time.Hour).In(time.FixedZone("offset", 14*60*60)).Format(time.RFC3339)
			switch mode {
			case "malformed":
				expires = "not-a-time"
			case "date-only":
				expires = "2000-01-01"
			case "relative":
				expires = "yesterday"
			case "missing-seconds":
				expires = "2000-01-01T12:00+00:00"
			case "bad-date":
				expires = "2000-02-30T00:00:00Z"
			case "space-z":
				expires = "2000-01-01T00:00:00 Z"
			case "space-offset":
				expires = "2000-01-01T00:00:00 +00:00"
			}
			if _, err := s.exec(`UPDATE tasks SET lease_expires=? WHERE agent='lane' AND task_id='task'`, expires); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "claim":
				next, err := s.ClaimTask("lane", "task", "worker2", "thread2", time.Minute)
				if err != nil || next.Attempt != lease.Attempt+1 {
					t.Fatalf("offset claim: %+v %v", next, err)
				}
			case "reclaim":
				rows, err := s.ReclaimExpiredTaskLeases(false)
				if err != nil || len(rows) != 1 || rows[0].TaskID != "task" {
					t.Fatalf("offset reclaim: %+v %v", rows, err)
				}
			case "malformed", "date-only", "relative", "missing-seconds", "bad-date", "space-z", "space-offset":
				rows, err := s.ReclaimExpiredTaskLeases(false)
				if err != nil || len(rows) != 0 {
					t.Fatalf("malformed expiry reclaimed: %+v %v", rows, err)
				}
				var token string
				if err := s.db.QueryRow(`SELECT lease_token FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&token); err != nil || token != lease.Token {
					t.Fatalf("malformed expiry changed custody: %q %v", token, err)
				}
			}
		})
	}
}

func TestTaskReclaimDoesNotRoundFutureFractionToExpired(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	expires := base.Add(400 * time.Nanosecond).Format(time.RFC3339Nano)
	if _, err := s.exec(`UPDATE tasks SET lease_expires=? WHERE agent='lane' AND task_id='task'`, expires); err != nil {
		t.Fatal(err)
	}
	s.databaseNow = func() time.Time { return base }
	rows, err := s.reclaimExpiredTaskLeasesAt(false, base)
	if err != nil || len(rows) != 0 {
		t.Fatalf("future fraction reclaimed: %+v %v", rows, err)
	}
	var token string
	if err := s.db.QueryRow(`SELECT lease_token FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&token); err != nil || token != lease.Token {
		t.Fatalf("future fraction changed custody: %q %v", token, err)
	}
	s.databaseNow = func() time.Time { return base.Add(time.Second) }
	rows, err = s.reclaimExpiredTaskLeasesAt(false, base.Add(time.Second))
	if err != nil || len(rows) != 1 {
		t.Fatalf("expired fraction not reclaimed: %+v %v", rows, err)
	}
}

func TestTransferEqualityDeadlineIsHeldInPreviewAndApply(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, kind := range []string{"task", "wake"} {
			t.Run(fmt.Sprintf("reverse=%v/%s", reverse, kind), func(t *testing.T) {
				s := openTestStore(t)
				for _, id := range []string{"held", "independent"} {
					if err := s.AddTask(Task{Agent: "old", TaskID: id, Subject: id}); err != nil {
						t.Fatal(err)
					}
				}
				agent := "old"
				if reverse {
					if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 2 {
						t.Fatalf("forward: %+v %v", rep, err)
					}
					agent = "new"
				}
				base := time.Now().UTC().Truncate(time.Second)
				if kind == "task" {
					if _, err := s.exec(`UPDATE tasks SET lease_token='equal-task',lease_expires=? WHERE agent=? AND task_id='held'`, base.Format(time.RFC3339), agent); err != nil {
						t.Fatal(err)
					}
				} else {
					if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='equal-wake',lease_expires=? WHERE agent=? AND source_kind='ledger_task' AND source_id='held' AND status='pending'`, base.Format(time.RFC3339), agent); err != nil {
						t.Fatal(err)
					}
				}
				s.now = func() time.Time { return base }
				s.databaseNow = func() time.Time { return base }
				for _, dry := range []bool{true, false} {
					var rep TaskTransferReport
					var err error
					if reverse {
						rep, err = s.ReverseAliasTasks("old", "new", "fixture", "reverse", dry)
					} else {
						rep, err = s.TransferAliasTasks("old", "new", "fixture", "forward", dry)
					}
					if err != nil || rep.Skipped != 1 || (dry && rep.WouldMove != 1) || (!dry && rep.Moved != 1) {
						t.Fatalf("dry=%v report=%+v err=%v", dry, rep, err)
					}
				}
				if _, err := s.GetTask(agent, "held"); err != nil {
					t.Fatalf("equal deadline task moved: %v", err)
				}
			})
		}
	}
}

func TestExpiredTaskTransferRollsBackIfSuccessorWakeFails(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%v", reverse), func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "fixture"}); err != nil {
				t.Fatal(err)
			}
			from, to := "old", "new"
			if reverse {
				if rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false); err != nil || rep.Moved != 1 {
					t.Fatalf("setup transfer: %+v %v", rep, err)
				}
				from, to = "new", "old"
			}
			lease, err := s.ClaimTask(from, "task", "worker", "thread", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			expired := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
			if _, err := s.exec(`UPDATE tasks SET lease_expires=? WHERE agent=? AND task_id='task' AND lease_token=?`, expired, from, lease.Token); err != nil {
				t.Fatal(err)
			}
			if s.dialect().name == "postgres" {
				if _, err := s.db.Exec(`CREATE FUNCTION router.fixture_reject_wake() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.agent='` + to + `' THEN RAISE EXCEPTION 'fixture wake failure'; END IF; RETURN NEW; END $$`); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`CREATE TRIGGER fixture_reject_wake BEFORE INSERT ON wake_events FOR EACH ROW EXECUTE FUNCTION router.fixture_reject_wake()`); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.db.Exec(`CREATE TRIGGER fixture_reject_wake BEFORE INSERT ON wake_events WHEN NEW.agent='` + to + `' BEGIN SELECT RAISE(ABORT,'fixture wake failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if reverse {
				_, err = s.ReverseAliasTasks("old", "new", "fixture", "reverse", false)
			} else {
				_, err = s.TransferAliasTasks("old", "new", "fixture", "forward", false)
			}
			if err == nil || !strings.Contains(err.Error(), "fixture wake failure") {
				t.Fatalf("expected injected failure: %v", err)
			}
			var status, token, storedExpiry string
			var attempts int
			if err := s.db.QueryRow(`SELECT status,lease_token,lease_expires,attempts FROM tasks WHERE agent=? AND task_id='task'`, from).Scan(&status, &token, &storedExpiry, &attempts); err != nil || status != "in-progress" || token != lease.Token || storedExpiry != expired || attempts != lease.Attempt {
				t.Fatalf("rollback lost source custody: %q %q %q %d %v", status, token, storedExpiry, attempts, err)
			}
			if _, err := s.GetTask(to, "task"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("destination survived rollback: %v", err)
			}
			var scopes int
			if err := s.db.QueryRow(`SELECT count(*) FROM task_transfer_scope`).Scan(&scopes); err != nil || scopes != 0 {
				t.Fatalf("scope survived rollback: %d %v", scopes, err)
			}
		})
	}
}
