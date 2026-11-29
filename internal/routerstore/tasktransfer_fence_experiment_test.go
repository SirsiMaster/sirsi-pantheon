package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTransferContentionRetryDoesNotBroadenGenericLockErrors(t *testing.T) {
	if !isPostgresRetryable(&pgconn.PgError{Code: "SR001"}) {
		t.Fatal("transfer contention must be retryable")
	}
	if isPostgresRetryable(&pgconn.PgError{Code: "55P03"}) {
		t.Fatal("generic lock-not-available must retain its existing behavior")
	}
}

func TestSQLiteLegacyAddressLookupCost(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("SQLite fixture")
	}
	s := openTestStore(t)
	measure := func(label string) {
		start := time.Now()
		for i := 0; i < 100; i++ {
			var n int
			err := s.db.QueryRow(`SELECT 1 FROM task_retired_addresses WHERE agent=? AND task_id=? LIMIT 1`, "unrelated", "absent").Scan(&n)
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("lookup=%d %v", n, err)
			}
		}
		t.Logf("%s: 100 absent address lookups in %s", label, time.Since(start))
	}
	measure("empty")
	_, err := s.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<10000)
	 INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason)
	 SELECT 'fixture-'||i,'2026-01-01T00:00:00Z','task','new','alias-transfer','','','','transferred',json_object('from_agent','lane-'||i,'from_task_id','task') FROM seq`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT 1 FROM task_retired_addresses WHERE agent=? AND task_id=? LIMIT 1`, "unrelated", "absent")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		t.Log(detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	measure("10000 legacy records")
}

func TestPostgresLegacyAddressLookupCost(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	_, err := s.db.Exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason)
	 SELECT 'fixture-'||i,'2026-01-01T00:00:00Z','task','new','alias-transfer','','','','transferred',jsonb_build_object('from_agent','lane-'||i,'from_task_id','task')::text FROM generate_series(1,10000) i`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ANALYZE task_transfer_legacy_audit`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`EXPLAIN (ANALYZE, BUFFERS) SELECT 1 FROM task_retired_addresses WHERE agent=? AND task_id=? LIMIT 1`, "unrelated", "absent")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			t.Fatal(err)
		}
		t.Log(detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 100; i++ {
		var n int
		err := s.db.QueryRow(`SELECT 1 FROM task_retired_addresses WHERE agent=? AND task_id=? LIMIT 1`, "unrelated", "absent").Scan(&n)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("lookup=%d %v", n, err)
		}
	}
	t.Logf("10000 legacy records: 100 absent address lookups in %s", time.Since(start))
}

