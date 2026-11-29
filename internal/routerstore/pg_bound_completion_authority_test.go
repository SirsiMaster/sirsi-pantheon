package routerstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Negative security control: the SQL role bypasses the Go network verifier.
func TestPrototypeServiceCanBindFabricatedReceipt(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "fabricated")
	service := prototypeService(t)
	r := prototypeReceipt()
	b, _ := json.Marshal(r)
	var result string
	err := service.db.QueryRow(`SELECT router.complete_task_with_bound_receipt(?,?,?,?,?,?,?)`, "lane", "fabricated", lease.Token, time.Now().UTC().Format(time.RFC3339), r.String(), string(b), false).Scan(&result)
	if err != nil || result != "done" {
		t.Fatalf("direct service call: %q %v", result, err)
	}
	obs, err := admin.observeBoundReceipt("lane", "fabricated")
	if err != nil || obs.rowIdentity == "" {
		t.Fatalf("fabricated receipt not bound: %+v %v", obs, err)
	}
	if _, err := service.db.Exec(`UPDATE router.receipt_check_generation SET bound_identity='forged'`); err == nil {
		t.Fatal("service can directly alter protected sidecar")
	}
}

func TestPrototypeConcurrentServiceDuplicate(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	leases := []*TaskLease{prototypeSeed(t, admin, "lane-a", "one"), prototypeSeed(t, admin, "lane-b", "two")}
	service := prototypeService(t)
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range leases {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = service.completeTaskLeaseTx(leases[i].Agent, leases[i].TaskID, leases[i].Token, prototypeReceipt(), false)
		}(i)
	}
	close(start)
	wg.Wait()
	var won, lost int
	for _, err := range errs {
		var used *receiptUsedError
		switch {
		case err == nil:
			won++
		case errors.As(err, &used):
			lost++
		default:
			t.Fatalf("unexpected outcomes: %v", errs)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("outcomes: %v", errs)
	}
	var done, bound int
	if err := admin.db.QueryRow(`SELECT count(*) FROM tasks WHERE agent IN ('lane-a','lane-b') AND status='done'`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if err := admin.db.QueryRow(`SELECT count(*) FROM receipt_check_generation WHERE key IN ('task-receipt:lane-a/one','task-receipt:lane-b/two') AND bound_identity<>''`).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	if done != 1 || bound != 1 {
		t.Fatalf("done=%d bound=%d", done, bound)
	}
}

func TestPrototypeVersionShareLockFencesUpgrade(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	tx, err := admin.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRow(`SELECT version FROM router.schema_version WHERE singleton FOR SHARE`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	peer, err := sql.Open("pgx", pgTestDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	done := make(chan error, 1)
	go func() {
		_, err := peer.Exec(`UPDATE router.schema_version SET version=version WHERE singleton`)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("upgrade was not fenced: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upgrade remained blocked")
	}
	if version != postgresSchemaVersion {
		t.Fatal(fmt.Sprintf("unexpected version %d", version))
	}
}

func TestPrototypeServiceCanBypassSharedPRNaming(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	first := prototypeSeed(t, admin, "lane-a", "first")
	second := prototypeSeed(t, admin, "lane-b", "unrelated")
	service := prototypeService(t)
	r := prototypeReceipt()
	if err := service.completeTaskLeaseTx("lane-a", "first", first.Token, r, false); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var result string
	if err := service.db.QueryRow(`SELECT router.complete_task_with_bound_receipt(?,?,?,?,?,?,?)`, "lane-b", "unrelated", second.Token, time.Now().UTC().Format(time.RFC3339), r.String(), string(b), true).Scan(&result); err != nil || result != "done" {
		t.Fatalf("direct shared-PR bypass: %q %v", result, err)
	}
	if _, err := admin.observeBoundReceipt("lane-b", "unrelated"); err != nil {
		t.Fatalf("shared forged binding: %v", err)
	}
}

func TestPrototypeV30BridgeDoesNotCallNewFunction(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "legacy")
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=30 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.db.Exec(`DROP FUNCTION router.complete_task_with_bound_receipt(text,text,text,text,text,text,boolean)`); err != nil {
		t.Fatal(err)
	}
	service := prototypeService(t)
	if err := service.completeTaskLeaseTx("lane", "legacy", lease.Token, prototypeReceipt(), false); err != nil {
		t.Fatal(err)
	}
	task, err := admin.GetTask("lane", "legacy")
	if err != nil || task.Status != "done" {
		t.Fatalf("legacy completion: %+v %v", task, err)
	}
	if _, err := admin.observeBoundReceipt("lane", "legacy"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("v30 bridge unexpectedly bound: %v", err)
	}
}

func TestPrototypeV30UpgradeWaitsForBridgeThenBinds(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	if _, err := admin.db.Exec(`UPDATE router.schema_version SET version=30 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.db.Exec(`DROP FUNCTION router.complete_task_with_bound_receipt(text,text,text,text,text,text,boolean)`); err != nil {
		t.Fatal(err)
	}
	lease := prototypeSeed(t, admin, "lane", "after-upgrade")
	service := prototypeService(t)
	tx, err := service.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var v int
	if err := tx.QueryRow(`SELECT version FROM router.schema_version WHERE singleton FOR SHARE`).Scan(&v); err != nil || v != 30 {
		t.Fatalf("bridge lock %d: %v", v, err)
	}
	done := make(chan error, 1)
	go func() { _, err := admin.db.Exec(PostgresSchemaSQL); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("schema upgrade did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("schema upgrade: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("schema upgrade stayed blocked")
	}
	if err := service.completeTaskLeaseTx("lane", "after-upgrade", lease.Token, prototypeReceipt(), false); err != nil {
		t.Fatalf("post-upgrade completion: %v", err)
	}
	if _, err := admin.observeBoundReceipt("lane", "after-upgrade"); err != nil {
		t.Fatalf("post-upgrade binding: %v", err)
	}
}

func TestPrototypeCompletionChecksExpiryAfterRowLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	admin := openTestStore(t)
	lease := prototypeSeed(t, admin, "lane", "expires")
	service := prototypeService(t)
	expiry := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339)
	if _, err := admin.db.Exec(`UPDATE tasks SET lease_expires=? WHERE agent='lane' AND task_id='expires'`, expiry); err != nil {
		t.Fatal(err)
	}
	tx, err := admin.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	if err := tx.QueryRow(`SELECT task_id FROM tasks WHERE agent='lane' AND task_id='expires' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- service.completeTaskLeaseTx("lane", "expires", lease.Token, prototypeReceipt(), false)
	}()
	select {
	case err := <-result:
		t.Fatalf("completion did not wait for row lock: %v", err)
	case <-time.After(2200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrLeaseInvalid) {
			t.Fatalf("expired lease accepted: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("completion stayed blocked")
	}
	task, err := admin.GetTask("lane", "expires")
	if err != nil || task.Status != "in-progress" {
		t.Fatalf("expired task changed: %+v %v", task, err)
	}
}
