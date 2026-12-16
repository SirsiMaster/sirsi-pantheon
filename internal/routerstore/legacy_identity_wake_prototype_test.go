package routerstore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixtureSetWakeExpiry installs pre-existing legacy expiry bytes only in a
// disposable transaction. The production guard is restored before each API
// assertion, so malformed/offset behavior is tested against the real guard.
func fixtureSetWakeExpiry(t *testing.T, s *SQLiteStore, eventID, expiry string) {
	t.Helper()
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var restore string
	if tx.d.name == "postgres" {
		if _, err := tx.Exec(`ALTER TABLE wake_events DISABLE TRIGGER wakes_guard_active_task_update`); err != nil {
			t.Fatal(err)
		}
		restore = `ALTER TABLE wake_events ENABLE TRIGGER wakes_guard_active_task_update`
	} else {
		if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='wakes_guard_active_task_update'`).Scan(&restore); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`DROP TRIGGER wakes_guard_active_task_update`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`UPDATE wake_events SET lease_expires=? WHERE event_id=?`, expiry, eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(restore); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func identityWakeFixture(t *testing.T, s *SQLiteStore) string {
	t.Helper()
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	var old string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_kind='ledger_task' AND source_id='task'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct{ id, agent, op, reason string }{
		{"fwd", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`},
		{"rev", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task',?,?, '','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	return old
}
func TestPrototypeIdentityWakeSettlementAndIdempotency(t *testing.T) {
	s := openTestStore(t)
	old := identityWakeFixture(t, s)
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("identity wake %+v: %v", wake, err)
	}
	if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("duplicate wake: %v", err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var oldStatus, newStatus, ack string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, old).Scan(&oldStatus); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status,ack_ref FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&newStatus, &ack); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "pending" || newStatus != "acked" || ack != fmt.Sprintf("task-lease:lane:task:%s", lease.Token) {
		t.Fatalf("old=%s new=%s ack=%s", oldStatus, newStatus, ack)
	}
}
func TestPrototypeIdentityWakeRespectsActiveAmbiguousLease(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('rev','2026-01-01T00:00:00Z','task','lane',?,'','','','transferred',?)`, TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("active legacy lease ignored: %v", err)
	}
	if err := s.FailWakeEvent(old.EventID, old.LeaseToken, "delivery failed"); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old.EventID {
		t.Fatalf("replacement after settlement: %+v %v", wake, err)
	}
}
func TestPrototypeIdentityWakeRollbackAndMissingTask(t *testing.T) {
	s := openTestStore(t)
	old := identityWakeFixture(t, s)
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureReversedTaskWakeTx(tx, "lane", s.clock().UTC()); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_task_binding`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback binding %d %v", n, err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("wake %+v %v", wake, err)
	}
	if _, err := s.db.Exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	if err := s.AckWakeEvent(wake.EventID, wake.LeaseToken, "task-lease:lane:task:fake"); err == nil {
		t.Fatal("missing current task acknowledged wake")
	}
}
func TestPrototypeIdentityWakeMigration(t *testing.T) {
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "source.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	old := identityWakeFixture(t, src)
	wake, err := src.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("wake %+v %v", wake, err)
	}
	dst := openTestStore(t)
	// A destination may already know retired-address history even though the
	// wake, task, and identity binding being imported are genuinely absent.
	for _, a := range []struct{ id, agent, op, reason string }{
		{"fwd", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`},
		{"rev", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`},
	} {
		if _, err := dst.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task',?,?,'','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := MigrateStore(src, dst, MigrateOptions{}); err != nil || rep.Wrote["wake_task_binding"] != 1 || rep.Wrote["wake_events"] != 2 {
		t.Fatalf("fresh bound wake import: wrote=%v err=%v", rep.Wrote, err)
	}
	if rep, err := MigrateStore(src, dst, MigrateOptions{}); err != nil || rep.Wrote["wake_task_binding"] != 0 {
		t.Fatalf("repeated migration %+v %v", rep, err)
	}
	var n int
	if err := dst.db.QueryRow(`SELECT count(*) FROM wake_task_binding WHERE event_id=?`, wake.EventID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration binding %d %v", n, err)
	}
	lease, err := dst.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var status, ack string
	if err := dst.db.QueryRow(`SELECT status,ack_ref FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &ack); err != nil || status != "acked" || ack != fmt.Sprintf("task-lease:lane:task:%s", lease.Token) {
		t.Fatalf("migrated wake %s %s %v", status, ack, err)
	}
}

func TestPrototypeStaleIdentityBindingCannotSettleReplacement(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{{Agent: "lane", TaskID: "task", Subject: "replacement"}, {Agent: "other", TaskID: "moved", Subject: "prior identity"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	var event, prior string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_id='task'`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='other' AND task_id='moved'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?)`, event, prior); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, event).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("replacement settled stale event: %s %v", status, err)
	}
}
func TestPrototypeDirectCannotTerminallyFailActiveLegacyWake(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='terminal_failed',lease_token='',lease_expires='' WHERE event_id=?`, old.EventID); err == nil {
		t.Fatal("active legacy wake terminally failed by direct write")
	}
}