// This scratch experiment measures a per-lane try-lock, not the production
// transfer implementation. A refused affected-lane write is not a completed
// solution: callers would need a safe retry contract before rollout.
func TestPostgresLaneTryLockAllowsOtherLanesButRefusesAffectedWriter(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, stmt := range []string{
		`CREATE TABLE scratch_lane_write (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION scratch_lane_write_lock() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent, 782341)) THEN RAISE EXCEPTION 'lane busy' USING ERRCODE='55P03'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER scratch_lane_write_lock BEFORE INSERT OR UPDATE ON scratch_lane_write FOR EACH ROW EXECUTE FUNCTION scratch_lane_write_lock();`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782341))`, "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.db.Exec(`INSERT INTO scratch_lane_write VALUES(?,?)`, "other", "independent"); err != nil {
		t.Fatalf("unrelated lane failed: %v", err)
	}
	if _, err := peer.db.Exec(`INSERT INTO scratch_lane_write VALUES(?,?)`, "old", "affected"); err == nil || !strings.Contains(err.Error(), "55P03") {
		t.Fatalf("affected lane did not fail promptly with lock error: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.db.Exec(`INSERT INTO scratch_lane_write VALUES(?,?)`, "old", "affected"); err != nil {
		t.Fatalf("affected lane did not recover: %v", err)
	}
}

func TestPostgresLaneConflictRetriesWholeTransaction(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, stmt := range []string{
		`CREATE TABLE scratch_lane_retry (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION scratch_lane_retry_lock() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent, 782341)) THEN RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER scratch_lane_retry_lock BEFORE INSERT OR UPDATE ON scratch_lane_retry FOR EACH ROW EXECUTE FUNCTION scratch_lane_retry_lock();`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782341))`, "old"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- peer.withTx(func(w *txHandle) error {
			if _, err := w.Exec(`INSERT INTO scratch_lane_retry VALUES(?,?)`, "other", "marker"); err != nil {
				return err
			}
			_, err := w.Exec(`INSERT INTO scratch_lane_retry VALUES(?,?)`, "old", "affected")
			return err
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("transaction stopped before contention cleared: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("transaction did not recover: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retry never completed")
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM scratch_lane_retry`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("transaction retries left duplicate or missing effects: count=%d err=%v", count, err)
	}
}

func TestPostgresTaskAndWakeClaimsRetryLaneConflict(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, kind := range []string{"task", "wake"} {
		t.Run(kind, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			table, predicate := "tasks", `NEW.agent='lane'`
			if kind == "wake" {
				table = "wake_events"
				predicate = `NEW.agent='lane' AND NEW.status='leased'`
			}
			function := `CREATE FUNCTION scratch_claim_retry() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF ` + predicate + ` AND NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent,782342)) THEN RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001'; END IF; RETURN NEW; END $$;`
			if _, err := s.db.Exec(function); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`CREATE TRIGGER scratch_claim_retry BEFORE UPDATE ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION scratch_claim_retry()`); err != nil {
				t.Fatal(err)
			}
			tx, err := s.beginImmediate()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782342))`, "lane"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if kind == "task" {
					lease, err := peer.ClaimTask("lane", "task", "worker", "thread", time.Minute)
					if err == nil && (lease == nil || lease.Attempt != 1) {
						err = fmt.Errorf("wrong claim: %+v", lease)
					}
					done <- err
					return
				}
				wake, err := peer.ClaimWakeEventFor("lane", time.Minute)
				if err == nil && (wake == nil || wake.SourceID != "task" || wake.Attempts != 1) {
					err = fmt.Errorf("wrong wake: %+v", wake)
				}
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("claim returned before contention cleared: %v", err)
			case <-time.After(200 * time.Millisecond):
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
				t.Fatal("claim did not recover")
			}
		})
	}
}

func TestPostgresLeaseUpdatesRetryLaneConflict(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, kind := range []string{"renew", "release", "fail-wake"} {
		t.Run(kind, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			var taskLease *TaskLease
			var wake *WakeEvent
			var err error
			if kind == "fail-wake" {
				wake, err = s.ClaimWakeEventFor("lane", time.Minute)
			} else {
				taskLease, err = s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
			}
			if err != nil {
				t.Fatal(err)
			}
			table := "tasks"
			if kind == "fail-wake" {
				table = "wake_events"
			}
			function := `CREATE FUNCTION scratch_update_retry() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF NEW.agent='lane' AND NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent,782343)) THEN RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001'; END IF; RETURN NEW; END $$;`
			if _, err := s.db.Exec(function); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`CREATE TRIGGER scratch_update_retry BEFORE UPDATE ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION scratch_update_retry()`); err != nil {
				t.Fatal(err)
			}
			tx, err := s.beginImmediate()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782343))`, "lane"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				switch kind {
				case "renew":
					done <- peer.RenewTaskLease("lane", "task", taskLease.Token, time.Minute)
				case "release":
					done <- peer.ReleaseTaskLease("lane", "task", taskLease.Token, "retry")
				default:
					done <- peer.FailWakeEvent(wake.EventID, wake.LeaseToken, "retry")
				}
			}()
			select {
			case err := <-done:
				t.Fatalf("operation returned before contention cleared: %v", err)
			case <-time.After(200 * time.Millisecond):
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
				t.Fatal("operation did not recover")
			}
			if kind == "fail-wake" {
				var status string
				var attempts int
				if err := s.db.QueryRow(`SELECT status,attempts FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &attempts); err != nil || status != "pending" || attempts != 1 {
					t.Fatalf("wake result status=%q attempts=%d: %v", status, attempts, err)
				}
			} else {
				var status string
				var attempts int
				if err := s.db.QueryRow(`SELECT status,attempts FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&status, &attempts); err != nil || attempts != 1 || (kind == "renew" && status != "in-progress") || (kind == "release" && status != "pending") {
					t.Fatalf("task result status=%q attempts=%d: %v", status, attempts, err)
				}
			}
		})
	}
}

func TestPostgresRenewRetryDoesNotResurrectExpiredLease(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE FUNCTION scratch_renew_expiry() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent,782344)) THEN RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001'; END IF; RETURN NEW; END $$; CREATE TRIGGER scratch_renew_expiry BEFORE UPDATE ON tasks FOR EACH ROW EXECUTE FUNCTION scratch_renew_expiry()`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782344))`, "lane"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- peer.RenewTaskLease("lane", "task", lease.Token, time.Minute) }()
	deadline := lease.Expires.UTC().Truncate(time.Second)
	var result error
	finished := false
	for time.Now().UTC().Before(deadline) {
		select {
		case err := <-done:
			if time.Now().UTC().Before(deadline) || !errors.Is(err, ErrLeaseInvalid) {
				t.Fatalf("renewal ended before original expiry: %v", err)
			}
			result, finished = err, true
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if !finished {
		select {
		case result = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("renewal did not finish")
		}
	}
	if !errors.Is(result, ErrLeaseInvalid) {
		t.Fatalf("expired lease renewal = %v", result)
	}
	var expires string
	if err := s.db.QueryRow(`SELECT lease_expires FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&expires); err != nil || expires != lease.Expires.UTC().Format(time.RFC3339) {
		t.Fatalf("expired lease changed: %q %v", expires, err)
	}
}

