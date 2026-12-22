package routerstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ThreadRecord is the store-owned envelope for a CTR thread payload.
type ThreadRecord struct {
	// CreateOnly narrows this one CAS to INSERT ... ON CONFLICT DO NOTHING.
	// It is transient intent, never a persisted grant or payload field.
	CreateOnly bool `json:",omitempty"`
	// ReleaseExpected restricts this operation to updating the exact observed
	// quarantined row. It is transient and never part of the stored payload.
	ReleaseExpected   *ThreadReleaseExpected `json:",omitempty"`
	requireOrphanHost bool                   // service-only authority condition; never accepted from the wire
	ThreadID          string
	Agent             string
	Status            string
	LastSeenAt        string
	Payload           []byte
	Host              string // the machine the thread runs on (Rule of Ra binding); "" for legacy rows
}

type ThreadReleaseExpected struct {
	Agent, Status, LastSeenAt, Host string
	Payload                         []byte
}

// Keep the existing RPC and authority checks. Only the restrictive insert-only
// variant uses a versioned argument; legacy object-shaped calls are unchanged.
func decodeThreadCASArgument(raw []byte, record *ThreadRecord) error {
	*record = ThreadRecord{}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return err
		}
		if len(parts) != 2 {
			return fmt.Errorf("%w: invalid insert-only thread argument", ErrInvalidInput)
		}
		var version string
		if err := json.Unmarshal(parts[0], &version); err != nil {
			return fmt.Errorf("%w: unsupported insert-only thread version", ErrInvalidInput)
		}
		if err := json.Unmarshal(parts[1], record); err != nil {
			return err
		}
		switch version {
		case "thread-insert-only.v1":
			if !record.CreateOnly || record.ReleaseExpected != nil {
				return fmt.Errorf("%w: insert-only thread restriction missing", ErrInvalidInput)
			}
		case "thread-release-observed.v1":
			if record.CreateOnly || record.ReleaseExpected == nil {
				return fmt.Errorf("%w: observed release restriction missing", ErrInvalidInput)
			}
		default:
			return fmt.Errorf("%w: unsupported restrictive thread version", ErrInvalidInput)
		}
		return nil
	}
	if err := json.Unmarshal(raw, record); err != nil {
		return err
	}
	if record.CreateOnly || record.ReleaseExpected != nil {
		return fmt.Errorf("%w: restrictive thread write requires versioned argument", ErrInvalidInput)
	}
	return nil
}

// ThreadBinding is what the Rule of Ra gate needs about a thread.
type ThreadBinding struct {
	ThreadID   string `json:"thread_id"`
	Agent      string `json:"agent"`
	Host       string `json:"host"`
	Status     string `json:"status"`
	LastSeenAt string `json:"last_seen_at"`
}

// ErrThreadUnknown: no registered thread with that id.
var ErrThreadUnknown = errors.New("routerstore: thread not registered")

// threadStatusPruned is the reserved store-internal retirement fence. Pruning
// retains this key; ordinary writers cannot create, revive or collect it.
const threadStatusPruned = "pruned"

func rejectPrunedThreadInput(records ...ThreadRecord) error {
	for _, record := range records {
		if record.Status == threadStatusPruned {
			return fmt.Errorf("routerstore: thread %q uses reserved pruned status", record.ThreadID)
		}
	}
	return nil
}

// ThreadBinding returns the gate view of one thread; ErrThreadUnknown when
// there is no such row. It deliberately keeps reserved fences visible to the
// authorization check with their original identity and non-live status.
func (s *SQLiteStore) ThreadBinding(threadID string) (ThreadBinding, error) {
	var b ThreadBinding
	err := s.db.QueryRow(`SELECT thread_id,agent,host,status,last_seen_at FROM threads WHERE thread_id=?`, threadID).
		Scan(&b.ThreadID, &b.Agent, &b.Host, &b.Status, &b.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadBinding{}, ErrThreadUnknown
	}
	if err != nil {
		return ThreadBinding{}, fmt.Errorf("routerstore: ThreadBinding: %w", err)
	}
	return b, nil
}

