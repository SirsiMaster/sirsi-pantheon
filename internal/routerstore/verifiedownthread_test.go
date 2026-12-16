package routerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionThreadObservationBoundSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, host, tokenMachine, sessionHost, rowHost, payloadHost, payloadMachine, mutation string
		want                                                                                  bool
	}{
		{"physical", "old-host", "machine-1", "machine-1", "old-host", "old-host", "machine-1", "", true},
		{"adopted alias", "old-host", "machine-1", "old-host", "machine-1", "", "machine-1", "", true},
		{"adopted legacy blank payload id", "old-host", "machine-1", "old-host", "old-host", "", "", "", true},
		{"logical cloud", "cloud-fixture", "", "cloud-fixture", "cloud-fixture", "cloud-fixture", "", "", true},
		{"host token without adopted id", "ordinary-host", "", "ordinary-host", "ordinary-host", "ordinary-host", "", "", true},
		{"cloud-named adopted token still checks id", "cloud-fixture", "machine-1", "cloud-fixture", "cloud-fixture", "cloud-fixture", "machine-2", "", false},
		{"foreign cloud", "cloud-fixture", "", "cloud-fixture", "cloud-other", "cloud-other", "", "", false},
		{"foreign machine", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-2", "", false},
		{"status mismatch", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "status", false},
		{"stale", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "stale", false},
		{"revoked token", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "token", false},
		{"revoked session", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "session", false},
		{"different token", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "wrong-token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openBackendStore(t, filepath.Join(t.TempDir(), "test.db"))
			var err error
			defer func() { _ = s.Close() }()
			_, tok, err := s.MintHostToken(tc.host, "test")
			if err != nil {
				t.Fatal(err)
			}
			if tc.tokenMachine != "" {
				if _, err := s.exec(`UPDATE host_tokens SET machine_id=? WHERE token_id=?`, tc.tokenMachine, tok.ID); err != nil {
					t.Fatal(err)
				}
			}
			sess, err := s.mintSessionForToken(tok.ID, tc.sessionHost, "agent", "runtime", "thread")
			if err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(map[string]any{"thread_id": "thread", "agent_id": "agent", "status": "active", "host": tc.payloadHost, "machine_id": tc.payloadMachine, "pid": 42, "start_time": "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			record := ThreadRecord{ThreadID: "thread", Agent: "agent", Status: "active", Host: tc.rowHost, LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}
			if err := s.UpsertThreads([]ThreadRecord{record}); err != nil {
				t.Fatal(err)
			}
			switch tc.mutation {
			case "status":
				_, err = s.exec(`UPDATE threads SET status='closed' WHERE thread_id='thread'`)
			case "stale":
				_, err = s.exec(`UPDATE threads SET last_seen_at='2020-01-01T00:00:00Z' WHERE thread_id='thread'`)
			case "token":
				_, err = s.exec(`UPDATE host_tokens SET revoked='yes' WHERE token_id=?`, tok.ID)
			case "session":
				_, err = s.exec(`UPDATE sessions SET revoked='yes' WHERE session_id=?`, sess.ID)
			case "wrong-token":
				_, err = s.exec(`UPDATE sessions SET token_id='other' WHERE session_id=?`, sess.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(context.Background(), sessionThreadActorKey{}, sessionThreadActor{Session: sess, TokenID: tok.ID})
			got, err := s.ObserveSessionThread(ctx)
			if (err == nil) != tc.want {
				t.Fatalf("got %+v err=%v want success %v", got, err, tc.want)
			}
			if tc.want && (got.ThreadID != "thread" || got.PID != 42 || got.Agent != "agent" || got.Binding != "host-token" || got.MachineID != tc.tokenMachine) {
				t.Fatalf("wrong projection %+v", got)
			}
		})
	}
}

func TestSessionThreadObservationRefusesUnstampedCaller(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("unstamped caller accepted")
	}
}

func TestSessionThreadObservationScopedHTTP(t *testing.T) {
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	f := newScopedFixture(t, []string{"cloud-a"})
	payload := []byte(`{"thread_id":"own","agent_id":"cloud-a","status":"active","host":"cloud-host","pid":42,"start_time":"fixture"}`)
	record := ThreadRecord{ThreadID: "own", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}
	if err := f.backend.UpsertThreads([]ThreadRecord{record}); err != nil {
		t.Fatal(err)
	}
	client := f.client("cloud-a")
	client.threadID = "own"
	defer func() { _ = client.Close() }()
	got, err := client.ObserveSessionThread(context.Background())
	if err != nil || got.ThreadID != "own" || got.Binding != "host-token" || got.PID != 42 {
		t.Fatalf("own call: %+v %v", got, err)
	}
	if _, err := f.backend.exec(`UPDATE threads SET status='closed' WHERE thread_id='own'`); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("closed envelope accepted")
	}
}

func TestSessionThreadObservationBootstrapHTTPRefused(t *testing.T) {
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	f := newScopedFixture(t, []string{"cloud-a"})
	client := NewMemoryOnlyRemoteStore(f.url, "t0k")
	client.host, client.agent, client.threadID = f.host, "cloud-a", "own"
	defer func() { _ = client.Close() }()
	if _, err := client.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("bootstrap accepted")
	}
}