func TestPostgresCompletionRetriesWithoutLosingLeaseFence(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, expire := range []bool{false, true} {
		t.Run(fmt.Sprintf("expire=%v", expire), func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "original"}); err != nil {
				t.Fatal(err)
			}
			ttl := time.Minute
			if expire {
				ttl = 2 * time.Second
			}
			lease, err := s.ClaimTask("lane", "task", "worker", "thread", ttl)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`CREATE FUNCTION scratch_completion_retry() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN IF NEW.status='done' AND NOT pg_try_advisory_xact_lock(hashtextextended(NEW.agent,782345)) THEN RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001'; END IF; RETURN NEW; END $$; CREATE TRIGGER scratch_completion_retry BEFORE UPDATE ON tasks FOR EACH ROW EXECUTE FUNCTION scratch_completion_retry()`); err != nil {
				t.Fatal(err)
			}
			tx, err := s.beginImmediate()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782345))`, "lane"); err != nil {
				t.Fatal(err)
			}
			receipt := Receipt{Kind: "ci", Value: "synthetic-fixture", Tier: "router-verified", VerifiedAt: s.clock().UTC().Format(time.RFC3339)}
			done := make(chan error, 1)
			go func() { done <- peer.completeTaskLeaseTx("lane", "task", lease.Token, receipt, false) }()
			select {
			case err := <-done:
				t.Fatalf("completion returned before contention cleared: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if expire {
				for time.Now().UTC().Before(lease.Expires.UTC().Truncate(time.Second)) {
					time.Sleep(20 * time.Millisecond)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if expire && !errors.Is(err, ErrLeaseInvalid) || !expire && err != nil {
					t.Fatalf("completion result: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("completion did not finish")
			}
			var status string
			if err := s.db.QueryRow(`SELECT status FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&status); err != nil {
				t.Fatal(err)
			}
			_, exists, err := s.GetState(receiptKey("lane", "task"))
			if err != nil || (expire && (status != "in-progress" || exists)) || (!expire && (status != "done" || !exists)) {
				t.Fatalf("status=%q receipt=%v err=%v", status, exists, err)
			}
		})
	}
}

