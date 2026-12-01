package routerstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestPrototypePostgresAckWaitsForConcurrentItemReassignment(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	id, err := s.Send("owner", "lane-a", "fixture", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimNext("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='superseded' WHERE source_kind='router_item' AND source_id=? AND status='pending'`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('prior','prior','lane-a','router_item',?,'fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	worker.db.SetMaxOpenConns(1)
	if _, err := worker.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = worker.db.Exec(`RESET ROLE`) }()
	locker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback() }()
	if _, err := locker.Exec(`UPDATE items SET to_agent='lane-b' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("router-lease:%s:%s", id, item.Token))
	}()
	var early bool
	var result error
	select {
	case result = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	if err := locker.Commit(); err != nil {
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
		t.Fatalf("ack ignored concurrent reassignment: early=%v err=%v", early, result)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='prior'`).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("wake changed %s %s %v", status, token, err)
	}
}

func TestPrototypePostgresItemReassignmentCannotCommitDuringWakeAck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	competitor := taskEvidencePeer(t, s)
	id, err := s.Send("owner", "lane-a", "fixture", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimNext("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='superseded' WHERE source_kind='router_item' AND source_id=? AND status='pending'`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('prior','prior','lane-a','router_item',?,'fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE FUNCTION router.probe_ack_pause() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.event_id='prior' AND NEW.status='acked' THEN PERFORM pg_advisory_xact_lock(981735); END IF; RETURN NEW; END $$`, `CREATE CONSTRAINT TRIGGER zz_probe_ack_pause AFTER UPDATE ON router.wake_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION router.probe_ack_pause()`} {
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
	if _, err := blocker.Exec(`SELECT pg_advisory_xact_lock(981735)`); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := worker.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ackDone := make(chan error, 1)
	go func() {
		ackDone <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("router-lease:%s:%s", id, item.Token))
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
		case err := <-ackDone:
			t.Fatalf("ack ended before barrier: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("ack never reached barrier")
		}
		time.Sleep(10 * time.Millisecond)
	}
	moveDone := make(chan error, 1)
	go func() {
		_, err := competitor.db.Exec(`UPDATE items SET to_agent='lane-b' WHERE id=$1`, id)
		moveDone <- err
	}()
	var early bool
	var moveErr error
	select {
	case moveErr = <-moveDone:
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
		case moveErr = <-moveDone:
		case <-time.After(5 * time.Second):
			t.Fatal("move did not finish")
		}
	}
	if early || moveErr != nil {
		t.Fatalf("reassignment crossed in-flight ack: early=%v err=%v", early, moveErr)
	}
	var lane, status string
	if err := s.db.QueryRow(`SELECT i.to_agent,w.status FROM items i JOIN wake_events w ON w.event_id='prior' WHERE i.id=$1`, id).Scan(&lane, &status); err != nil || lane != "lane-b" || status != "acked" {
		t.Fatalf("final lane=%s wake=%s err=%v", lane, status, err)
	}
}

func TestPrototypePostgresV30BridgeAckWaitsForItemReassignment(t *testing.T) {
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
	id, err := s.Send("owner", "lane-a", "fixture", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimNext("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	worker.db.SetMaxOpenConns(1)
	if _, err := worker.db.Exec(`SET ROLE router_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = worker.db.Exec(`RESET ROLE`) }()
	locker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback() }()
	if _, err := locker.Exec(`UPDATE items SET to_agent='lane-b' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("router-lease:%s:%s", id, item.Token))
	}()
	var early bool
	var result error
	select {
	case result = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	if err := locker.Commit(); err != nil {
		t.Fatal(err)
	}
	if !early {
		select {
		case result = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("v30 ack did not finish")
		}
	}
	if early || result == nil {
		t.Fatalf("v30 ack ignored concurrent reassignment: early=%v err=%v", early, result)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("v30 wake changed %s %s %v", status, token, err)
	}
}

func TestPrototypePostgresInvalidAckDoesNotFenceUnrelatedLaneWork(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	competitor := taskEvidencePeer(t, s)
	idA, err := s.Send("owner", "lane-a", "first", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("lane-a", time.Minute); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	idB, err := s.Send("owner", "lane-b", "second", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	itemB, err := s.ClaimNext("lane-b", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []*SQLiteStore{worker, competitor} {
		peer.db.SetMaxOpenConns(1)
		if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func(p *SQLiteStore) { _, _ = p.db.Exec(`RESET ROLE`) }(peer)
	}
	locker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback() }()
	var locked string
	if err := locker.QueryRow(`SELECT id FROM items WHERE id=$1 FOR UPDATE`, idB).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("router-lease:%s:%s", idB, itemB.Token))
	}()
	var early bool
	var ackErr error
	select {
	case ackErr = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	_, laneErr := competitor.db.Exec(`SELECT router.bump_task_transfer_lane('lane-a')`)
	if err := locker.Commit(); err != nil {
		t.Fatal(err)
	}
	if !early {
		select {
		case ackErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("invalid ack did not finish")
		}
	}
	if !early || !errors.Is(ackErr, ErrInvalidInput) || laneErr != nil {
		t.Fatalf("invalid ack fenced unrelated work: early=%v ack=%v lane=%v wakeSource=%s", early, ackErr, laneErr, idA)
	}
}

func TestPrototypePostgresInvalidLaneAckDoesNotFenceUnrelatedLaneWork(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s := openTestStore(t)
	worker := taskEvidencePeer(t, s)
	competitor := taskEvidencePeer(t, s)
	idA, err := s.Send("owner", "lane-a", "first", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("lane-a", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='superseded' WHERE source_kind='router_item' AND source_id=? AND status='pending'`, idA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('lane-wake','lane-wake','lane-a','lane','lane-a','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	wake, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	idB, err := s.Send("owner", "lane-b", "second", "review", "work")
	if err != nil {
		t.Fatal(err)
	}
	itemB, err := s.ClaimNext("lane-b", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []*SQLiteStore{worker, competitor} {
		peer.db.SetMaxOpenConns(1)
		if _, err := peer.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func(p *SQLiteStore) { _, _ = p.db.Exec(`RESET ROLE`) }(peer)
	}
	locker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback() }()
	var locked string
	if err := locker.QueryRow(`SELECT id FROM items WHERE id=$1 FOR UPDATE`, idB).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- worker.AckWakeEvent(wake.EventID, wake.LeaseToken, fmt.Sprintf("router-lease:%s:%s", idB, itemB.Token))
	}()
	var early bool
	var ackErr error
	select {
	case ackErr = <-done:
		early = true
	case <-time.After(500 * time.Millisecond):
	}
	_, laneErr := competitor.db.Exec(`SELECT router.bump_task_transfer_lane('lane-a')`)
	if err := locker.Commit(); err != nil {
		t.Fatal(err)
	}
	if !early {
		select {
		case ackErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("invalid ack did not finish")
		}
	}
	if !early || !errors.Is(ackErr, ErrInvalidInput) || laneErr != nil {
		t.Fatalf("invalid ack fenced unrelated work: early=%v ack=%v lane=%v wakeSource=%s", early, ackErr, laneErr, idA)
	}
}
