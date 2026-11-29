package routerstore

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReceiptJSONUnicodeValidation(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"invalid utf8 name", "{\"" + string([]byte{0xff}) + "\":1}", false},
		{"invalid utf8 nested value", "{\"future\":[\"" + string([]byte{0xff}) + "\"]}", false},
		{"high surrogate name", `{"\ud800":1}`, false},
		{"low surrogate value", `{"future":{"value":"\udc00"}}`, false},
		{"separated surrogates", `{"future":"\ud800x\udc00"}`, false},
		{"surrogate pair", `{"future":"\ud83d\ude00"}`, true},
		{"escaped slash and literal escape", `{"future":"\\ud800\/"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateReceiptJSON(tc.value)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}

func TestSQLiteReceiptRecheckRefreshAndLegacyUnbound(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "recheck.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	useVerifier(t, fakeVerifier{prOK: nil})
	if err := s.CompleteTaskLease("lane", "fresh", claimed(t, s, "lane", "fresh"), prOK); err != nil {
		t.Fatal(err)
	}
	before, err := s.observeBoundReceipt("lane", "fresh")
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.RecheckTaskReceipts(0)
	if err != nil || len(report) != 1 || report[0].Error != "" || report[0].Reopened {
		t.Fatalf("refresh report=%+v err=%v", report, err)
	}
	after, err := s.observeBoundReceipt("lane", "fresh")
	if err != nil || before.generation == after.generation || before.rowIdentity != after.rowIdentity {
		t.Fatalf("refresh did not retain task binding: before=%+v after=%+v err=%v", before, after, err)
	}
	if _, err := s.exec(`UPDATE state SET value=value WHERE key=?`, after.key); err != nil {
		t.Fatal(err)
	}
	calls := 0
	useVerifier(t, callbackReceiptVerifier(func(_, _ string) error { calls++; return ErrReceiptInvalid }))
	report, err = s.RecheckTaskReceipts(0)
	if err != nil || len(report) != 1 || report[0].Reopened || !strings.Contains(report[0].Error, "unverifiable") || calls != 0 {
		t.Fatalf("unbound recheck report=%+v calls=%d err=%v", report, calls, err)
	}
	task, err := s.GetTask("lane", "fresh")
	if err != nil || task.Status != "done" {
		t.Fatalf("unbound task changed: %+v %v", task, err)
	}
}

func TestTaskLeaseMutationsRejectExpiryDuringLockWait(t *testing.T) {
	for _, action := range []string{"complete", "renew", "release"} {
		t.Run(action, func(t *testing.T) {
			s := openTestStore(t)
			peer := taskEvidencePeer(t, s)
			if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
				t.Fatal(err)
			}
			lease, err := s.ClaimTask("lane", "task", "worker", "thread", 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if s.dialect().name == "postgres" {
				var id string
				if err := tx.QueryRow(`SELECT task_id FROM tasks WHERE agent='lane' AND task_id='task' FOR UPDATE`).Scan(&id); err != nil {
					t.Fatal(err)
				}
			} else if _, err := tx.Exec(`UPDATE tasks SET subject=subject WHERE agent='lane' AND task_id='task'`); err != nil {
				t.Fatal(err)
			}
			receipt := Receipt{Kind: "pr", Value: "SirsiMaster/fixture#1", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
			result := make(chan error, 1)
			go func() {
				switch action {
				case "complete":
					result <- peer.completeTaskLeaseTx("lane", "task", lease.Token, receipt, false)
				case "renew":
					result <- peer.RenewTaskLease("lane", "task", lease.Token, time.Minute)
				case "release":
					result <- peer.ReleaseTaskLease("lane", "task", lease.Token, "fixture")
				}
			}()
			select {
			case err := <-result:
				t.Fatalf("%s returned before lock release: %v", action, err)
			case <-time.After(100 * time.Millisecond):
			}
			if delay := time.Until(lease.Expires.Add(time.Second)); delay > 0 {
				time.Sleep(delay)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				if !errors.Is(err, ErrLeaseInvalid) {
					t.Fatalf("expired %s accepted: %v", action, err)
				}
			case <-time.After(8 * time.Second):
				t.Fatalf("%s did not finish", action)
			}
			task, err := s.GetTask("lane", "task")
			if err != nil || task.Status != "in-progress" || task.ResultRef != "" {
				t.Fatalf("expired %s changed task: %+v %v", action, task, err)
			}
			if _, ok, err := s.GetState(receiptKey("lane", "task")); err != nil || ok {
				t.Fatalf("expired %s created receipt: exists=%v err=%v", action, ok, err)
			}
		})
	}
}

func TestTaskRenewalRejectsNewDeadlineAlreadyExpired(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	calls := 0
	s.now = func() time.Time {
		calls++
		return base.Add(time.Duration(calls-1) * 3 * time.Second)
	}
	if err := s.RenewTaskLease("lane", "task", lease.Token, 2*time.Second); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("expired renewed deadline accepted: %v", err)
	}
	var expires string
	if err := s.db.QueryRow(`SELECT lease_expires FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&expires); err != nil || expires != lease.Expires.Format(time.RFC3339) {
		t.Fatalf("failed renewal changed expiry: %q %v", expires, err)
	}
}

