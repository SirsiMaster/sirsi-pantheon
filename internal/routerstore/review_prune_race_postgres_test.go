package routerstore

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// The changing payload is uncommitted when pruning observes the old row. The
// real UPDATE must wait, recheck the payload, and retain the committed receipt.
func TestReceiptPrunePostgresConcurrentPayloadChange(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable SIRSI_TEST_PG_DSN")
	}
	for _, scoped := range []bool{false, true} {
		t.Run(map[bool]string{false: "unscoped", true: "scoped"}[scoped], func(t *testing.T) {
			s, peer := pruneStores(t)
			row := ThreadRecord{ThreadID: "race", Agent: "lane-a", Host: "host-a", Status: "closed", LastSeenAt: "2026-01-01", Payload: []byte(`{"note":"old"}`)}
			if err := s.ImportThreadsIfEmpty([]ThreadRecord{row}); err != nil {
				t.Fatal(err)
			}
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
			newPayload := []byte(`{"retirement_receipt" : {"id":"protected"}}`)
			if _, err = blocker.Exec(`UPDATE threads SET payload=? WHERE thread_id=?`, newPayload, row.ThreadID); err != nil {
				t.Fatal(err)
			}
			var deleted bool
			var deleteErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				if scoped {
					deleted, deleteErr = peer.DeleteThreadCASScoped(row.ThreadID, row.Status, row.LastSeenAt, row.Host, []string{row.Agent})
				} else {
					deleted, deleteErr = peer.DeleteThreadCAS(row.ThreadID, row.Status, row.LastSeenAt, row.Host)
				}
			}()
			defer func() {
				_ = blocker.Rollback()
				select {
				case <-done:
				case <-time.After(6 * time.Second):
					t.Error("prune did not terminate")
				}
			}()
			deadline := time.Now().Add(3 * time.Second)
			waiting := false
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
				case <-done:
					t.Fatal("prune did not wait on update")
				default:
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !waiting {
				t.Fatal("prune never reached the locked update")
			}
			if err := blocker.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(6 * time.Second):
				t.Fatal("prune remained blocked")
			}
			if deleteErr != nil || deleted {
				t.Fatalf("receipt pruned: %v %v", deleted, deleteErr)
			}
			got, err := s.GetThreadRecord(row.ThreadID)
			if err != nil || !bytes.Equal(got.Payload, newPayload) {
				t.Fatalf("receipt lost: %v", err)
			}
		})
	}
}
