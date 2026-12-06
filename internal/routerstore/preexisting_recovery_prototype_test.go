package routerstore

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPrototypePreexistingRecoveryMustWaitForStaleActiveCustody(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct{ id, agent, op, reason string }{{"fwd", "other", TaskTransferOp, `{"from_agent":"lane","from_task_id":"task","to_agent":"other","to_task_id":"task"}`}, {"rev", "lane", TaskTransferReverseOp, `{"from_agent":"other","from_task_id":"task","to_agent":"lane","to_task_id":"task"}`}} {
		if _, err := s.exec(`INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,'2026-01-01T00:00:00Z','task',?,?,'','','','transferred',?)`, a.id, a.agent, a.op, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?),(?,?)`, old.EventID, "stale", "existing-recovery", identity); err != nil {
		t.Fatal(err)
	}
	now := s.clock().UTC().Format(time.RFC3339)
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES(?,?,'lane','ledger_task','task','current task identity recovery','pending',?,?)`, "existing-recovery", fmt.Sprintf("identity-recovery:%s:0", identity), now, now); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimWakeEventFor("lane", time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("claimed existing recovery during ambiguous custody: %+v %v", got, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id='existing-recovery'`).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("recovery state=%q %v", status, err)
	}
	if err := s.FailWakeEvent(old.EventID, old.LeaseToken, "delivery failed"); err != nil {
		t.Fatalf("settle old custody: %v", err)
	}
	got, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || got.EventID != "existing-recovery" {
		t.Fatalf("recovery after settlement: %+v %v", got, err)
	}

}

func TestPrototypePostgresConcurrentBoundWakeClaimsDoNotOverlap(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	competitor := taskEvidencePeer(t, s)
	worker.db.SetMaxOpenConns(1)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='superseded' WHERE agent='lane' AND source_id='task'`); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a-recovery", "b-recovery"} {
		if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?)`, id, identity); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES(?,?,'lane','ledger_task','task','recovery','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{`CREATE FUNCTION router.probe_wake_pause() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.event_id='a-recovery' THEN PERFORM pg_advisory_xact_lock(981734); END IF; RETURN NEW; END $$`, `CREATE TRIGGER aa_probe_wake_pause BEFORE UPDATE ON router.wake_events FOR EACH ROW EXECUTE FUNCTION router.probe_wake_pause()`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	competitor.db.SetMaxOpenConns(1)
	for _, peer := range []*SQLiteStore{worker, competitor} {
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
	if _, err := blocker.Exec(`SELECT pg_advisory_xact_lock(981734)`); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := worker.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := worker.ClaimWakeEventFor("lane", time.Minute); done <- err }()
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
		case err := <-done:
			t.Fatalf("claim ended before barrier: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("claim never reached barrier")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, peerErr := competitor.db.Exec(`UPDATE wake_events SET status='leased',lease_token='peer',lease_expires='2099-01-01T00:00:00Z' WHERE event_id='b-recovery'`)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("primary claim: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not finish")
	}
	if peerErr == nil || !strings.Contains(peerErr.Error(), "SR001") {
		t.Errorf("competing wake did not encounter lane contention: %v", peerErr)
	}
	var active int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='lane' AND source_id='task' AND status='leased'`).Scan(&active); err != nil || active != 1 {
		t.Fatalf("active count=%d %v, competitor=%v", active, err, peerErr)
	}
}