// Cancellation is an operational error, not a claim that a token is revoked.
func TestSessionThreadObservationPreservesCancellation(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx = context.WithValue(ctx, sessionThreadActorKey{}, sessionThreadActor{Session: Session{ID: "id", ThreadID: "thread"}, TokenID: "token"})
	if _, err := s.ObserveSessionThread(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

// A host token can mint a session naming a same-host sibling. This documents
// the trust boundary: the response alone is not proof of process ownership.
func TestSessionThreadObservationAllowsTokenHolderSibling(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_, tok, err := s.MintHostToken("cloud-fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.mintSessionForToken(tok.ID, "cloud-fixture", "agent", "runtime", "sibling")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"thread_id":"sibling","agent_id":"agent","status":"active","host":"cloud-fixture","pid":42,"start_time":"fixture"}`)
	if err := s.UpsertThreads([]ThreadRecord{{ThreadID: "sibling", Agent: "agent", Host: "cloud-fixture", Status: "active", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), sessionThreadActorKey{}, sessionThreadActor{Session: sess, TokenID: tok.ID})
	got, err := s.ObserveSessionThread(ctx)
	if err != nil || got.ThreadID != "sibling" {
		t.Fatalf("host credential boundary: %+v %v", got, err)
	}
}

// A snapshot is stable across reads without reserving a writer. A
// concurrent revocation can commit: the result is intentionally an
// observation at the snapshot, not a live revocation fence.
func TestSessionThreadSnapshotConcurrentWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.db")
	reader := openBackendStore(t, path)
	defer func() { _ = reader.Close() }()
	writer := openSecondHandle(t, path)
	defer func() { _ = writer.Close() }()
	_, tok, err := reader.MintHostToken("fixture-host", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = reader.withSessionThreadSnapshot(ctx, func(tx taskEvidenceTx) error {
		var before string
		if err := tx.QueryRowContext(ctx, `SELECT revoked FROM host_tokens WHERE token_id=?`, tok.ID).Scan(&before); err != nil {
			return err
		}
		if before != "" {
			t.Fatal("fixture token already revoked")
		}
		if _, err := writer.db.ExecContext(ctx, `UPDATE host_tokens SET revoked='changed' WHERE token_id=?`, tok.ID); err != nil {
			return err
		}
		var after string
		if err := tx.QueryRowContext(ctx, `SELECT revoked FROM host_tokens WHERE token_id=?`, tok.ID).Scan(&after); err != nil {
			return err
		}
		if after != before {
			t.Fatalf("snapshot changed from %q to %q", before, after)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writer blocked by reader or snapshot failed: %v", err)
	}
	var current string
	if err := writer.db.QueryRow(`SELECT revoked FROM host_tokens WHERE token_id=?`, tok.ID).Scan(&current); err != nil || current != "changed" {
		t.Fatalf("writer did not commit: %q %v", current, err)
	}
}

// A one-shot test wrapper pauses the actual observation immediately after its
// first read; the writer then atomically changes all three source rows.
type sessionThreadInterleavingTx struct {
	taskEvidenceTx
	reads  int
	change func()
}

func (tx *sessionThreadInterleavingTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	tx.reads++
	if tx.reads == 2 {
		tx.change()
	}
	return tx.taskEvidenceTx.QueryRowContext(ctx, query, args...)
}

func TestSessionThreadObservationConcurrentChange(t *testing.T) {
	for _, mode := range []string{"repeatable-snapshot", "postgres-read-committed-negative"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "postgres-read-committed-negative" && pgTestDSN() == "" {
				t.Skip("requires isolated PostgreSQL fixture")
			}
			path := filepath.Join(t.TempDir(), "observation.db")
			reader := openBackendStore(t, path)
			defer func() { _ = reader.Close() }()
			writer := openSecondHandle(t, path)
			defer func() { _ = writer.Close() }()
			_, tok, err := reader.MintHostToken("cloud-fixture", "test")
			if err != nil {
				t.Fatal(err)
			}
			sess, err := reader.mintSessionForToken(tok.ID, "cloud-fixture", "agent", "runtime", "thread")
			if err != nil {
				t.Fatal(err)
			}
			payload := []byte(`{"thread_id":"thread","agent_id":"agent","status":"active","host":"cloud-fixture","pid":42,"start_time":"fixture"}`)
			if err := reader.UpsertThreads([]ThreadRecord{{ThreadID: "thread", Agent: "agent", Status: "active", Host: "cloud-fixture", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			actor := sessionThreadActor{Session: sess, TokenID: tok.ID}
			var writeErr error
			interleaved := false
			mutate := func() {
				interleaved = true
				tx, err := writer.db.BeginTx(ctx, nil)
				if err != nil {
					writeErr = err
					return
				}
				defer func() { _ = tx.Rollback() }()
				for _, query := range []string{`UPDATE host_tokens SET revoked='yes' WHERE token_id=?`, `UPDATE sessions SET revoked='yes' WHERE session_id=?`, `UPDATE threads SET status='closed' WHERE thread_id=?`} {
					var id string
					switch {
					case strings.Contains(query, "host_tokens"):
						id = tok.ID
					case strings.Contains(query, "sessions"):
						id = sess.ID
					default:
						id = "thread"
					}
					res, err := tx.ExecContext(ctx, query, id)
					if err != nil {
						writeErr = err
						return
					}
					if rows, err := res.RowsAffected(); err != nil || rows != 1 {
						writeErr = fmt.Errorf("fixture update affected %d rows: %v", rows, err)
						return
					}
				}
				writeErr = tx.Commit()
			}
			snapshot := func(ctx context.Context, fn func(taskEvidenceTx) error) error {
				if mode == "repeatable-snapshot" {
					return reader.withSessionThreadSnapshot(ctx, func(tx taskEvidenceTx) error {
						return fn(&sessionThreadInterleavingTx{taskEvidenceTx: tx, change: mutate})
					})
				}
				tx, err := reader.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback() }()
				if err := fn(&sessionThreadInterleavingTx{taskEvidenceTx: tx, change: mutate}); err != nil {
					return err
				}
				return tx.Commit()
			}
			got, observeErr := reader.observeSessionThread(ctx, actor, snapshot)
			if !interleaved || writeErr != nil {
				t.Fatalf("concurrent change: %v", writeErr)
			}
			if mode == "repeatable-snapshot" {
				if observeErr != nil || got.ThreadID != "thread" || got.Status != "active" {
					t.Fatalf("snapshot was mixed: %+v %v", got, observeErr)
				}
			} else if observeErr == nil || !strings.Contains(observeErr.Error(), "session changed or revoked") {
				t.Fatalf("read-committed negative control did not observe the changed session: %v", observeErr)
			}
			stamped := context.WithValue(ctx, sessionThreadActorKey{}, actor)
			if _, err := reader.ObserveSessionThread(stamped); err == nil {
				t.Fatal("revocation committed before new observation was ignored")
			}
		})
	}
}

// A local read queued behind the store's single connection honors its caller's
// deadline; the held transaction is an isolated test fixture only.
func TestSessionThreadLocalReadCancellation(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	held, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.GetThreadRecordContext(ctx, "thread"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued local read did not cancel: %v", err)
	}
}