func TestPrototypeDirectCannotStripActiveLegacyWakeToken(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET lease_token='',lease_expires='' WHERE event_id=?`, old.EventID); err == nil {
		t.Fatal("active ambiguous wake token stripped")
	}
}
func TestPrototypePostgresServiceIdentityWake(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	old := identityWakeFixture(t, s)
	peer := taskEvidencePeer(t, s)
	peer.db.SetMaxOpenConns(1)
	if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = peer.db.Exec(`RESET ROLE`) }()
	wake, err := peer.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("service wake %+v %v", wake, err)
	}
	if _, err := peer.ClaimTask("lane", "task", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	var oldStatus, newStatus string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, old).Scan(&oldStatus); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&newStatus); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "pending" || newStatus != "acked" {
		t.Fatalf("old=%s new=%s", oldStatus, newStatus)
	}
}

func TestPrototypeIdentityWakeDoesNotStarveSecondTask(t *testing.T) {
	s := openTestStore(t)
	identityWakeFixture(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task2", Subject: "second"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct{ id, agent, op, reason string }{
		{"fwd2", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task2","to_agent":"other","to_task_id":"task2"}`},
		{"rev2", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task2","to_agent":"lane","to_task_id":"task2"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task2',?,?, '','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if a.SourceID == b.SourceID {
		t.Fatalf("second current task starved: %s %s", a.SourceID, b.SourceID)
	}
}

func TestPrototypePostgresV30UpgradeCreatesIdentityWake(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "restored"}); err != nil {
		t.Fatal(err)
	}
	var old string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_id='task'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct{ agent, op, reason string }{
		{"other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`},
		{"lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('2026-01-01T00:00:00Z','task',?,?,'','','','transferred',?)`, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE router.schema_version SET version=30 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE router.wake_task_binding; DROP TABLE router.wake_legacy_failure_scope`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(PostgresSchemaSQL); err != nil {
		t.Fatalf("v30 upgrade schema: %v", err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("upgraded wake %+v %v", wake, err)
	}
	if _, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	var oldStatus, newStatus string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, old).Scan(&oldStatus); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&newStatus); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "pending" || newStatus != "acked" {
		t.Fatalf("old=%s new=%s", oldStatus, newStatus)
	}
}

