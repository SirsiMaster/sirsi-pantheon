package routerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPrototypePostgresCompletionRefreshAndInvalidRecheck(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	service := prototypeService(t)
	useVerifier(t, fakeVerifier{prOK: nil})
	if err := service.CompleteTaskLease("lane", "task", lease.Token, prOK); err != nil {
		t.Fatal(err)
	}
	before, err := admin.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		results, err := service.RecheckTaskReceipts(-time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].Error != "" {
			t.Fatalf("refresh %d: %+v", i, results)
		}
		after, err := admin.observeBoundReceipt("lane", "task")
		if err != nil {
			t.Fatalf("refresh %d lost binding: %v", i, err)
		}
		if before.generation == after.generation {
			t.Fatal("refresh did not advance generation")
		}
		before = after
	}
	useVerifier(t, fakeVerifier{prOK: fmt.Errorf("%w: rejected", ErrReceiptInvalid)})
	results, err := service.RecheckTaskReceipts(-time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].Reopened {
		t.Fatalf("negative recheck: %+v", results)
	}
	task, err := admin.GetTask("lane", "task")
	if err != nil || task.Status != "pending" {
		t.Fatalf("reopened task: %+v %v", task, err)
	}
}
func TestPrototypePostgresObservedABARejectsRefreshAndReopen(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	service := prototypeService(t)
	r := prototypeReceipt()
	if err := service.completeTaskLeaseTx("lane", "task", lease.Token, r, false); err != nil {
		t.Fatal(err)
	}
	obs, err := admin.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.db.Exec(`UPDATE state SET value=value WHERE key=?`, obs.key); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("same value did not invalidate: %v", err)
	}
	fresh := r
	fresh.VerifiedAt = time.Now().UTC().Format(time.RFC3339)
	if ok, err := service.refreshObservedReceipt("lane", "task", obs, fresh); err != nil || ok {
		t.Fatalf("stale refresh: %v %v", ok, err)
	}
	if ok, err := service.reopenObservedReceipt("lane", "task", obs, ErrReceiptInvalid); err != nil || ok {
		t.Fatalf("stale reopen: %v %v", ok, err)
	}
	task, err := admin.GetTask("lane", "task")
	if err != nil || task.Status != "done" {
		t.Fatalf("stale task changed: %+v %v", task, err)
	}
}

func TestPrototypeV30RecheckFailsSafeWithoutMutation(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "legacy")
	service := prototypeService(t)
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=30 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	useVerifier(t, fakeVerifier{prOK: nil})
	if err := service.CompleteTaskLease("lane", "legacy", lease.Token, prOK); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := admin.db.QueryRow(`SELECT value FROM state WHERE key=?`, receiptKey("lane", "legacy")).Scan(&before); err != nil {
		t.Fatal(err)
	}
	useVerifier(t, fakeVerifier{prOK: fmt.Errorf("%w: rejected", ErrReceiptInvalid)})
	results, err := service.RecheckTaskReceipts(-time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Reopened || results[0].Error == "" {
		t.Fatalf("v30 recheck: %+v", results)
	}
	var after string
	if err := admin.db.QueryRow(`SELECT value FROM state WHERE key=?`, receiptKey("lane", "legacy")).Scan(&after); err != nil || before != after {
		t.Fatalf("v30 receipt changed: %v", err)
	}
	task, err := admin.GetTask("lane", "legacy")
	if err != nil || task.Status != "done" {
		t.Fatalf("v30 task changed: %+v %v", task, err)
	}
}