// ImportThreadsIfEmpty atomically seeds the store at cutover. A non-empty
// table is already authoritative and is never blended with a stale JSON file.
func (s *SQLiteStore) ImportThreadsIfEmpty(records []ThreadRecord) error {
	for _, r := range records {
		if r.ReleaseExpected != nil {
			return fmt.Errorf("%w: observed release requires single-row CAS", ErrInvalidInput)
		}
	}
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin thread import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Count raw rows so an all-fenced store is not mistaken for first use.
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM threads`).Scan(&count); err != nil {
		return fmt.Errorf("routerstore: count threads: %w", err)
	}
	if count > 0 {
		return tx.Commit()
	}
	for _, r := range records {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host); err != nil {
			return fmt.Errorf("routerstore: import thread %q: %w", r.ThreadID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit thread import: %w", err)
	}
	return nil
}

// UpsertThreads applies row-scoped lifecycle mutations. It never deletes rows
// absent from the caller's snapshot, so two processes registering distinct
// threads cannot erase one another. Terminal and suspended states win over a
// stale active/idle/blocked heartbeat, preventing late liveness from reviving
// an explicitly closed, reaped, or parked session.
func (s *SQLiteStore) UpsertThreads(records []ThreadRecord) error {
	for _, r := range records {
		if r.ReleaseExpected != nil {
			return fmt.Errorf("%w: observed release requires single-row CAS", ErrInvalidInput)
		}
	}
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range records {
		if _, err := tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host); err != nil {
			return fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit thread upsert: %w", err)
	}
	return nil
}

// UpsertThreadCAS applies one explicitly mutated lifecycle row and reports
// whether its fence accepted the write. Snapshot reconciliation uses
// UpsertThreads, where an unrelated stale row is an expected no-op; lifecycle
// verbs use this method so losing their own target fence fails loudly.
func (s *SQLiteStore) UpsertThreadCAS(r ThreadRecord) (bool, error) {
	if err := rejectPrunedThreadInput(r); err != nil {
		return false, err
	}
	if r.ReleaseExpected != nil {
		if r.requireOrphanHost && !s.dialect().hasPragmas {
			if s.dialect().name != "postgres" {
				return false, fmt.Errorf("%w: atomic orphan release unavailable on this backend", ErrInvalidInput)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				return false, fmt.Errorf("routerstore: begin observed orphan release: %w", err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := configureOrphanRelease(ctx, tx); err != nil {
				return false, err
			}
			found, err := lockObservedReleaseRow(ctx, tx, r.ThreadID, nil)
			if err != nil || !found {
				return false, err
			}
			if err := s.lockOrphanIdentity(ctx, tx); err != nil {
				return false, err
			}
			result, err := updateObservedRelease(ctx, tx, r, nil)
			if err != nil {
				return false, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			if err := tx.Commit(); err != nil {
				return false, fmt.Errorf("routerstore: commit observed orphan release: %w", err)
			}
			return n == 1, nil
		}
		result, err := updateObservedRelease(context.Background(), s.db, r, nil)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		return n == 1, err
	}
	if r.CreateOnly {
		result, err := s.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?) ON CONFLICT(thread_id) DO NOTHING`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
		if err != nil {
			return false, fmt.Errorf("routerstore: insert-only thread: %w", err)
		}
		n, err := result.RowsAffected()
		return n == 1, err
	}
	result, err := s.db.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))`,
		r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
	if err != nil {
		return false, fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count upsert thread %q: %w", r.ThreadID, err)
	}
	return affected == 1, nil
}

type threadSQLExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func configureOrphanRelease(ctx context.Context, tx threadSQLExecer) error {
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '1s'`); err != nil {
		return fmt.Errorf("routerstore: bound orphan identity lock: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '3s'`); err != nil {
		return fmt.Errorf("routerstore: bound orphan release statements: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL idle_in_transaction_session_timeout = '3s'`); err != nil {
		return fmt.Errorf("routerstore: bound idle orphan release transaction: %w", err)
	}
	return nil
}

func lockObservedReleaseRow(ctx context.Context, tx *txHandle, threadID string, scope []string) (bool, error) {
	var id string
	query := `SELECT thread_id FROM threads WHERE thread_id=?`
	args := []any{threadID}
	if scope != nil {
		ph, scopeArgs := scopeInClause(scope)
		query += ` AND agent IN (` + ph + `)`
		args = append(args, scopeArgs...)
	}
	err := tx.QueryRowContext(ctx, query+` FOR UPDATE`, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: lock observed release row: %w", err)
	}
	return true, nil
}

// The row is locked first so a busy thread cannot hold up unrelated token
// mutations. NOWAIT prevents this release from queueing ahead of token writers.
// A lost commit response still has an unknown outcome requiring reconciliation.
func (s *SQLiteStore) lockOrphanIdentity(ctx context.Context, tx threadSQLExecer) error {
	if s.dialect().name != "postgres" {
		return fmt.Errorf("%w: atomic orphan release unavailable on this backend", ErrInvalidInput)
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE host_tokens IN SHARE MODE NOWAIT`); err != nil {
		return fmt.Errorf("routerstore: lock orphan identity: %w", err)
	}
	return nil
}

// updateObservedRelease never inserts. Its full observed-envelope predicate
// is evaluated atomically with the update, including the lane scope if set.
func updateObservedRelease(ctx context.Context, db threadSQLExecer, r ThreadRecord, scope []string) (sql.Result, error) {
	expected := r.ReleaseExpected
	if expected == nil || r.CreateOnly || expected.Status != "quarantined" || len(expected.Payload) == 0 ||
		r.Agent != expected.Agent || (expected.Host != "" && r.Host != "" && r.Host != expected.Host) ||
		(r.Status != "active" && r.Status != "idle" && r.Status != "blocked" && r.Status != "stale-heartbeat") {
		return nil, fmt.Errorf("%w: invalid observed quarantine release", ErrInvalidInput)
	}
	previousTime, previousErr := time.Parse(time.RFC3339Nano, expected.LastSeenAt)
	newTime, newErr := time.Parse(time.RFC3339Nano, r.LastSeenAt)
	if previousErr != nil || newErr != nil || newTime.Before(previousTime) {
		return nil, fmt.Errorf("%w: invalid observed release timestamp", ErrInvalidInput)
	}
	var oldPayload, newPayload struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(expected.Payload, &oldPayload) != nil || json.Unmarshal(r.Payload, &newPayload) != nil ||
		oldPayload.Status != expected.Status || newPayload.Status != r.Status {
		return nil, fmt.Errorf("%w: observed release payload status mismatch", ErrInvalidInput)
	}
	query := `UPDATE threads SET agent=?,status=?,last_seen_at=?,payload=?,host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND agent=? AND status=? AND last_seen_at=? AND host=? AND payload=?`
	// Other lifecycle writes use lexical ordering, so persist the canonical
	// fixed-width UTC representation rather than the caller's RFC3339 spelling.
	canonicalTime := newTime.UTC().Format("2006-01-02T15:04:05.000000000Z")
	if r.requireOrphanHost {
		if !newTime.Equal(previousTime) {
			return nil, fmt.Errorf("%w: orphan release must retain heartbeat time", ErrInvalidInput)
		}
		canonicalTime = expected.LastSeenAt
		// SQLite evaluates this predicate with the row update under its writer
		// lock. Other backends must establish equivalent serialization first.
		query += ` AND NOT EXISTS (SELECT 1 FROM host_tokens WHERE revoked='' AND machine_id!='' AND (host=? OR machine_id=?))`
	}
	args := []any{r.Agent, r.Status, canonicalTime, r.Payload, r.Host, r.Host, r.ThreadID, expected.Agent, expected.Status, expected.LastSeenAt, expected.Host, expected.Payload}
	if r.requireOrphanHost {
		args = append(args, expected.Host, expected.Host)
	}
	if scope != nil {
		ph, scopeArgs := scopeInClause(scope)
		query += ` AND agent IN (` + ph + `)`
		args = append(args, scopeArgs...)
	}
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("routerstore: update observed release %q: %w", r.ThreadID, err)
	}
	return result, nil
}

// ResumeThreadCAS is the sole suspended-to-active transition. Requiring the
// exact suspended row observed by the caller prevents a heartbeat that loaded
// before a concurrent suspend from implicitly resuming the thread.
func (s *SQLiteStore) ResumeThreadCAS(record ThreadRecord, suspendedAt string) error {
	if record.ReleaseExpected != nil {
		return fmt.Errorf("%w: observed release cannot use suspended resume", ErrInvalidInput)
	}
	if err := rejectPrunedThreadInput(record); err != nil {
		return err
	}
	result, err := s.db.Exec(`UPDATE threads
SET agent=?,status=?,last_seen_at=?,payload=?,host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND status='suspended' AND last_seen_at=? AND (host='' OR ?='' OR host=?)`,
		record.Agent, record.Status, record.LastSeenAt, record.Payload, record.Host, record.Host, record.ThreadID, suspendedAt, record.Host, record.Host)
	if err != nil {
		return fmt.Errorf("routerstore: resume thread %q: %w", record.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: count resumed thread %q: %w", record.ThreadID, err)
	}
	if affected != 1 {
		return fmt.Errorf("routerstore: resume thread %q lost suspended-state fence", record.ThreadID)
	}
	return nil
}

// Lane scope on a write (schema v25, round 2): a scoped token's write must refuse an existing row owned
// by an agent outside its scope. A separate pre-check (read the row, then call the plain write) races a
// legitimate concurrent write to that same row between the read and the write — the row can change owner
// in between, and the write proceeds against stale information (SSA PR #1079 review round 2,
// TestSSAConcurrentExistingAgentChange). So the scope check below is part of THIS statement's WHERE
// clause, evaluated atomically with the write by the database itself, exactly like the pre-existing host
// check above. A thread id with no existing row (the INSERT branch) has no owner to protect and is always
// accepted — a new registration, same as the unscoped methods.
func scopeInClause(scope []string) (string, []any) {
	ph := make([]byte, 0, len(scope)*2)
	args := make([]any, len(scope))
	for i, a := range scope {
		if i > 0 {
			ph = append(ph, ',')
		}
		ph = append(ph, '?')
		args[i] = a
	}
	return string(ph), args
}

// scopeViolation runs inside the same transaction as a scoped write that affected 0 rows, to classify
// WHY: an existing row owned outside scope (loud ErrLaneScope refusal), or one of the pre-existing benign
// no-op reasons (closed/suspended/host mismatch/stale heartbeat — silent, matching the unscoped method's
// existing contract). It is read-only and runs AFTER the atomic write attempt already completed, so it
// cannot itself be raced into approving an overwrite — the overwrite already did or didn't happen.
func scopeViolation(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, threadID string, scope map[string]bool) error {
	var agent string
	err := q.QueryRowContext(ctx, `SELECT agent FROM threads WHERE thread_id=?`, threadID).Scan(&agent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // can't happen after a conflict, but not our call to diagnose further
	}
	if err != nil {
		return fmt.Errorf("%w: cannot verify scoped thread owner: %v", ErrLaneScope, err)
	}
	if !scope[agent] {
		return fmt.Errorf("%w: thread %q is owned by %q", ErrLaneScope, threadID, agent)
	}
	return nil // benign: some other existing predicate (status/host/freshness) blocked the write
}

// UpsertThreadsScoped is UpsertThreads with the scope check folded into the write's own predicate (see above).
func (s *SQLiteStore) UpsertThreadsScoped(records []ThreadRecord, scope []string) error {
	for _, r := range records {
		if r.ReleaseExpected != nil {
			return fmt.Errorf("%w: observed release requires single-row CAS", ErrInvalidInput)
		}
	}
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	if len(scope) == 0 {
		return fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin scoped thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	for _, r := range records {
		args := append([]any{r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host}, scopeArgs...)
		res, err := tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))
  AND threads.agent IN (`+ph+`)`, args...)
		if err != nil {
			return fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			if verr := scopeViolation(context.Background(), tx, r.ThreadID, scopeSet); verr != nil {
				return verr
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit scoped thread upsert: %w", err)
	}
	return nil
}

// UpsertThreadCASScoped is UpsertThreadCAS with the scope check folded into the write's own predicate.
func (s *SQLiteStore) UpsertThreadCASScoped(r ThreadRecord, scope []string) (bool, error) {
	if err := rejectPrunedThreadInput(r); err != nil {
		return false, err
	}
	if r.ReleaseExpected != nil && r.requireOrphanHost && !s.dialect().hasPragmas && s.dialect().name != "postgres" {
		return false, fmt.Errorf("%w: atomic orphan release unavailable on this backend", ErrInvalidInput)
	}
	if len(scope) == 0 {
		return false, fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	var tx *txHandle
	var err error
	ctx := context.Background()
	if r.ReleaseExpected != nil && r.requireOrphanHost && !s.dialect().hasPragmas {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		tx, err = s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	} else {
		tx, err = s.db.Begin()
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: begin scoped thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if r.ReleaseExpected != nil && r.requireOrphanHost && !s.dialect().hasPragmas {
		if !scopeSet[r.Agent] {
			return false, ErrLaneScope
		}
		if err := configureOrphanRelease(ctx, tx); err != nil {
			return false, err
		}
		found, err := lockObservedReleaseRow(ctx, tx, r.ThreadID, scope)
		if err != nil {
			return false, err
		}
		if !found {
			return false, scopeViolation(ctx, tx, r.ThreadID, scopeSet)
		}
		if err := s.lockOrphanIdentity(ctx, tx); err != nil {
			return false, err
		}
	}
	ph, scopeArgs := scopeInClause(scope)
	args := append([]any{r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host}, scopeArgs...)
	var result sql.Result
	if r.ReleaseExpected != nil {
		if !scopeSet[r.Agent] {
			return false, ErrLaneScope
		}
		result, err = updateObservedRelease(ctx, tx, r, scope)
	} else if r.CreateOnly {
		if !scopeSet[r.Agent] {
			return false, ErrLaneScope
		}
		result, err = tx.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?) ON CONFLICT(thread_id) DO NOTHING`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
	} else {
		result, err = tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))
  AND threads.agent IN (`+ph+`)`, args...)
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count upsert thread %q: %w", r.ThreadID, err)
	}
	if affected == 0 {
		if verr := scopeViolation(ctx, tx, r.ThreadID, scopeSet); verr != nil {
			return false, verr
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("routerstore: commit scoped thread upsert: %w", err)
	}
	return affected == 1, nil
}

// ResumeThreadCASScoped is ResumeThreadCAS with the scope check folded into the write's own predicate.
func (s *SQLiteStore) ResumeThreadCASScoped(record ThreadRecord, suspendedAt string, scope []string) error {
	if record.ReleaseExpected != nil {
		return fmt.Errorf("%w: observed release cannot use suspended resume", ErrInvalidInput)
	}
	if err := rejectPrunedThreadInput(record); err != nil {
		return err
	}
	if len(scope) == 0 {
		return fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin scoped thread resume: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	args := append([]any{record.Agent, record.Status, record.LastSeenAt, record.Payload, record.Host, record.Host,
		record.ThreadID, suspendedAt, record.Host, record.Host}, scopeArgs...)
	result, err := tx.Exec(`UPDATE threads
SET agent=?,status=?,last_seen_at=?,payload=?,host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND status='suspended' AND last_seen_at=? AND (host='' OR ?='' OR host=?)
  AND agent IN (`+ph+`)`, args...)
	if err != nil {
		return fmt.Errorf("routerstore: resume thread %q: %w", record.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: count resumed thread %q: %w", record.ThreadID, err)
	}
	if affected != 1 {
		if verr := scopeViolation(context.Background(), tx, record.ThreadID, scopeSet); verr != nil {
			return verr
		}
		return fmt.Errorf("routerstore: resume thread %q lost suspended-state fence", record.ThreadID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit scoped thread resume: %w", err)
	}
	return nil
}

// Host ownership (the Rule of Ra, SSA 2026-09-10 r2): every mutation above
// and below carries the caller's host INSIDE its predicate — a row on another
// host is never rewritten, resumed or deleted, and two hosts adopting one
// blank legacy row cannot both win: the first commit sets host, the second
// statement's predicate fails. A blank caller host ('' — a local file store
// with no host identity; the service always stamps the session host) passes
// through unchanged.

const retireThreadSQL = `UPDATE threads SET status='pruned',payload=? WHERE thread_id=? AND status=? AND last_seen_at=? AND (host='' OR ?='' OR host=?) AND status<>'pruned'`

// DeleteThreadCAS retires only the exact ordinary row observed by the pruning
// read on the caller's host. It clears user payload while retaining the primary
// key and authority identity, so a stale INSERT cannot recreate the thread.
// A concurrent heartbeat/status transition makes retirement a safe no-op.
// The existing API name and affected-row contract remain unchanged.
func (s *SQLiteStore) DeleteThreadCAS(threadID, status, lastSeenAt, host string) (bool, error) {
	result, err := s.db.Exec(retireThreadSQL, []byte("{}"), threadID, status, lastSeenAt, host, host)
	if err != nil {
		return false, fmt.Errorf("routerstore: delete thread %q: %w", threadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count deleted thread %q: %w", threadID, err)
	}
	return affected == 1, nil
}

// DeleteThreadCASScoped binds both lane ownership and the observed row identity
// to the retirement statement; an agent reassignment cannot race a preflight check.
func (s *SQLiteStore) DeleteThreadCASScoped(threadID, status, lastSeenAt, host string, scope []string) (bool, error) {
	if len(scope) == 0 {
		return false, ErrLaneScope
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	args := append([]any{[]byte("{}"), threadID, status, lastSeenAt, host, host}, scopeArgs...)
	result, err := tx.Exec(retireThreadSQL+` AND agent IN (`+ph+`)`, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		allowed := make(map[string]bool, len(scope))
		for _, agent := range scope {
			allowed[agent] = true
		}
		if err := scopeViolation(context.Background(), tx, threadID, allowed); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}

// GetThreadRecord returns one thread's full durable record (including its
// payload), or ErrThreadUnknown. This is the bounded own-thread read lifecycle
// verbs (Heartbeat, CloseThread, SuspendThread, ResumeThread) use instead of
// ListThreads: those callers already know the exact thread_id they own, so
// fetching every other thread's full payload to find it was pure relay
// overhead — a live registry returns hundreds of KB for a single-row lookup,
// which large enough to hit relay body-size/timeout ceilings under load.
func (s *SQLiteStore) GetThreadRecord(threadID string) (ThreadRecord, error) {
	return s.GetThreadRecordContext(context.Background(), threadID)
}

// GetThreadRecordContext permits bounded callers to cancel a queued local read.
func (s *SQLiteStore) GetThreadRecordContext(ctx context.Context, threadID string) (ThreadRecord, error) {
	var r ThreadRecord
	err := s.db.QueryRowContext(ctx, `SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE thread_id=? AND status<>'pruned'`, threadID).
		Scan(&r.ThreadID, &r.Agent, &r.Status, &r.LastSeenAt, &r.Payload, &r.Host)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadRecord{}, ErrThreadUnknown
	}
	if err != nil {
		return ThreadRecord{}, fmt.Errorf("routerstore: GetThreadRecord: %w", err)
	}
	return r, nil
}

// ListThreads returns every non-pruned thread payload. ThreadBinding and raw
// migration intentionally retain reserved fence identity.
func (s *SQLiteStore) ListThreads() ([]ThreadRecord, error) {
	return s.listThreads(`status<>'pruned'`)
}

// ListNonTerminalThreads is ListThreads minus closed/reaped rows (router.ThreadStatus.IsTerminal).
func (s *SQLiteStore) ListNonTerminalThreads() ([]ThreadRecord, error) {
	return s.listThreads(`status NOT IN ('pruned','closed','reaped')`)
}

// ListThreadsSince is ListNonTerminalThreads plus closed/reaped rows with last_seen_at >= since. The
// cutoff is normalized to the fixed-width layout last_seen_at is stored in (idx_threads_last_seen), so
// the comparison is lexicographically correct.
func (s *SQLiteStore) ListThreadsSince(since string) ([]ThreadRecord, error) {
	t, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ListThreadsSince: bad cutoff %q: %w", since, err)
	}
	return s.listThreads(`status<>'pruned' AND (status NOT IN ('closed','reaped') OR last_seen_at>=?)`, t.UTC().Format(AudienceTS))
}

func (s *SQLiteStore) listThreads(where string, args ...any) ([]ThreadRecord, error) {
	rows, err := s.db.Query(`SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE `+where+` ORDER BY thread_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("routerstore: list threads: %w", err)
	}
	defer rows.Close()
	var out []ThreadRecord
	for rows.Next() {
		var r ThreadRecord
		if err := rows.Scan(&r.ThreadID, &r.Agent, &r.Status, &r.LastSeenAt, &r.Payload, &r.Host); err != nil {
			return nil, fmt.Errorf("routerstore: scan thread: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("routerstore: iterate threads: %w", err)
	}
	return out, nil
}

// AudienceEntry is one gated call as the Rule of Ra saw it.
type AudienceEntry struct {
	TS        string `json:"ts"`
	Method    string `json:"method"`
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	Host      string `json:"host"`
	ThreadID  string `json:"thread_id"`
	Verdict   string `json:"verdict"` // allowed | would_refuse | refused
	Reason    string `json:"reason,omitempty"`
}

// AudienceTS is the fixed-width UTC timestamp the audience log stores
// (RFC3339Nano is variable-width, so "…:00Z" would sort after "…:00.5Z").
const AudienceTS = "2006-01-02T15:04:05.000000000Z07:00"

// NormalizeAudienceTS renders any RFC3339 instant in the log's fixed width;
// a value that does not parse is returned unchanged.
func NormalizeAudienceTS(ts string) string {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UTC().Format(AudienceTS)
	}
	return ts
}

// RecordAudience appends one gate verdict (ADR-062 20b.3).
func (s *SQLiteStore) RecordAudience(e AudienceEntry) error {
	if e.TS == "" {
		e.TS = s.clock().UTC().Format(AudienceTS)
	} else {
		e.TS = NormalizeAudienceTS(e.TS)
	}
	_, err := s.exec(`INSERT INTO audience_log(ts,method,session_id,agent,host,thread_id,verdict,reason) VALUES(?,?,?,?,?,?,?,?)`,
		e.TS, e.Method, e.SessionID, e.Agent, e.Host, e.ThreadID, e.Verdict, e.Reason)
	if err != nil {
		return fmt.Errorf("routerstore: RecordAudience: %w", err)
	}
	return nil
}

// AudienceReport is the 20b.3 audit, two separate questions:
//
//	(a) history — every gated call since `since` as the gate saw it AT THAT
//	    MOMENT (Gated/Allowed/Failures/ByAgent); the log row is written before
//	    the mutation runs and a write failure refuses the call, so a
//	    mutation without a row does not exist;
//	(b) live coverage — sessions seen since `since`, not revoked, that carry no
//	    thread (Unbound), read from the sessions table, independent of (a).
//
// Recorded is false when the window holds no rows at all: "nothing recorded"
// is not "everything allowed", and the CLI says so. Mode is filled by the
// server (the store does not know the gate mode).
type AudienceReport struct {
	Since    string          `json:"since"`
	Mode     string          `json:"mode,omitempty"`
	Recorded bool            `json:"recorded"`
	Gated    int             `json:"gated"`
	Allowed  int             `json:"allowed"`
	Failures []AudienceEntry `json:"failures"` // would_refuse | refused
	ByAgent  map[string]int  `json:"failures_by_agent"`
	Unbound  []string        `json:"live_sessions_without_thread"` // "agent@host session" — live sessions with no thread
}

// AudienceSince builds the report over audience_log rows with ts >= since
// (fixed-width comparison) and the live session population.
func (s *SQLiteStore) AudienceSince(since string) (AudienceReport, error) {
	// `since` reaches here over the generic remote API, so validate before any
	// slice/query — a malformed value is a normal error, never a panic (SSA
	// 2026-09-10, PR #726 r2 P2).
	t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(since))
	if perr != nil {
		return AudienceReport{}, fmt.Errorf("%w: routerstore: AudienceSince: invalid since %q (want RFC3339): %w", ErrInvalidInput, since, perr)
	}
	t = t.UTC()
	sinceLog := t.Format(AudienceTS) // fixed-width, for the nanosecond audience_log
	// Sessions store last_seen at whole-second RFC3339. A fractional `since`
	// (e.g. 15:00:00.5Z) must EXCLUDE a session at the previous whole second
	// (15:00:00Z is the instant 15:00:00.0, before .5), so ceil the threshold
	// to the next whole second when `since` has a sub-second part.
	sinceSec := t.Truncate(time.Second)
	if t.After(sinceSec) {
		sinceSec = sinceSec.Add(time.Second)
	}
	sinceSess := sinceSec.Format(time.RFC3339)
	rep := AudienceReport{Since: sinceLog, ByAgent: map[string]int{}, Failures: []AudienceEntry{}, Unbound: []string{}}
	// Import outcome records are not registration-gate verdicts. Keep them
	// out of this report's gated-call and unregistered-caller statistics.
	rows, err := s.db.Query(`SELECT ts,method,session_id,agent,host,thread_id,verdict,reason FROM audience_log WHERE ts >= ? AND method <> 'BackfillItem' ORDER BY ts`, sinceLog)
	if err != nil {
		return rep, fmt.Errorf("routerstore: AudienceSince: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e AudienceEntry
		if scanErr := rows.Scan(&e.TS, &e.Method, &e.SessionID, &e.Agent, &e.Host, &e.ThreadID, &e.Verdict, &e.Reason); scanErr != nil {
			return rep, scanErr
		}
		rep.Recorded = true
		rep.Gated++
		if e.Verdict == "allowed" {
			rep.Allowed++
			continue
		}
		rep.Failures = append(rep.Failures, e)
		rep.ByAgent[e.Agent]++
	}
	if rerr := rows.Err(); rerr != nil {
		return rep, rerr
	}
	// (b) live coverage: the session table itself. Session timestamps are
	// RFC3339 (second precision); compare on the same width.
	live, err := s.db.Query(`SELECT session_id,agent,host FROM sessions WHERE revoked='' AND thread_id='' AND last_seen >= ? ORDER BY agent,host,session_id`, sinceSess)
	if err != nil {
		return rep, fmt.Errorf("routerstore: AudienceSince sessions: %w", err)
	}
	defer func() { _ = live.Close() }()
	for live.Next() {
		var id, agent, host string
		if scanErr := live.Scan(&id, &agent, &host); scanErr != nil {
			return rep, scanErr
		}
		rep.Unbound = append(rep.Unbound, agent+"@"+host+" "+id)
	}
	return rep, live.Err()
}
