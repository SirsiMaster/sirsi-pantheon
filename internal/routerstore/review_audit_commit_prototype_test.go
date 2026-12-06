package routerstore

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPrototypePostgresAuditMarkerHeldThroughWakeAck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	for _, version := range []int{30, 32} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			var s *SQLiteStore
			if version == 30 {
				path := os.Getenv("TASK_V30_SCHEMA")
				if path == "" {
					t.Skip("requires exact v30 schema")
				}
				schema, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("pgx", postgresDSN(pgTestDSN()))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				for _, q := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(schema)} {
					if _, err := db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
				s, err = OpenPostgres(pgTestDSN())
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
			} else {
				s = openTestStore(t)
			}
			worker := taskEvidencePeer(t, s)
			competitor := taskEvidencePeer(t, s)
			if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			wake, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{`CREATE FUNCTION router.probe_audit_pause() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.event_id='audit' AND NEW.status='acked' THEN PERFORM pg_advisory_xact_lock(981736); END IF; RETURN NEW; END $$`, `CREATE CONSTRAINT TRIGGER zz_probe_audit_pause AFTER UPDATE ON router.wake_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION router.probe_audit_pause()`} {
				if _, err := s.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			for _, peer := range []*SQLiteStore{worker, competitor} {
				peer.db.SetMaxOpenConns(1)
				if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
					t.Fatal(err)
				}
				defer func(p *SQLiteStore) { _, _ = p.db.Exec(`RESET ROLE`) }(peer)
			}
			blocker, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback() }()
			if _, err := blocker.Exec(`SELECT pg_advisory_xact_lock(981736)`); err != nil {
				t.Fatal(err)
			}
			var pid int
			if err := worker.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			ackDone := make(chan error, 1)
			go func() { ackDone <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, "requirement-audit:lane") }()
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
				case err := <-ackDone:
					t.Fatalf("ack ended before commit barrier: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("ack never reached barrier")
				}
				time.Sleep(10 * time.Millisecond)
			}
			clearDone := make(chan error, 1)
			go func() {
				_, err := competitor.db.Exec(`DELETE FROM state WHERE key=$1`, requirementAuditPrefix+"lane")
				clearDone <- err
			}()
			var early bool
			var clearErr error
			select {
			case clearErr = <-clearDone:
				early = true
			case <-time.After(500 * time.Millisecond):
			}
			if err := blocker.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-ackDone:
				if err != nil {
					t.Fatalf("ack: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("ack did not finish")
			}
			if !early {
				select {
				case clearErr = <-clearDone:
				case <-time.After(5 * time.Second):
					t.Fatal("clear did not finish")
				}
			}
			if early || clearErr != nil {
				t.Fatalf("marker clear crossed ack commit: early=%v err=%v", early, clearErr)
			}
		})
	}
}

func TestPrototypePostgresAuditClearBeforeSourceLockRefusesAck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	worker.db.SetMaxOpenConns(1)
	if _, err := worker.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = worker.db.Exec(`RESET ROLE`) }()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value='' WHERE key=$1`, requirementAuditPrefix+"lane"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, "requirement-audit:lane") }()
	var early bool
	var result error
	select {
	case result = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if !early {
		select {
		case result = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("ack did not finish")
		}
	}
	if early || result == nil {
		t.Fatalf("ack ignored in-flight clear: early=%v err=%v", early, result)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='audit'`).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("wake changed %s %s %v", status, token, err)
	}
}

func TestPrototypePostgresAuditWriterThenWakeDoesNotDeadlockAck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	worker.db.SetMaxOpenConns(1)
	if _, err := worker.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = worker.db.Exec(`RESET ROLE`) }()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=$1`, requirementAuditPrefix+"lane"); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := worker.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, "requirement-audit:lane") }()
	until := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := s.db.QueryRow(`SELECT COALESCE((SELECT wait_event_type='Lock' FROM pg_stat_activity WHERE pid=$1),false)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("ack ended before state wait: %v", err)
		default:
		}
		if time.Now().After(until) {
			t.Fatal("ack did not wait for state")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, writeErr := tx.Exec(`UPDATE wake_events SET updated=updated WHERE event_id='audit'`)
	if writeErr == nil || !strings.Contains(writeErr.Error(), "SR001") {
		t.Errorf("writer did not receive nonblocking lane contention: %v", writeErr)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ack failed after writer rollback: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ack deadlocked after writer rollback")
	}
}

func TestPrototypePostgresV30AuditWriterThenWakeDoesNotDeadlockAck(t *testing.T) {
	dsn, path := pgTestDSN(), os.Getenv("TASK_V30_SCHEMA")
	if dsn == "" || path == "" {
		t.Skip("requires disposable PostgreSQL and exact v30 schema")
	}
	schema, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", postgresDSN(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(schema)} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	worker := taskEvidencePeer(t, s)
	if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=$1`, requirementAuditPrefix+"lane"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, "requirement-audit:lane") }()
	select {
	case err := <-done:
		t.Fatalf("ack did not wait for state: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := tx.Exec(`UPDATE wake_events SET updated=updated WHERE event_id='audit'`); err != nil {
		t.Fatalf("v30 writer blocked by ACK: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ack after writer: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("v30 ack deadlocked")
	}
}

func TestPrototypeSQLiteAuditClearBeforeAckRefusesSettlement(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("requires isolated SQLite")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE state SET value='' WHERE key=?`, requirementAuditPrefix+"lane"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, "requirement-audit:lane") }()
	var early bool
	var result error
	select {
	case result = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if !early {
		select {
		case result = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("ack did not finish")
		}
	}
	if early || result == nil {
		t.Fatalf("ack ignored in-flight clear: early=%v err=%v", early, result)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='audit'`).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("wake changed %s %s %v", status, token, err)
	}
}