func TestPrototypeDirectCannotEditActiveLegacyWakeEvidence(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET reason='rewritten' WHERE event_id=?`, old.EventID); err == nil {
		t.Fatal("active ambiguous wake evidence changed")
	}
}

func TestPrototypeLegacyWakeExpiryOffsetAndMalformed(t *testing.T) {
	cases := []struct {
		name   string
		expiry func() string
		want   string
	}{
		{"expired-positive-offset", func() string {
			return time.Now().Add(-5 * time.Minute).In(time.FixedZone("plus14", 14*3600)).Format(time.RFC3339)
		}, "pending"},
		{"active-negative-offset", func() string {
			return time.Now().Add(20 * time.Minute).In(time.FixedZone("minus12", -12*3600)).Format(time.RFC3339)
		}, "leased"},
		{"malformed", func() string { return "000-malformed" }, "leased"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
				t.Fatal(err)
			}
			old, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			fixtureSetWakeExpiry(t, s, old.EventID, tc.expiry())
			_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
				t.Fatalf("claim: %v", err)
			}
			var status string
			if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, old.EventID).Scan(&status); err != nil || status != tc.want {
				t.Fatalf("status=%s want=%s err=%v", status, tc.want, err)
			}
		})
	}
}

// Simulates an old import/restore writer by suspending only the two guards
// that prevent address reuse, entirely inside a disposable test transaction.
func TestPrototypeActualTaskReplacementCannotAcknowledgeOldIdentityWake(t *testing.T) {
	s := openTestStore(t)
	old := identityWakeFixture(t, s)
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("bound wake %+v %v", wake, err)
	}
	var before string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM tasks WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	if tx.d.name == "postgres" {
		if _, err := tx.Exec(`ALTER TABLE tasks DISABLE TRIGGER tasks_retired_address_guard`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`ALTER TABLE wake_events DISABLE TRIGGER wakes_retired_address_guard`); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, name := range []string{"tasks_fence_retired_insert", "wakes_fence_retired_insert"} {
			var def string
			if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&def); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`DROP TRIGGER ` + name); err != nil {
				t.Fatal(err)
			}
			defer func(def string) { _ = def }(def)
			if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, "test-trigger:"+name, def); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES('lane','task','replacement','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if tx.d.name == "postgres" {
		if _, err := tx.Exec(`ALTER TABLE tasks ENABLE TRIGGER tasks_retired_address_guard`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`ALTER TABLE wake_events ENABLE TRIGGER wakes_retired_address_guard`); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, name := range []string{"tasks_fence_retired_insert", "wakes_fence_retired_insert"} {
			var def string
			if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, "test-trigger:"+name).Scan(&def); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(def); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`DELETE FROM state WHERE key=?`, "test-trigger:"+name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&after); err != nil || after == before {
		t.Fatalf("replacement identity %s %s %v", before, after, err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("task-lease:lane:task:%s", lease.Token)); err == nil {
		t.Fatal("replacement acknowledged previous task identity")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("old bound wake changed: %s %v", status, err)
	}
}

func TestPrototypeExpiredLegacyWakeCannotRewriteEvidence(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fixtureSetWakeExpiry(t, s, old.EventID, "2020-01-01T00:00:00Z")
	_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"reason", "attempts", "created", "ack_ref"} {
		value := "forged"
		if column == "attempts" {
			value = "42"
		}
		q := fmt.Sprintf(`UPDATE wake_events SET status='pending',lease_token='',lease_expires='',last_error='wake lease expired without a store acknowledgment',%s=? WHERE event_id=?`, column)
		if _, err := s.exec(q, value, old.EventID); err == nil {
			t.Fatalf("expired transition modified %s", column)
		}
	}
	if _, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("normal expiry: %v", err)
	}
	var status, reason string
	if err := s.db.QueryRow(`SELECT status,reason FROM wake_events WHERE event_id=?`, old.EventID).Scan(&status, &reason); err != nil || status != "pending" || reason != old.Reason {
		t.Fatalf("expiry changed evidence: %s %s %v", status, reason, err)
	}
}

func TestPrototypeResumeTakesSchemaFenceBeforeTaskLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s, ctx, req := taskResumeFixture(t)
	req = taskResumePin(t, s, ctx, req)
	upgrade, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upgrade.Rollback() }()
	if _, err := upgrade.Exec(`UPDATE router.schema_version SET version=version WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := s.ResumeTaskClaim(ctx, req); result <- err }()
	select {
	case err := <-result:
		t.Fatalf("resume did not wait for schema fence: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	bounded, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var id string
	if err := upgrade.QueryRowContext(bounded, `SELECT task_id FROM tasks WHERE agent=? AND task_id=? FOR UPDATE`, req.Agent, req.TaskID).Scan(&id); err != nil {
		t.Fatalf("resume held task while waiting for schema fence: %v", err)
	}
	if err := upgrade.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("resume after upgrade: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("resume stayed blocked")
	}
}

func TestPrototypeLegacyWakeFailureUsesInstantLeaseFence(t *testing.T) {
	cases := []struct {
		name   string
		expiry func() string
		active bool
	}{
		{"active-negative-offset", func() string {
			return time.Now().Add(20 * time.Minute).In(time.FixedZone("minus12", -12*3600)).Format(time.RFC3339)
		}, true},
		{"expired-positive-offset", func() string {
			return time.Now().Add(-5 * time.Minute).In(time.FixedZone("plus14", 14*3600)).Format(time.RFC3339)
		}, false},
		{"malformed", func() string { return "000-malformed" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
				t.Fatal(err)
			}
			w, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			fixtureSetWakeExpiry(t, s, w.EventID, tc.expiry())
			_, err = s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`)
			if err != nil {
				t.Fatal(err)
			}
			err = s.FailWakeEvent(w.EventID, w.LeaseToken, "delivery failure")
			if tc.active && err != nil {
				t.Fatalf("active offset refused: %v", err)
			}
			if !tc.active && !errors.Is(err, ErrLeaseInvalid) {
				t.Fatalf("invalid custody accepted: %v", err)
			}
		})
	}
}

func TestPrototypeIdentityWakeAckUsesInstantLeaseFence(t *testing.T) {
	cases := []struct {
		name   string
		expiry func() string
		active bool
	}{
		{"active-negative-offset", func() string {
			return time.Now().Add(20 * time.Minute).In(time.FixedZone("minus12", -12*3600)).Format(time.RFC3339)
		}, true},
		{"expired-positive-offset", func() string {
			return time.Now().Add(-5 * time.Minute).In(time.FixedZone("plus14", 14*3600)).Format(time.RFC3339)
		}, false},
		{"malformed", func() string { return "000-malformed" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			identityWakeFixture(t, s)
			lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var identity string
			if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES('ack-test',?)`, identity); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('ack-test','ack-test','lane','ledger_task','task','fixture','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			wake, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil || wake.EventID != "ack-test" {
				t.Fatalf("wake %+v %v", wake, err)
			}
			fixtureSetWakeExpiry(t, s, wake.EventID, tc.expiry())
			err = s.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("task-lease:lane:task:%s", lease.Token))
			if tc.active && err != nil {
				t.Fatalf("active offset refused: %v", err)
			}
			if !tc.active && !errors.Is(err, ErrLeaseInvalid) {
				t.Fatalf("invalid custody accepted: %v", err)
			}
		})
	}
}