func TestPostgresReceiptFunctionsRejectUnsafeDirectArguments(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, receipt := range []Receipt{
		{Kind: "pr", Value: "SirsiMaster/fixture#1", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)},
		{Kind: "ci", Value: "SirsiMaster/fixture#1@0123456789012345678901234567890123456789", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)},
	} {
		t.Run(receipt.Kind, func(t *testing.T) {
			admin := openTestStore(t)
			service := prototypeService(t)
			first := prototypeSeed(t, admin, "lane", "first")
			second := prototypeSeed(t, admin, "lane", "second")
			if err := service.completeTaskLeaseTx("lane", "first", first.Token, receipt, false); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			var result string
			err = service.db.QueryRow(`SELECT router.complete_task_with_bound_receipt(?,?,?,?,?,?,NULL)`, "lane", "second", second.Token, time.Now().UTC().Format(time.RFC3339), receipt.String(), string(data)).Scan(&result)
			if err == nil {
				t.Fatalf("NULL reuse accepted: %q", result)
			}
			task, err := admin.GetTask("lane", "second")
			if err != nil || task.Status != "in-progress" {
				t.Fatalf("rejected completion changed task: %+v %v", task, err)
			}
			obs, err := admin.observeBoundReceipt("lane", "first")
			if err != nil {
				t.Fatal(err)
			}
			tx, err := service.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			var ok bool
			err = tx.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, "lane", "first", obs.value, obs.generation, obs.epoch, obs.rowIdentity, time.Now().UTC().Format(time.RFC3339)).Scan(&ok)
			if err == nil {
				t.Fatalf("repeatable-read refresh accepted: %v", ok)
			}
		})
	}
}

// Unknown legacy fields must not make an unrelated, otherwise valid receipt
// impossible to complete; a matching receipt must still be rejected.
func TestPostgresLegacyReceiptUnknownFieldsDoNotBreakUniqueness(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, future := range []string{`"\u0000"`, `1e9999999`} {
		for _, duplicate := range []bool{false, true} {
			t.Run(fmt.Sprintf("future=%s/duplicate=%v", future, duplicate), func(t *testing.T) {
				admin := openTestStore(t)
				service := prototypeService(t)
				lease := prototypeSeed(t, admin, "lane", "candidate")
				receipt := Receipt{Kind: "ci", Value: "SirsiMaster/fixture#1@0123456789012345678901234567890123456789", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
				oldValue := receipt.Value
				if !duplicate {
					oldValue = "SirsiMaster/fixture#2@0123456789012345678901234567890123456789"
				}
				raw := fmt.Sprintf(`{"kind":"ci","value":%q,"future":%s}`, oldValue, future)
				var parsed Receipt
				if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
					t.Fatalf("fixture not accepted by Go: %v", err)
				}
				if _, err := admin.exec(`INSERT INTO state(key,value) VALUES(?,?)`, receiptKey("legacy", "old"), raw); err != nil {
					t.Fatal(err)
				}
				err := service.completeTaskLeaseTx("lane", "candidate", lease.Token, receipt, false)
				var used *receiptUsedError
				if duplicate && !errors.As(err, &used) {
					t.Fatalf("duplicate not rejected as used: %v", err)
				}
				if !duplicate && err != nil {
					t.Fatalf("unrelated legacy field blocked completion: %v", err)
				}
			})
		}
	}
}

// Direct SQL is privileged application access. The SQL function is not an
// independent uniqueness checker; its contract requires the Go scan/lock.
func TestPrototypeDirectServiceSQLBypassesGoUniquenessContract(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	first := prototypeSeed(t, admin, "lane-a", "first")
	second := prototypeSeed(t, admin, "lane-b", "second")
	service := prototypeService(t)
	r := prototypeReceipt()
	if err := service.completeTaskLeaseTx("lane-a", "first", first.Token, r, false); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var outcome string
	err := service.db.QueryRow(`SELECT router.complete_task_with_bound_receipt(?,?,?,?,?,?,?)`, "lane-b", "second", second.Token, r.VerifiedAt, r.String(), string(b), false).Scan(&outcome)
	if err != nil || outcome != "done" {
		t.Fatalf("direct SQL contract control: %q %v", outcome, err)
	}
}

