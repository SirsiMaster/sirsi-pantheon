package routerstore

import (
	"errors"
	"testing"
	"time"
)

func TestPrototypeMatchingBoundActiveWakeResistsDirectMutation(t *testing.T) {
	for _, tc := range []struct{ name, query string }{
		{"delete", `DELETE FROM wake_events WHERE event_id=?`},
		{"retarget-agent", `UPDATE wake_events SET agent='other' WHERE event_id=?`},
		{"retarget-source", `UPDATE wake_events SET source_id='other' WHERE event_id=?`},
		{"clear-lease", `UPDATE wake_events SET status='pending',lease_token='',lease_expires='' WHERE event_id=?`},
		{"alter-evidence", `UPDATE wake_events SET reason='rewritten' WHERE event_id=?`},
		{"alter-timestamp", `UPDATE wake_events SET updated='2000-01-01T00:00:00Z' WHERE event_id=?`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			_ = identityWakeFixture(t, s)
			w, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var n int
			if err := s.db.QueryRow(`SELECT count(*) FROM wake_task_binding b JOIN tasks t ON t.row_identity=b.row_identity WHERE b.event_id=? AND t.agent='lane' AND t.task_id='task'`, w.EventID).Scan(&n); err != nil || n != 1 {
				t.Fatalf("matching binding=%d %v", n, err)
			}
			if s.dialect().name == "postgres" {
				s.db.SetMaxOpenConns(1)
				if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
					t.Fatal(err)
				}
				defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
			}
			if _, err := s.exec(tc.query, w.EventID); err == nil {
				t.Errorf("direct mutation succeeded: %s", tc.name)
			}
			var status, token, agent, source, reason string
			if err := s.db.QueryRow(`SELECT status,lease_token,agent,source_id,reason FROM wake_events WHERE event_id=?`, w.EventID).Scan(&status, &token, &agent, &source, &reason); err != nil || status != "leased" || token != w.LeaseToken || agent != "lane" || source != "task" || reason != "current task identity recovery" {
				t.Errorf("custody changed: %q %q %q %q %q %v", status, token, agent, source, reason, err)
			}
		})
	}
}

