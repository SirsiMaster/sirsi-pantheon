package routerstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// This fixture resets its PostgreSQL schema. It must only receive a disposable
// SIRSI_TEST_PG_DSN; no test here uses Resolve or an existing live service.
func TestOwnedThreadUpdatePostgresConcurrentOwnerChange(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable SIRSI_TEST_PG_DSN; PostgreSQL execution is not credited when skipped")
	}
	for _, tc := range []struct {
		name          string
		payloadChange bool
		write         func(*SQLiteStore, ThreadRecord) (bool, error)
	}{
		{"unscoped", false, func(s *SQLiteStore, r ThreadRecord) (bool, error) { return s.UpsertThreadCAS(r) }},
		{"multi-lane-scoped", false, func(s *SQLiteStore, r ThreadRecord) (bool, error) {
			return s.UpsertThreadCASScoped(r, []string{"lane-a", "lane-b"})
		}},
		{"unscoped-payload", true, func(s *SQLiteStore, r ThreadRecord) (bool, error) { return s.UpsertThreadCAS(r) }},
		{"multi-lane-scoped-payload", true, func(s *SQLiteStore, r ThreadRecord) (bool, error) {
			return s.UpsertThreadCASScoped(r, []string{"lane-a", "lane-b"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, peer := pruneStores(t) // one reset per subtest, same disposable schema
			r := pruneRecord()
			seedPruneRecord(t, s, r)
			next := r
			next.UpdateOnlyAgent = r.Agent
			next.Expected = threadSnapshot(r)
			next.LastSeenAt = "2026-08-06T09:01:00.000000000Z"
			next.Payload = []byte(`{"status":"active","item":"same-owner"}`)
			if applied, err := tc.write(peer, next); err != nil || !applied {
				t.Fatalf("same-owner update: applied=%v err=%v", applied, err)
			}
			got, err := s.GetThreadRecord(r.ThreadID)
			if err != nil || got.Agent != r.Agent || got.LastSeenAt != next.LastSeenAt || !bytes.Equal(got.Payload, next.Payload) {
				t.Fatalf("same-owner row: %+v err=%v", got, err)
			}
			missing := next
			missing.ThreadID = "missing-owned-fixture"
			if applied, err := tc.write(peer, missing); err != nil || applied {
				t.Fatalf("missing update: applied=%v err=%v", applied, err)
			}
			if _, err := s.GetThreadRecord(missing.ThreadID); !errors.Is(err, ErrThreadUnknown) {
				t.Fatalf("missing row was created: %v", err)
			}

			// Hold a changed agent uncommitted, then prove the real production
			// update is waiting on that row before committing the owner change.
			peer.db.SetMaxOpenConns(1)
			if _, err := peer.db.Exec(`SET statement_timeout = '5s'`); err != nil {
				t.Fatal(err)
			}
			var pid int
			if err := peer.db.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			blocker, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback() }()
			var result sql.Result
			if tc.payloadChange {
				result, err = blocker.Exec(`UPDATE threads SET payload=? WHERE thread_id=?`, []byte(`{"status":"active","item":"concurrent"}`), r.ThreadID)
			} else {
				result, err = blocker.Exec(`UPDATE threads SET agent=? WHERE thread_id=?`, "lane-b", r.ThreadID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("change owner: rows=%d err=%v", n, err)
			}
			next.Expected = threadSnapshot(got)
			next.LastSeenAt = "2026-08-06T09:02:00.000000000Z"
			next.Payload = []byte(`{"status":"active","item":"stale-waker"}`)
			var applied bool
			var writeErr error
			exited := make(chan struct{})
			go func() { defer close(exited); applied, writeErr = tc.write(peer, next) }()
			defer func() {
				_ = blocker.Rollback()
				select {
				case <-exited:
				case <-time.After(6 * time.Second):
					t.Error("writer did not exit")
				}
			}()
			waiting := false
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				var locked bool
				if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(wait_event_type='Lock',false) FROM pg_stat_activity WHERE pid=?`, pid).Scan(&locked); err != nil {
					t.Fatal(err)
				}
				if locked {
					waiting = true
					break
				}
				select {
				case <-exited:
					t.Fatal("write returned before owner change committed")
				default:
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !waiting {
				t.Fatal("update was not observed waiting on the concurrent owner change")
			}
			if err := blocker.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-exited:
			case <-time.After(6 * time.Second):
				t.Fatal("writer did not finish")
			}
			if writeErr != nil || applied {
				t.Fatalf("concurrent owner update: applied=%v err=%v", applied, writeErr)
			}
			got, err = s.GetThreadRecord(r.ThreadID)
			wantAgent, wantPayload := "lane-b", []byte(`{"status":"active","item":"same-owner"}`)
			if tc.payloadChange {
				wantAgent = r.Agent
				wantPayload = []byte(`{"status":"active","item":"concurrent"}`)
			}
			if err != nil || got.Agent != wantAgent || got.LastSeenAt != "2026-08-06T09:01:00.000000000Z" || !bytes.Equal(got.Payload, wantPayload) {
				t.Fatalf("concurrent owner row overwritten: %+v err=%v", got, err)
			}
		})
	}
}