func TestPostgresRefreshPreservesUnknownLegacyFields(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, future := range []string{`"\u0000"`, `1e9999999`} {
		t.Run(future, func(t *testing.T) {
			admin := openTestStore(t)
			service := prototypeService(t)
			lease := prototypeSeed(t, admin, "lane", "task")
			useVerifier(t, fakeVerifier{prOK: nil})
			if err := service.CompleteTaskLease("lane", "task", lease.Token, prOK); err != nil {
				t.Fatal(err)
			}
			key := receiptKey("lane", "task")
			raw := fmt.Sprintf(`{"kind":"pr","value":"SirsiMaster/sirsi-pantheon#1337","tier":"router-verified","verified_at":"2020-01-01T00:00:00Z","future":%s}`, future)
			// Fixture-only owner operation models an already-bound receipt whose
			// producer used a later format; ordinary service edits invalidate it.
			if _, err := admin.exec(`UPDATE state SET value=? WHERE key=?`, raw, key); err != nil {
				t.Fatal(err)
			}
			if _, err := admin.db.Exec(`UPDATE receipt_check_generation SET bound_identity=(SELECT row_identity FROM tasks WHERE agent='lane' AND task_id='task') WHERE key=?`, key); err != nil {
				t.Fatal(err)
			}
			before, err := admin.observeBoundReceipt("lane", "task")
			if err != nil {
				t.Fatal(err)
			}
			report, err := service.RecheckTaskReceipts(0)
			if err != nil || len(report) != 1 || report[0].Error != "" {
				t.Fatalf("refresh failed: %+v %v", report, err)
			}
			after, err := admin.observeBoundReceipt("lane", "task")
			if err != nil || before.generation == after.generation {
				t.Fatalf("binding lost: %+v %v", after, err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(after.value), &fields); err != nil || string(fields["future"]) != future {
				t.Fatalf("unknown field changed: %q %v", fields["future"], err)
			}
		})
	}
}

// This negative control documents the trusted-service boundary: SQL checks
// identity and concurrency, while the service validates the refreshed content.
func TestPostgresDirectServiceRefreshRequiresTrustedCaller(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	receipt := prototypeReceipt()
	if err := service.completeTaskLeaseTx("lane", "task", lease.Token, receipt, false); err != nil {
		t.Fatal(err)
	}
	obs, err := admin.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := service.db.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, "lane", "task", obs.value, obs.generation, obs.epoch, obs.rowIdentity, `{"arbitrary":true}`).Scan(&ok); err != nil || !ok {
		t.Fatalf("direct-service contract control: %v %v", ok, err)
	}
	if _, err := admin.observeBoundReceipt("lane", "task"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("malformed receipt unexpectedly observable: %v", err)
	}
}

func TestPostgresDirectRefreshRejectsNullObservation(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	if err := service.completeTaskLeaseTx("lane", "task", lease.Token, prototypeReceipt(), false); err != nil {
		t.Fatal(err)
	}
	obs, err := admin.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	args := []any{"lane", "task", obs.value, obs.generation, obs.epoch, obs.rowIdentity, obs.value}
	for i := range args {
		t.Run(fmt.Sprintf("argument-%d", i), func(t *testing.T) {
			values := append([]any(nil), args...)
			values[i] = nil
			var ok bool
			if err := service.db.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, values...).Scan(&ok); err != nil || ok {
				t.Fatalf("NULL argument %d accepted: %v %v", i, ok, err)
			}
		})
	}
	if _, err := admin.db.Exec(`UPDATE receipt_check_epoch SET epoch='rotated'`); err != nil {
		t.Fatal(err)
	}
	args[4] = nil
	var ok bool
	if err := service.db.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, args...).Scan(&ok); err != nil || ok {
		t.Fatalf("NULL bypassed rotated epoch: %v %v", ok, err)
	}
}

