package routerstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func seedActualV30Wake(t *testing.T, db *sql.DB, pg bool) string {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES('lane','task','current','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('2026-01-01T00:00:00Z','task','other','alias-transfer','','','','transferred','{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}')`,
		`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES('2026-01-01T00:00:01Z','task','lane','alias-transfer-reverse','','','','transferred','{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}')`,
		`INSERT INTO state(key,value) VALUES('task-receipt:lane/task','{"kind":"pr","value":"legacy","tier":"router-verified"}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed v30: %v", err)
		}
	}
	var id string
	if err := db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_id='task'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	query := `UPDATE wake_events SET status='leased',lease_token='v30-holder',lease_expires=? WHERE event_id=?`
	if pg {
		query = `UPDATE wake_events SET status='leased',lease_token='v30-holder',lease_expires=$1 WHERE event_id=$2`
	}
	if _, err := db.Exec(query, time.Now().UTC().Add(5*time.Minute).Format(time.RFC3339), id); err != nil {
		t.Fatal(err)
	}
	return id
}

func assertActualV30WakeUpgrade(t *testing.T, s *SQLiteStore, old string) {
	t.Helper()
	version, err := s.LedgerSchemaVersion()
	if err != nil || version != 32 {
		t.Fatalf("version=%d %v", version, err)
	}
	var id, generation, bound string
	var audits int
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&id); err != nil || id == "" {
		t.Fatalf("identity=%q %v", id, err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM task_transfer_legacy_audit WHERE task_id='task'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audits=%d %v", audits, err)
	}
	if err := s.db.QueryRow(`SELECT generation,bound_identity FROM receipt_check_generation WHERE key='task-receipt:lane/task'`).Scan(&generation, &bound); err != nil || generation == "" || bound != "" {
		t.Fatalf("legacy receipt generation=%q binding=%q err=%v", generation, bound, err)
	}
	if w, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("live v30 custody not held: %+v %v", w, err)
	}
	if _, err := s.exec(`DELETE FROM wake_events WHERE event_id=?`, old); err == nil {
		t.Fatal("v30 active custody deleted after upgrade")
	}
	if err := s.FailWakeEvent(old, "v30-holder", "delivery failed"); err != nil {
		t.Fatalf("fenced v30 failure: %v", err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID == old {
		t.Fatalf("current recovery %+v %v", wake, err)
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

func TestPrototypeSQLiteActualV30ToV32WakeUpgrade(t *testing.T) {
	source := os.Getenv("TASK_V30_STORE")
	if source == "" {
		t.Skip("requires exact v30 store.go fixture")
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("(?s)\\{\\s*(\\d+)\\s*,\\s*`(.*?)`\\s*\\}")
	original := map[int]string{}
	for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
		v, _ := strconv.Atoi(m[1])
		if v <= 30 {
			original[v] = m[2]
		}
	}
	path := filepath.Join(t.TempDir(), "actual-v30.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	applied := 0
	for _, m := range migrations {
		if m.version > 30 {
			break
		}
		if original[m.version] != m.sql {
			t.Fatalf("v%d differs from exact v30 source", m.version)
		}
		if _, err := db.Exec(original[m.version]); err != nil {
			t.Fatalf("v%d schema: %v", m.version, err)
		}
		applied++
	}
	if applied != len(original) || applied == 0 {
		t.Fatalf("v30 migration set mismatch: applied=%d original=%d", applied, len(original))
	}
	if _, err := db.Exec(`PRAGMA user_version=30`); err != nil {
		t.Fatal(err)
	}
	old := seedActualV30Wake(t, db, false)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertActualV30WakeUpgrade(t, s, old)
}

func TestPrototypePostgresActualV30ToV32WakeUpgrade(t *testing.T) {
	dsn, path := pgTestDSN(), os.Getenv("TASK_V30_SCHEMA")
	if dsn == "" || path == "" {
		t.Skip("requires isolated PostgreSQL and exact v30 schema")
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
	db.SetMaxOpenConns(1)
	for _, q := range []string{PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, string(schema), `SET search_path=router`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var version int
	if err := db.QueryRow(`SELECT version FROM router.schema_version`).Scan(&version); err != nil || version != 30 {
		t.Fatalf("not v30: %d %v", version, err)
	}
	old := seedActualV30Wake(t, db, true)
	bridge, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("v30 bridge open: %v", err)
	}
	defer bridge.Close()
	if _, err := bridge.TransferAliasTasks("lane", "other", "fixture", "forward", false); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("requires schema %d", postgresSchemaVersion)) {
		t.Fatalf("v30 transfer should fail closed: %v", err)
	}
	if _, err := db.Exec(PostgresSchemaSQL); err != nil {
		t.Fatalf("v30 to v32 upgrade: %v", err)
	}
	assertActualV30WakeUpgrade(t, bridge, old)
}

// A disposable quiescent checkpoint: no other connection remains open while
// the snapshot is taken, upgraded, or checked. It is not a live rollout gate.
func TestPrototypeSQLiteQuiescentV30SnapshotCutover(t *testing.T) {
	dir := os.Getenv("PROBE_SQLITE_DIR")
	if dir == "" {
		t.Skip("requires disposable snapshot directory")
	}
	srcPath := filepath.Join(dir, "cutover-v30.db")
	backupPath := filepath.Join(dir, "rollback-v30.db")
	db, err := sql.Open("sqlite", srcPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > 30 {
			break
		}
		if _, err := db.Exec(m.sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{`PRAGMA user_version=30`, `INSERT INTO tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES('lane','task','quiescent checkpoint','pending','self','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, `INSERT INTO state(key,value) VALUES('checkpoint','before')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`VACUUM INTO ?`, backupPath); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if version, err := s.LedgerSchemaVersion(); err != nil || version != 32 {
		t.Fatalf("upgrade version=%d %v", version, err)
	}
	if err := s.SetState("post-v32-only", "after"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