func TestTaskClaimDeadlineStartsAfterRowWait(t *testing.T) {
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect().name == "postgres" {
		var id string
		if err := tx.QueryRow(`SELECT task_id FROM tasks WHERE agent='lane' AND task_id='task' FOR UPDATE`).Scan(&id); err != nil {
			t.Fatal(err)
		}
	} else if _, err := tx.Exec(`UPDATE tasks SET subject=subject WHERE agent='lane' AND task_id='task'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		lease *TaskLease
		err   error
	}
	finished := make(chan result, 1)
	go func() {
		lease, err := peer.ClaimTask("lane", "task", "worker", "thread", 2*time.Second)
		finished <- result{lease, err}
	}()
	select {
	case got := <-finished:
		t.Fatalf("claim returned before lock release: %+v", got)
	case <-time.After(3 * time.Second):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.err != nil || got.lease == nil || !got.lease.Expires.After(time.Now().UTC()) {
			t.Fatalf("claim produced expired lease after wait: %+v", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("claim did not finish")
	}
}

func TestTaskReclaimDoesNotExpireLeaseFromFastApplicationClock(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "task", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rows, err := s.reclaimExpiredTaskLeasesAt(dry, time.Now().UTC().Add(2*time.Minute))
		if err != nil || len(rows) != 0 {
			t.Fatalf("dry=%v reclaimed live lease: %+v %v", dry, rows, err)
		}
	}
	var token string
	if err := s.db.QueryRow(`SELECT lease_token FROM tasks WHERE agent='lane' AND task_id='task'`).Scan(&token); err != nil || token != lease.Token {
		t.Fatalf("live lease lost: %q %v", token, err)
	}
}

func TestTaskClaimRespectsIndependentDatabaseClock(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"live", "new"} {
		if err := s.AddTask(Task{Agent: "lane", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	live, err := s.ClaimTask("lane", "live", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().UTC().Add(10 * time.Minute) }
	s.databaseNow = func() time.Time { return time.Now().UTC() }
	before := time.Now().UTC()
	fresh, err := s.ClaimTask("lane", "new", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Expires.Before(before.Add(58*time.Second)) || fresh.Expires.After(time.Now().UTC().Add(62*time.Second)) {
		t.Fatalf("claim deadline followed the fast application clock: %v", fresh.Expires)
	}
	var token string
	if err := s.db.QueryRow(`SELECT lease_token FROM tasks WHERE agent='lane' AND task_id='live'`).Scan(&token); err != nil || token != live.Token {
		t.Fatalf("claim-time reclaim disturbed live lease: %q %v", token, err)
	}
}

func TestPostgresTaskClaimRollsBackIfWakeWaitConsumesLease(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	s := openTestStore(t)
	peer := taskEvidencePeer(t, s)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var eventID string
	if err := tx.QueryRow(`SELECT event_id FROM wake_events WHERE agent='lane' AND source_kind='ledger_task' AND source_id='task' FOR UPDATE`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		lease *TaskLease
		err   error
	}
	finished := make(chan result, 1)
	go func() {
		lease, err := peer.ClaimTask("lane", "task", "worker", "thread", 2*time.Second)
		finished <- result{lease, err}
	}()
	select {
	case got := <-finished:
		t.Fatalf("claim returned before wake lock release: %+v", got)
	case <-time.After(3 * time.Second):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		if got.lease != nil || !errors.Is(got.err, ErrLeaseInvalid) {
			t.Fatalf("claim accepted expired deadline: %+v", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("claim did not finish")
	}
	task, err := s.GetTask("lane", "task")
	if err != nil || task.Status != "pending" {
		t.Fatalf("expired claim changed task: %+v %v", task, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM wake_events WHERE event_id=?`, eventID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("expired claim consumed wake: %q %v", status, err)
	}
}
