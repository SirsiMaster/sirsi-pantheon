package routerstore

import (
	"fmt"
	"testing"
	"time"
)

func TestProbeExpiredTaskLeaseMustNotAcknowledgeWake(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE tasks SET lease_expires='2020-01-01T00:00:00Z' WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES('late-wake',?)`, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('late-wake','late-wake','lane','ledger_task','task','fixture','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	w, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || w.EventID != "late-wake" {
		t.Fatalf("wake %+v %v", w, err)
	}
	if s.dialect().name == "postgres" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	ref := fmt.Sprintf("task-lease:lane:task:%s", lease.Token)
	if err := s.AckWakeEvent(w.EventID, w.LeaseToken, ref); err == nil {
		t.Fatal("expired task lease acknowledged active wake")
	}
	if _, err := s.exec(`UPDATE wake_events SET status='acked',ack_ref=?,lease_token='',lease_expires='' WHERE event_id=?`, ref, w.EventID); err == nil {
		t.Fatal("direct stale task lease acknowledged active wake")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, w.EventID).Scan(&status, &token); err != nil || status != "leased" || token != w.LeaseToken {
		t.Fatalf("wake changed: %s %s %v", status, token, err)
	}
}

func TestProbePostgresSourceLeaseExpiresDuringWakeAck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "current"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := s.db.QueryRow(`SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES('late-ack',?)`, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('late-ack','late-ack','lane','ledger_task','task','fixture','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane", time.Minute)
	if err != nil || wake.EventID != "late-ack" {
		t.Fatalf("wake %+v %v", wake, err)
	}
	for _, q := range []string{`CREATE FUNCTION router.probe_ack_postwait() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.event_id='late-ack' AND NEW.status='acked' THEN PERFORM pg_sleep(3); END IF; RETURN NEW; END $$`, `CREATE TRIGGER zz_probe_ack_postwait AFTER UPDATE ON router.wake_events FOR EACH ROW EXECUTE FUNCTION router.probe_ack_postwait()`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("task-lease:lane:task:%s", lease.Token)); err == nil {
		t.Fatal("ack committed after source lease expired")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='late-ack'`).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("ack was not rolled back: %s %s %v", status, token, err)
	}
}
