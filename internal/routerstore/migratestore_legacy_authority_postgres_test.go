package routerstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The shared test helper resets the router schema. The DSN must designate a
// disposable backend; never point this test at a live service.
func TestLegacyMigrationAuthorityPostgresAdvisoryLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable SIRSI_TEST_PG_DSN; PostgreSQL locking not verified")
	}
	holder := openBackendStore(t, filepath.Join(t.TempDir(), "unused.sqlite"))
	t.Cleanup(func() { _ = holder.Close() })
	writer, err := OpenPostgres(pgTestDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	observer, err := OpenPostgres(pgTestDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })

	// Public state APIs must not be alternate writers of the protected marker.
	if err := observer.SetState(legacyAuthorityKey, legacyFiles); err == nil {
		t.Fatal("SetState accepted protected authority key")
	}
	if _, err := observer.CompareAndSwapState(legacyAuthorityKey, "", false, legacyFiles); err == nil {
		t.Fatal("CAS accepted protected authority key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	held, err := holder.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	var holderPID int
	if err := held.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if err := lockLegacyMigrationAuthority(held, "postgres"); err != nil {
		t.Fatalf("first production lock: %v", err)
	}

	waiting, err := writer.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var writerPID int
	if err := waiting.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&writerPID); err != nil {
		_ = waiting.Rollback()
		t.Fatal(err)
	}
	if writerPID == holderPID {
		_ = waiting.Rollback()
		t.Fatal("fixture connections are not independent")
	}
	done := make(chan error, 1)
	go func() {
		defer func() { _ = waiting.Rollback() }()
		err := lockLegacyMigrationAuthority(waiting, "postgres")
		if err == nil {
			err = waiting.Commit()
		}
		done <- err
	}()
	joined := false
	defer func() {
		cancel()
		_ = held.Rollback()
		if !joined {
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Error("fixture lock waiter did not stop")
			}
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	blocked := false
	for time.Now().Before(deadline) {
		if err := observer.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid=? AND wait_event_type='Lock' AND ?=ANY(pg_blocking_pids(pid)))`, writerPID, holderPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			joined = true
			t.Fatalf("second lock completed without waiting: %v", err)
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !blocked {
		t.Fatal("second cooperating lock was not observed waiting")
	}

	// An unrelated state insert must complete while the advisory lock is held.
	insertCtx, stopInsert := context.WithTimeout(ctx, 2*time.Second)
	defer stopInsert()
	if _, err := observer.db.ExecContext(insertCtx, `INSERT INTO state(key,value) VALUES(?,?)`, "fixture:unrelated", "ok"); err != nil {
		t.Fatalf("unrelated state insert blocked or failed: %v", err)
	}
	select {
	case err := <-done:
		joined = true
		t.Fatalf("second lock released before first: %v", err)
	default:
	}
	if err := held.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatalf("second lock after release: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("second lock did not complete after release")
	}
}