func TestPrototypePostgresCompletionFakeClockDiagnosis(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, fake := range []bool{true, false} {
		name := "real-clock"
		if fake {
			name = "fixed-july-clock"
		}
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			if fake {
				s.now = func() time.Time { return time.Date(2026, 7, 2, 15, 4, 5, 0, time.UTC) }
			}
			if err := s.AddTask(Task{Agent: "clock", TaskID: "T", Subject: "clock test"}); err != nil {
				t.Fatal(err)
			}
			lease, err := s.ClaimNextTask("clock", "worker", "thread", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var expiry, dbNow string
			if err := s.db.QueryRow(`SELECT lease_expires,to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM tasks WHERE agent='clock' AND task_id='T'`).Scan(&expiry, &dbNow); err != nil {
				t.Fatal(err)
			}
			t.Logf("lease expiry=%s database clock=%s", expiry, dbNow)
			if fake && dbNow <= expiry {
				t.Skip("fixed-clock lease is not yet expired by database clock")
			}
			err = s.CompleteTaskLease("clock", "T", lease.Token, "pr:SirsiMaster/fixture#14")
			if fake && !errors.Is(err, ErrLeaseInvalid) {
				t.Fatalf("fixed clock expected invalid lease: %v", err)
			}
			if !fake && err != nil {
				t.Fatalf("real clock completion: %v", err)
			}
		})
	}
}

