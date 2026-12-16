package routerstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrototypeSQLiteRealV31WakeUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v31.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > 31 {
			break
		}
		if _, err := db.Exec(m.sql); err != nil {
			t.Fatalf("v%d schema: %v", m.version, err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version=31`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES('lane','task','current','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	var old string
	if err := db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_id='task'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',?,'','','','transferred',?)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('rev','2026-01-01T00:00:00Z','task','lane',?,'','','','transferred',?)`, TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("upgrade v31: %v", err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 32 {
		t.Fatalf("version=%d %v", version, err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("new identity wake %+v %v", wake, err)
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

func TestPrototypePostgresActualV31WakeUpgrade(t *testing.T) {
	dsn := pgTestDSN()
	path := os.Getenv("TASK_V31_SCHEMA")
	if dsn == "" || path == "" {
		t.Skip("requires isolated PostgreSQL and saved v31 schema")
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
	if _, err := db.Exec(`INSERT INTO router.tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES('lane','task','current','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	var old string
	if err := db.QueryRow(`SELECT event_id FROM router.wake_events WHERE agent='lane' AND source_id='task'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO router.task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('fwd','2026-01-01T00:00:00Z','task','other',$1,'','','','transferred',$2)`, TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO router.task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('rev','2026-01-01T00:00:00Z','task','lane',$1,'','','','transferred',$2)`, TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenPostgres(dsn); err == nil {
		_ = s.Close()
		t.Fatal("v31 accepted before schema upgrade")
	} else if !strings.Contains(err.Error(), "schema_version 31") {
		t.Fatalf("v31 refusal: %v", err)
	}
	if _, err := db.Exec(PostgresSchemaSQL); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	s, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	version, err := s.LedgerSchemaVersion()
	if err != nil || version != 32 {
		t.Fatalf("version=%d %v", version, err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("new wake %+v %v", wake, err)
	}
	if _, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM router.wake_events WHERE event_id=$1`, old).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("legacy wake %q %v", status, err)
	}
}
