package routerstore

import (
	"fmt"
	"testing"
	"time"
)

func TestPrototypeWakeClaimTTLBoundedByDatabaseClock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{{"fast", time.Hour}, {"slow", -time.Hour}} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			s.realDatabaseClock = true
			s.now = func() time.Time { return time.Now().UTC().Add(tc.offset) }
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
				t.Fatal(err)
			}
			w, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			expires, err := time.Parse(time.RFC3339Nano, w.LeaseExpires)
			if err != nil {
				t.Fatal(err)
			}
			var dbNow time.Time
			if s.dialect().name == "postgres" {
				if err := s.db.QueryRow(`SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
					t.Fatal(err)
				}
			} else {
				dbNow = time.Now()
			}
			if !expires.After(dbNow) || expires.After(dbNow.Add(time.Minute+time.Second)) {
				t.Fatalf("lease deadline %s not within live DB TTL from %s", expires, dbNow)
			}
		})
	}
}

func TestPrototypeReassignedItemCannotAcknowledgePriorLaneWake(t *testing.T) {
	s := openTestStore(t)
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
	if _, err := s.exec(`UPDATE items SET to_agent='lane-b' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('prior','prior','lane-a','router_item',?,'fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	w, err := s.ClaimWakeEventFor("lane-a", time.Minute)
	if err != nil || w.EventID != "prior" {
		t.Fatalf("wake %+v %v", w, err)
	}
	if s.dialect().name == "postgres" {
		s.db.SetMaxOpenConns(1)
		if _, err := s.db.Exec(`SET ROLE router_service`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = s.db.Exec(`RESET ROLE`) }()
	}
	ref := fmt.Sprintf("router-lease:%s:%s", id, item.Token)
	if err := s.AckWakeEvent(w.EventID, w.LeaseToken, ref); err == nil {
		t.Fatal("reassigned item acknowledged previous lane wake")
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id='prior'`).Scan(&status, &token); err != nil || status != "leased" || token != w.LeaseToken {
		t.Fatalf("prior wake changed: %s %s %v", status, token, err)
	}
	if _, err := s.exec(`UPDATE items SET to_agent='lane-a' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.AckWakeEvent(w.EventID, w.LeaseToken, ref); err != nil {
		t.Fatalf("same-lane item should acknowledge: %v", err)
	}
}

func TestPrototypeWakeSettlementUsesDatabaseClockWhenAppFast(t *testing.T) {
	for _, action := range []string{"ack", "fail"} {
		t.Run(action, func(t *testing.T) {
			s := openTestStore(t)
			s.realDatabaseClock = true
			s.now = func() time.Time { return time.Now().UTC().Add(time.Hour) }
			if err := s.MarkRequirementAudit("lane", "audit://current"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES('audit','audit','lane','requirement_audit','lane','fixture','pending','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			w, err := s.ClaimWakeEventFor("lane", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if action == "ack" {
				err = s.AckWakeEvent(w.EventID, w.LeaseToken, "requirement-audit:lane")
			} else {
				err = s.FailWakeEvent(w.EventID, w.LeaseToken, "fixture")
			}
			if err != nil {
				t.Fatalf("%s with live DB deadline and fast app clock: %v", action, err)
			}
		})
	}
}