func TestPrototypePostgresHistoricalImportRoleBoundary(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	src, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "bound.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_ = identityWakeFixture(t, src)
	bound, err := src.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dst := openTestStore(t)
	dst.db.SetMaxOpenConns(1)
	for _, a := range []struct{ id, agent, op, reason string }{
		{"fwd", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`},
		{"rev", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`},
	} {
		if _, err := dst.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task',?,?,'','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{`ALTER TABLE router.tasks OWNER TO router_migrator`, `ALTER TABLE router.task_transfer_custody OWNER TO router_migrator`, `GRANT USAGE ON SCHEMA router TO router_migrator`, `GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA router TO router_migrator`, `SET ROLE router_migrator`} {
		if _, err := dst.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := MigrateStore(src, dst, MigrateOptions{})
	if err != nil || rep.Wrote["wake_task_binding"] != 1 {
		t.Fatalf("migrator bound import: %+v %v", rep, err)
	}
	rep, err = MigrateStore(src, dst, MigrateOptions{})
	if err != nil || rep.Wrote["wake_task_binding"] != 0 {
		t.Fatalf("reimport: %+v %v", rep, err)
	}
	var n int
	if err := dst.db.QueryRow(`SELECT count(*) FROM wake_task_binding WHERE event_id=?`, bound.EventID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("bound row %d %v", n, err)
	}
	if _, err := dst.db.Exec(`RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	// A definer-owned helper must not promote the caller's user-settable GUC.
	if _, err := dst.db.Exec(`CREATE FUNCTION router.import_probe() RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$ BEGIN INSERT INTO router.wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('forged-definer','forged-definer','lane','ledger_task','task','forged','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'); END $$; GRANT EXECUTE ON FUNCTION router.import_probe() TO router_service`); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = dst.db.Exec(`RESET ROLE`) }()
	if _, err := dst.db.Exec(`SELECT set_config('router.historical_wake_import','on',false)`); err != nil {
		t.Fatal(err)
	}
	_, err = dst.db.Exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('forged','forged','lane','ledger_task','task','forged','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	if err == nil {
		t.Fatal("service bypassed retired wake guard using import GUC")
	}
	if _, err := dst.db.Exec(`SELECT router.import_probe()`); err == nil {
		t.Fatal("definer context elevated service import GUC")
	}
}

func TestPrototypePostgresRealWakeTransferLaneContention(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "test"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('old',782341))`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := peer.db.Exec(`UPDATE wake_events SET status='leased',lease_token='other',lease_expires='2099-01-01T00:00:00Z' WHERE agent='old' AND source_id='task'`)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "SR001") {
			t.Fatalf("expected nonblocking lane contention: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wake writer blocked on transfer lane")
	}
	var event string
	if err := tx.QueryRow(`SELECT event_id FROM wake_events WHERE agent='old' AND source_id='task' FOR UPDATE`).Scan(&event); err != nil {
		t.Fatalf("transfer could not lock wake: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("transfer after contention: %+v %v", rep, err)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, event).Scan(&status, &token); err != nil || status != "superseded" || token != "" {
		t.Fatalf("wake state %s %s %v", status, token, err)
	}
}

func TestPrototypeTransferWakeExpiryOffsets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expiry string
		moved  bool
	}{
		{"expired-positive-offset", time.Now().Add(-time.Minute).In(time.FixedZone("east", 14*3600)).Format(time.RFC3339), true},
		{"active-negative-offset", time.Now().Add(time.Minute).In(time.FixedZone("west", -12*3600)).Format(time.RFC3339), false},
		{"malformed", "unknown-expiry", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.AddTask(Task{Agent: "old", TaskID: "task", Subject: "test"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='token',lease_expires=? WHERE agent='old' AND source_id='task'`, tc.expiry); err != nil {
				t.Fatal(err)
			}
			rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false)
			if err != nil {
				t.Fatal(err)
			}
			if (rep.Moved == 1) != tc.moved {
				t.Fatalf("move result %+v expiry %s", rep, tc.expiry)
			}
			var status, token string
			if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE agent='old' AND source_id='task'`).Scan(&status, &token); err != nil {
				t.Fatal(err)
			}
			if tc.moved && (status != "superseded" || token != "") {
				t.Fatalf("expired wake remained %s %s", status, token)
			}
			if !tc.moved && (status != "leased" || token != "token") {
				t.Fatalf("ambiguous/active wake changed %s %s", status, token)
			}
		})
	}
}

func TestPrototypeTransferHoldsDependencyWhenDatabaseClockSaysWakeLive(t *testing.T) {
	s := openTestStore(t)
	actual := time.Now().UTC().Truncate(time.Second)
	for _, task := range []Task{{Agent: "old", TaskID: "z-blocker", Subject: "blocker"}, {Agent: "old", TaskID: "a-child", Subject: "child", BlockedBy: "z-blocker"}} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='active',lease_expires=? WHERE agent='old' AND source_id='z-blocker'`, actual.Add(time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return actual.Add(2 * time.Hour) }
	s.databaseNow = func() time.Time { return actual }
	rep, err := s.TransferAliasTasks("old", "new", "fixture", "forward", false)
	if err != nil || rep.Moved != 0 {
		t.Fatalf("live wake component moved: %+v %v", rep, err)
	}
	for _, id := range []string{"a-child", "z-blocker"} {
		if _, err := s.GetTask("old", id); err != nil {
			t.Fatalf("%s missing from source: %v", id, err)
		}
	}
}

// A stale identity binding does not settle the older worker's custody.
func TestPrototypeStaleBoundActiveWakeBlocksRecoveryAndDeletion(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct{ id, agent, op, reason string }{
		{"fwd", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`},
		{"rev", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`},
	} {
		if _, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task',?,?,'','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?)`, old.EventID, "different-historical-identity"); err != nil {
		t.Fatal(err)
	}
	if s.dialect().name == "postgres" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	if got, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Errorf("stale-bound active wake permitted recovery: %+v %v", got, err)
	}
	if _, err := s.exec(`DELETE FROM wake_events WHERE event_id=?`, old.EventID); err == nil {
		t.Error("deleted ambiguous active custody")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, old.EventID).Scan(&status, &token); err != nil || status != "leased" || token != old.LeaseToken {
		t.Errorf("custody changed: %q %q %v", status, token, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE event_key LIKE 'identity-recovery:%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("recovery count=%d %v", n, err)
	}
}

func TestPrototypeUnboundActiveWakeDeletionProtected(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`); err != nil {
		t.Fatal(err)
	}
	if s.dialect().name == "postgres" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	if _, err := s.exec(`DELETE FROM wake_events WHERE event_id=?`, old.EventID); err == nil {
		t.Fatal("service deleted unbound active custody")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, old.EventID).Scan(&status, &token); err != nil || status != "leased" || token != old.LeaseToken {
		t.Fatalf("custody changed: %q %q %v", status, token, err)
	}
}

func TestPrototypeStaleBoundWakeWithoutRetiredAuditCannotBeRewrittenOrDeleted(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?)`, old.EventID, "different-historical-identity"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE wake_events SET reason='rewritten' WHERE event_id=?`, `DELETE FROM wake_events WHERE event_id=?`} {
		if _, err := s.exec(q, old.EventID); err == nil {
			t.Fatalf("stale custody accepted %s", q)
		}
	}
	var reason string
	if err := s.db.QueryRow(`SELECT reason FROM wake_events WHERE event_id=?`, old.EventID).Scan(&reason); err != nil || reason == "rewritten" {
		t.Fatalf("custody changed: %q %v", reason, err)
	}
}