func TestPostgresCompletionRejectsNewSchemaOnExistingConnection(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=$1 WHERE singleton`, postgresSchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	err := service.completeTaskLeaseTx("lane", "task", lease.Token, prototypeReceipt(), false)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("schema version %d", postgresSchemaVersion+1)) {
		t.Fatalf("unknown schema accepted: %v", err)
	}
	task, err := admin.GetTask("lane", "task")
	if err != nil || task.Status != "in-progress" {
		t.Fatalf("unknown schema changed task: %+v %v", task, err)
	}
	if _, ok, err := admin.GetState(receiptKey("lane", "task")); err != nil || ok {
		t.Fatalf("unknown schema wrote receipt: %v %v", ok, err)
	}
}

func TestPostgresWakeClaimRejectsNewSchemaOnExistingConnection(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	if err := admin.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=$1 WHERE singleton`, postgresSchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	wake, err := service.ClaimWakeEventFor("lane", time.Minute)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("schema version %d", postgresSchemaVersion+1)) || wake != nil {
		t.Fatalf("unknown schema accepted: %+v %v", wake, err)
	}
	var status string
	if err := admin.db.QueryRow(`SELECT status FROM wake_events WHERE agent='lane' AND source_kind='ledger_task' AND source_id='task'`).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("unknown schema changed wake: %q %v", status, err)
	}
}

func TestPostgresReceiptAndWakeMutationsRejectNewSchema(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	lease := prototypeSeed(t, admin, "lane", "task")
	receipt := prototypeReceipt()
	if err := service.completeTaskLeaseTx("lane", "task", lease.Token, receipt, false); err != nil {
		t.Fatal(err)
	}
	obs, err := admin.observeBoundReceipt("lane", "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=$1 WHERE singleton`, postgresSchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	fresh := receipt
	fresh.VerifiedAt = time.Now().UTC().Format(time.RFC3339)
	if ok, err := service.refreshObservedReceipt("lane", "task", obs, fresh); err == nil || ok {
		t.Fatalf("refresh accepted new schema: %v %v", ok, err)
	}
	if ok, err := service.reopenObservedReceipt("lane", "task", obs, ErrReceiptInvalid); err == nil || ok {
		t.Fatalf("reopen accepted new schema: %v %v", ok, err)
	}
	if _, err := service.SupersedeStaleWakes("lane"); err == nil {
		t.Fatal("wake supersession accepted new schema")
	}
	var ok bool
	if err := service.db.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, "lane", "task", obs.value, obs.generation, obs.epoch, obs.rowIdentity, obs.value).Scan(&ok); err == nil {
		t.Fatalf("direct refresh accepted new schema: %v", ok)
	}
	task, err := admin.GetTask("lane", "task")
	if err != nil || task.Status != "done" {
		t.Fatalf("rejected operations changed task: %+v %v", task, err)
	}
	value, _, err := admin.GetState(obs.key)
	if err != nil || value != obs.value {
		t.Fatalf("rejected operations changed receipt: %v", err)
	}
}

func TestPostgresWakeSettlementRejectsNewSchemaOnExistingConnection(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	admin := openTestStore(t)
	service := prototypeService(t)
	if err := admin.AddTask(Task{Agent: "lane", TaskID: "task", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	wake, err := service.ClaimWakeEventFor("lane", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=$1 WHERE singleton`, postgresSchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	for _, action := range []struct {
		name string
		run  func() error
	}{
		{"ack", func() error {
			return service.AckWakeEvent(wake.EventID, wake.LeaseToken, "task-lease:lane:task:fixture")
		}},
		{"fail", func() error { return service.FailWakeEvent(wake.EventID, wake.LeaseToken, "fixture") }},
	} {
		err := action.run()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("schema version %d", postgresSchemaVersion+1)) {
			t.Fatalf("%s accepted new schema: %v", action.name, err)
		}
	}
	var status, token string
	if err := admin.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, wake.EventID).Scan(&status, &token); err != nil || status != "leased" || token != wake.LeaseToken {
		t.Fatalf("settlement changed wake: %q %q %v", status, token, err)
	}
}