// A disposable schema experiment, not the transfer implementation.
func TestPostgresFenceRepeatableReadRejectsStaleUpdate(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child"}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_rr_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_rr_guard VALUES (1,0);`,
		`CREATE TABLE fence_rr_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_rr_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_rr_guard WHERE id=1 FOR UPDATE; IF EXISTS (SELECT 1 FROM fence_rr_reservation WHERE agent=NEW.agent AND task_id IN (NEW.task_id,NEW.blocked_by)) THEN RAISE EXCEPTION 'reserved transferred identity'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_rr_check BEFORE INSERT OR UPDATE OF agent,task_id,blocked_by ON tasks FOR EACH ROW EXECUTE FUNCTION fence_rr_check();`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := peer.db.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	var generation int
	if err := writer.QueryRow(`SELECT generation FROM fence_rr_guard WHERE id=1`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	transfer, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transfer.Rollback() }()
	if _, err := transfer.Exec(`UPDATE fence_rr_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := transfer.Exec(`INSERT INTO fence_rr_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Commit(); err != nil {
		t.Fatal(err)
	}
	_, err = writer.Exec(`UPDATE tasks SET blocked_by='blocker' WHERE agent='old' AND task_id='child'`)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 40001") {
		t.Fatalf("stale repeatable-read update must abort with serialization failure, got %v", err)
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	child, err := s.GetTask("old", "child")
	if err != nil || child.BlockedBy != "" {
		t.Fatalf("stale update persisted: %+v %v", child, err)
	}
}

func TestPostgresFenceReadCommittedRejectsWaitingUpdate(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child"}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_rc_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_rc_guard VALUES (1,0);`,
		`CREATE TABLE fence_rc_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_rc_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_rc_guard WHERE id=1 FOR UPDATE; IF EXISTS (SELECT 1 FROM fence_rc_reservation WHERE agent=NEW.agent AND task_id IN (NEW.task_id,NEW.blocked_by)) THEN RAISE EXCEPTION 'reserved transferred identity'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_rc_check BEFORE INSERT OR UPDATE OF agent,task_id,blocked_by ON tasks FOR EACH ROW EXECUTE FUNCTION fence_rc_check();`,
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
	if _, err := tx.Exec(`UPDATE fence_rc_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO fence_rc_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := peer.db.Exec(`UPDATE tasks SET blocked_by='blocker' WHERE agent='old' AND task_id='child'`)
		finished <- err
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
			t.Fatal("stale update ignored committed reservation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not finish")
	}
	child, err := s.GetTask("old", "child")
	if err != nil || child.BlockedBy != "" {
		t.Fatalf("rejected update persisted: %+v %v", child, err)
	}
}

// SQLite proof of concept; these temporary triggers are not a migration.
func TestSQLiteFenceRejectsWaitingWriterAndReuse(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("SQLite experiment")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	for _, stmt := range []string{
		`CREATE TABLE fence_sqlite_reservation (agent TEXT NOT NULL, task_id TEXT NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE TRIGGER fence_sqlite_insert BEFORE INSERT ON tasks WHEN EXISTS (SELECT 1 FROM fence_sqlite_reservation r WHERE r.agent=NEW.agent AND (r.task_id=NEW.task_id OR r.task_id=NEW.blocked_by)) BEGIN SELECT RAISE(ABORT,'reserved transferred identity'); END;`,
		`CREATE TRIGGER fence_sqlite_update BEFORE UPDATE OF agent,task_id,blocked_by ON tasks WHEN EXISTS (SELECT 1 FROM fence_sqlite_reservation r WHERE r.agent=NEW.agent AND (r.task_id=NEW.task_id OR r.task_id=NEW.blocked_by)) BEGIN SELECT RAISE(ABORT,'reserved transferred identity'); END;`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO fence_sqlite_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	started, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		finished <- peer.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "blocker"})
	}()
	<-started
	select {
	case err := <-finished:
		t.Fatalf("writer did not wait for transfer: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err == nil || !strings.Contains(err.Error(), "reserved transferred identity") {
			t.Fatalf("unexpected writer outcome: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not resolve")
	}
	if err := peer.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "reused"}); err == nil {
		t.Fatal("reserved ID was reused")
	}
	if err := peer.AddTask(Task{Agent: "other", TaskID: "free", Subject: "unrelated"}); err != nil {
		t.Fatalf("unrelated writer failed: %v", err)
	}
}

func TestSQLiteFenceRejectsStaleSnapshotUpdate(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("SQLite experiment")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child"}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_sqlite_stale_reservation (agent TEXT NOT NULL, task_id TEXT NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE TRIGGER fence_sqlite_stale_update BEFORE UPDATE OF agent,task_id,blocked_by ON tasks WHEN EXISTS (SELECT 1 FROM fence_sqlite_stale_reservation r WHERE r.agent=NEW.agent AND (r.task_id=NEW.task_id OR r.task_id=NEW.blocked_by)) BEGIN SELECT RAISE(ABORT,'reserved transferred identity'); END;`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := peer.db.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	var prior string
	if err := writer.QueryRow(`SELECT blocked_by FROM tasks WHERE agent='old' AND task_id='child'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO fence_sqlite_stale_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`UPDATE tasks SET blocked_by='blocker' WHERE agent='old' AND task_id='child'`); err == nil {
		t.Fatal("stale writer changed dependency")
	} else {
		t.Logf("stale update rejected: %v", err)
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	child, err := s.GetTask("old", "child")
	if err != nil || child.BlockedBy != "" {
		t.Fatalf("rejected update persisted: %+v %v", child, err)
	}
}

// Scratch role experiment: a normal DML role cannot erase reservations, while
// a narrowly scoped definer trigger can enforce them. This is not production DDL.
func TestPostgresFenceRoleCannotEraseReservation(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE fence_role_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_role_guard VALUES (1,0);`,
		`CREATE TABLE fence_role_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`INSERT INTO fence_role_reservation VALUES ('old','blocker');`,
		`REVOKE ALL ON fence_role_guard,fence_role_reservation FROM PUBLIC,router_service;`,
		`CREATE FUNCTION fence_role_check() RETURNS trigger LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,router AS $$ BEGIN PERFORM generation FROM router.fence_role_guard WHERE id=1 FOR UPDATE; IF EXISTS (SELECT 1 FROM router.fence_role_reservation WHERE agent=NEW.agent AND task_id IN (NEW.task_id,NEW.blocked_by)) THEN RAISE EXCEPTION 'reserved transferred identity'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_role_check BEFORE INSERT ON tasks FOR EACH ROW EXECUTE FUNCTION fence_role_check();`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.db.Exec(`DELETE FROM router.fence_role_reservation WHERE agent='old'`); err == nil {
		t.Fatal("service role erased the reservation")
	}
	if err := peer.AddTask(Task{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "blocker"}); err == nil || !strings.Contains(err.Error(), "reserved transferred identity") {
		t.Fatalf("reserved dependency accepted or unrelated error: %v", err)
	}
	if err := peer.AddTask(Task{Agent: "other", TaskID: "free", Subject: "unrelated"}); err != nil {
		t.Fatalf("unrelated insert failed: %v", err)
	}
}

func TestPostgresCurrentBinaryRefusesFutureFenceSchema(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	future := postgresSchemaVersion + 1
	if _, err := s.db.Exec(`UPDATE router.schema_version SET version=?`, future); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenPostgres(pgTestDSN())
	if err == nil {
		_ = opened.Close()
		t.Fatal("current binary accepted a future schema")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("schema_version %d", future)) {
		t.Fatalf("unexpected refusal: %v", err)
	}
}

func TestPostgresFenceRejectsWakeLeaseWaitingAcrossReservation(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "blocker"}); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker' AND status='pending' LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_wake_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_wake_guard VALUES (1,0);`,
		`CREATE TABLE fence_wake_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_wake_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_wake_guard WHERE id=1 FOR UPDATE; IF NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased') AND EXISTS (SELECT 1 FROM fence_wake_reservation WHERE agent=NEW.agent AND task_id=NEW.source_id) THEN RAISE EXCEPTION 'reserved transferred wake'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_wake_check BEFORE INSERT OR UPDATE OF agent,source_kind,source_id,status,lease_token,lease_expires ON wake_events FOR EACH ROW EXECUTE FUNCTION fence_wake_check();`,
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
	if _, err := tx.Exec(`UPDATE fence_wake_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO fence_wake_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := peer.db.Exec(`UPDATE wake_events SET status='leased',lease_token='fixture',lease_expires='2099-01-01T00:00:00Z' WHERE event_id=$1`, eventID)
		finished <- err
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
			t.Fatalf("wake writer did not wait: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("wake writer never reached lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err == nil || !strings.Contains(err.Error(), "reserved transferred wake") {
			t.Fatalf("wake lease was not fenced: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wake writer did not resolve")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=$1`, eventID).Scan(&status, &token); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || token != "" {
		t.Fatalf("rejected wake lease changed event: %q %q", status, token)
	}
}

func TestPostgresRowGuardDeadlockNegativeControl(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "blocker"}); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker' AND status='pending' LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_wake_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_wake_guard VALUES (1,0);`,
		`CREATE TABLE fence_wake_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_wake_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_wake_guard WHERE id=1 FOR UPDATE; IF NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased') AND EXISTS (SELECT 1 FROM fence_wake_reservation WHERE agent=NEW.agent AND task_id=NEW.source_id) THEN RAISE EXCEPTION 'reserved transferred wake'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_wake_check BEFORE INSERT OR UPDATE OF agent,source_kind,source_id,status,lease_token,lease_expires ON wake_events FOR EACH ROW EXECUTE FUNCTION fence_wake_check();`,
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
	if _, err := tx.Exec(`UPDATE fence_wake_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO fence_wake_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := peer.db.Exec(`UPDATE wake_events SET status='leased',lease_token='fixture',lease_expires='2099-01-01T00:00:00Z' WHERE event_id=$1`, eventID)
		finished <- err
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
			t.Fatalf("wake writer did not wait: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("wake writer never reached lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var locked string
	lockErr := tx.QueryRow(`SELECT event_id FROM wake_events WHERE event_id=? FOR UPDATE`, eventID).Scan(&locked)
	if lockErr == nil {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	} else {
		_ = tx.Rollback()
	}
	var writerErr error
	select {
	case writerErr = <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic writer did not resolve")
	}
	deadlock := func(err error) bool {
		var pgerr *pgconn.PgError
		return errors.As(err, &pgerr) && pgerr.Code == "40P01"
	}
	if !deadlock(lockErr) && !deadlock(writerErr) {
		t.Fatalf("synthetic blocking row guard did not reproduce deadlock: lock=%v writer=%v", lockErr, writerErr)
	}
	t.Logf("synthetic negative control: lock=%v writer=%v", lockErr, writerErr)

}

func TestPostgresFenceWakeStatementGuardAvoidsDeadlock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "old", TaskID: "blocker", Subject: "blocker"}); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker' AND status='pending' LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE fence_wake_guard (id integer PRIMARY KEY, generation integer NOT NULL);`,
		`INSERT INTO fence_wake_guard VALUES (1,0);`,
		`CREATE TABLE fence_wake_reservation (agent text NOT NULL, task_id text NOT NULL, PRIMARY KEY(agent,task_id));`,
		`CREATE FUNCTION fence_wake_check() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_wake_guard WHERE id=1 FOR UPDATE; IF NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased') AND EXISTS (SELECT 1 FROM fence_wake_reservation WHERE agent=NEW.agent AND task_id=NEW.source_id) THEN RAISE EXCEPTION 'reserved transferred wake'; END IF; RETURN NEW; END $$;`,
		`CREATE TRIGGER fence_wake_check BEFORE INSERT OR UPDATE OF agent,source_kind,source_id,status,lease_token,lease_expires ON wake_events FOR EACH ROW EXECUTE FUNCTION fence_wake_check();`,
		`CREATE FUNCTION fence_wake_lock() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM generation FROM fence_wake_guard WHERE id=1 FOR UPDATE; RETURN NULL; END $$;`,
		`CREATE TRIGGER fence_wake_lock BEFORE INSERT OR UPDATE OF agent,source_kind,source_id,status,lease_token,lease_expires ON wake_events FOR EACH STATEMENT EXECUTE FUNCTION fence_wake_lock();`,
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
	if _, err := tx.Exec(`UPDATE fence_wake_guard SET generation=generation+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO fence_wake_reservation VALUES ('old','blocker')`); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := peer.db.Exec(`UPDATE wake_events SET status='leased',lease_token='fixture',lease_expires='2099-01-01T00:00:00Z' WHERE event_id=$1`, eventID)
		finished <- err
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
			t.Fatalf("wake writer did not wait: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("wake writer never reached lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var locked string
	if err := tx.QueryRow(`SELECT event_id FROM wake_events WHERE event_id=? FOR UPDATE`, eventID).Scan(&locked); err != nil {
		t.Fatalf("transfer could not lock wake while claimant waited: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err == nil || !strings.Contains(err.Error(), "reserved transferred wake") {
			t.Fatalf("wake lease was not fenced: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wake writer did not resolve")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=$1`, eventID).Scan(&status, &token); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || token != "" {
		t.Fatalf("rejected wake lease changed event: %q %q", status, token)
	}
}