func TestPrototypeAnyActiveWakeResistsDirectCustodyMutation(t *testing.T) {
	for _, kind := range []string{"ledger_task", "router_item", "lane", "requirement", "requirement_audit"} {
		t.Run(kind, func(t *testing.T) {
			s := openTestStore(t)
			if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('event','event','lane',?,'lane','fixture','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, kind); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='token',lease_expires=? WHERE event_id='event'`, time.Now().UTC().Add(time.Minute).Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
			if s.dialect().name == "postgres" {
				s.db.SetMaxOpenConns(1)
				if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
					t.Fatal(err)
				}
				defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
			}
			for _, q := range []string{`DELETE FROM wake_events WHERE event_id='event'`, `UPDATE wake_events SET source_id='other' WHERE event_id='event'`, `UPDATE wake_events SET status='pending',lease_token='',lease_expires='' WHERE event_id='event'`} {
				if _, err := s.exec(q); err == nil {
					t.Errorf("%s accepted: %s", kind, q)
				}
			}
			var status, token string
			if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='event'`).Scan(&status, &token); err != nil || status != "leased" || token != "token" {
				t.Fatalf("custody=%s %s %v", status, token, err)
			}
		})
	}
}

func TestPrototypeScopedExplicitWakeAcknowledgment(t *testing.T) {
	s := openTestStore(t)
	if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit-wake','audit-wake','lane','requirement_audit','lane','fixture','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	w, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || w.EventID != "audit-wake" {
		t.Fatalf("claim %+v %v", w, err)
	}
	if s.dialect().name == "postgres" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	if err := s.AckWakeEvent(w.EventID, w.LeaseToken, "requirement-audit:lane"); err != nil {
		t.Fatalf("validated ack: %v", err)
	}
	var status string
	var scopes int
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id='audit-wake'`).Scan(&status); err != nil || status != "acked" {
		t.Fatalf("ack status=%s %v", status, err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_legacy_failure_scope`).Scan(&scopes); err != nil || scopes != 0 {
		t.Fatalf("remaining scope=%d %v", scopes, err)
	}
}

func TestPrototypePostgresWakeClaimSamplesDeadlineAfterRowLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	worker.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	blocker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	var id string
	if err := blocker.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_id='task' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := worker.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	type result struct {
		w   *WakeEvent
		err error
	}
	done := make(chan result, 1)
	go func() { w, err := worker.ClaimWakeEventFor("lane", 2*time.Second); done <- result{w, err} }()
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
		case r := <-done:
			t.Fatalf("claim ended before row wait: %+v %v", r.w, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("claim did not wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(3 * time.Second)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.w == nil {
			t.Fatalf("claim %+v %v", r.w, r.err)
		}
		expiry, err := time.Parse(time.RFC3339Nano, r.w.LeaseExpires)
		if err != nil {
			t.Fatal(err)
		}
		var dbNow time.Time
		if err := s.db.QueryRow(`SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
			t.Fatal(err)
		}
		if !expiry.After(dbNow) {
			t.Fatalf("claim returned expired deadline %s at database time %s", expiry, dbNow)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not finish")
	}
}

func TestPrototypePostgresWakeClaimRollsBackIfDeadlineExpiresBeforeCommit(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE FUNCTION router.probe_claim_postwait() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.status='leased' AND OLD.status='pending' THEN PERFORM pg_sleep(3); END IF; RETURN NEW; END $$`,
		`CREATE TRIGGER zz_probe_claim_postwait AFTER UPDATE ON router.wake_events FOR EACH ROW EXECUTE FUNCTION router.probe_claim_postwait()`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.ClaimWakeEventFor("lane", 2*time.Second)
	if !errors.Is(err, ErrLeaseInvalid) || w != nil {
		t.Fatalf("expired precommit claim %+v %v", w, err)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE agent='lane' AND source_id='task'`).Scan(&status, &token); err != nil || status != "pending" || token != "" {
		t.Fatalf("expired claim committed %s %s %v", status, token, err)
	}
}

// The service role is trusted to use its writable scope only after validating
// the real lease. This negative authority control demonstrates the boundary.
func TestPrototypeTrustedServiceCanForgeWakeSettlementScope(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	_ = identityWakeFixture(t, s)
	w, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s.db.SetMaxOpenConns(1)
	if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	if _, err := s.exec(`UPDATE wake_events SET status='pending',lease_token='',lease_expires='' WHERE event_id=?`, w.EventID); err == nil {
		t.Fatal("unscoped ordinary DML escaped guard")
	}
	tx, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO wake_legacy_failure_scope(event_id,lease_token) VALUES(?,?)`, w.EventID, w.LeaseToken); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE wake_events SET status='pending',lease_token='',lease_expires='',last_error='forged scope' WHERE event_id=?`, w.EventID); err != nil {
		t.Fatalf("scope did not demonstrate trusted-role capability: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, w.EventID).Scan(&status, &token); err != nil || status != "leased" || token != w.LeaseToken {
		t.Fatalf("rollback changed custody: %s %s %v", status, token, err)
	}
}

func TestPrototypeSQLiteWakeClaimSamplesDeadlineAfterWriterLock(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("requires isolated SQLite")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	blocker, err := s.beginImmediate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	// database/sql starts a deferred SQLite transaction; take the write lock.
	if _, err := blocker.Exec(`UPDATE wake_events SET updated=updated WHERE agent='lane' AND source_id='task'`); err != nil {
		t.Fatal(err)
	}

	type result struct {
		w   *WakeEvent
		err error
	}
	done := make(chan result, 1)
	go func() { w, err := peer.ClaimWakeEventFor("lane", 2*time.Second); done <- result{w, err} }()
	select {
	case r := <-done:
		t.Fatalf("claim ended before writer released: %+v %v", r.w, r.err)
	case <-time.After(3 * time.Second):
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.w == nil {
			t.Fatalf("claim %+v %v", r.w, r.err)
		}
		expiry, err := time.Parse(time.RFC3339Nano, r.w.LeaseExpires)
		if err != nil {
			t.Fatal(err)
		}
		if !expiry.After(time.Now()) {
			t.Fatalf("claim returned expired deadline %s", expiry)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not finish")
	}
}
