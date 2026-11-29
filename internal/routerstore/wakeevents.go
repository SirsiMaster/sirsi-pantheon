package routerstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const MaxWakeAttempts = 3

type WakeEvent struct {
	EventID      string `json:"event_id"`
	EventKey     string `json:"event_key"`
	Agent        string `json:"agent"`
	SourceKind   string `json:"source_kind"`
	SourceID     string `json:"source_id"`
	Reason       string `json:"reason"`
	Status       string `json:"status"`
	Attempts     int    `json:"attempts"`
	NextAttempt  string `json:"next_attempt"`
	LeaseToken   string `json:"lease_id,omitempty"`
	LeaseExpires string `json:"lease_expires,omitempty"`
	AckRef       string `json:"ack_ref,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	Created      string `json:"created"`
	Updated      string `json:"updated"`
}

const wakeEventSelect = `SELECT event_id,event_key,agent,source_kind,source_id,reason,status,attempts,next_attempt,lease_token,lease_expires,ack_ref,last_error,created,updated FROM wake_events`

func scanWakeEvent(scanner interface{ Scan(...any) error }) (WakeEvent, error) {
	var e WakeEvent
	err := scanner.Scan(&e.EventID, &e.EventKey, &e.Agent, &e.SourceKind, &e.SourceID, &e.Reason,
		&e.Status, &e.Attempts, &e.NextAttempt, &e.LeaseToken, &e.LeaseExpires,
		&e.AckRef, &e.LastError, &e.Created, &e.Updated)
	return e, err
}

// completedTaskWakePredicate identifies source work that is already durably
// done. This is a nonexecuting exclusion, NOT delivery acknowledgement. Preserve
// the wake row, timestamps, attempts, error and lease evidence byte-for-byte.
func completedTaskWakePredicate(alias string) string {
	return `(` + alias + `.source_kind='ledger_task' AND EXISTS (
 SELECT 1 FROM tasks completed_source WHERE completed_source.agent=` + alias + `.agent
 AND completed_source.task_id=` + alias + `.source_id AND completed_source.status='done'
 AND completed_source.attempts>0 AND TRIM(completed_source.result_ref)<>''
 AND NOT (completed_source.task_id LIKE 'requirement/REQ-%' AND EXISTS (
 SELECT 1 FROM requirements incomplete_requirement WHERE 'requirement/'||incomplete_requirement.req_id=completed_source.task_id
 AND incomplete_requirement.status NOT IN ('satisfied','waived')))))`
}

// An address-only wake cannot establish which task occupied a retired address.
// Leave it untouched and select other work; a separate reconciliation must bind
// any new delivery to the current task identity. Schema 30 has no such view.
// supportedSchemaVersionTx reads and holds the PostgreSQL version fence until
// the operation ends, so a live connection cannot silently use newer schema.
func supportedSchemaVersionTx(tx *txHandle) (int, error) {
	query := `PRAGMA user_version`
	if tx.d.name == "postgres" {
		query = `SELECT version FROM router.schema_version FOR SHARE`
	}
	var version int
	if err := tx.QueryRow(query).Scan(&version); err != nil {
		return 0, fmt.Errorf("routerstore: read schema version: %w", err)
	}
	if version > MaxSupportedSchemaVersion() || (tx.d.name == "postgres" && version != 30 && version != postgresSchemaVersion) {
		return 0, fmt.Errorf("routerstore: schema version %d is not supported by this binary", version)
	}
	return version, nil
}

func retiredTaskWakeExclusion(tx *txHandle) (string, error) {
	version, err := supportedSchemaVersionTx(tx)
	if err != nil {
		return "", err
	}
	if version < 32 {
		return "", nil
	}
	return identityWakeExclusionSQL, nil
}

const identityWakeExclusionSQL = ` AND NOT (wake_events.source_kind='ledger_task' AND (EXISTS (SELECT 1 FROM task_retired_addresses retired WHERE retired.agent=wake_events.agent AND retired.task_id=wake_events.source_id) OR EXISTS (SELECT 1 FROM wake_task_binding b WHERE b.event_id=wake_events.event_id)) AND NOT EXISTS (SELECT 1 FROM wake_task_binding binding JOIN tasks current_task ON current_task.row_identity=binding.row_identity WHERE binding.event_id=wake_events.event_id AND current_task.agent=wake_events.agent AND current_task.task_id=wake_events.source_id))`

// A pending identity-bound wake cannot be delivered while any earlier wake at
// that address still has unresolved delivery custody, including stale bindings.
const pendingBoundWakeExclusionSQL = ` AND NOT (wake_events.source_kind='ledger_task' AND EXISTS (SELECT 1 FROM wake_task_binding b WHERE b.event_id=wake_events.event_id) AND EXISTS (SELECT 1 FROM wake_events held WHERE held.agent=wake_events.agent AND held.source_kind='ledger_task' AND held.source_id=wake_events.source_id AND held.status='leased' AND held.event_id<>wake_events.event_id))`

// ClaimWakeEvent leases the oldest due event. Claiming increments the bounded
// attempt counter; delivery acknowledgment must later point to a real store
// action through AckWakeEvent.
func (s *SQLiteStore) ClaimWakeEvent(ttl time.Duration) (*WakeEvent, error) {
	return s.claimWakeEventFor("", ttl)
}

// ClaimWakeEventFor is the supervisor form: one lane's event cannot consume
// another lane's delivery lease merely because it sorts first globally.
func (s *SQLiteStore) ClaimWakeEventFor(agent string, ttl time.Duration) (*WakeEvent, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, fmt.Errorf("%w: routerstore: wake-event agent is required", ErrInvalidInput)
	}
	return s.claimWakeEventFor(strings.TrimSpace(agent), ttl)
}

func (s *SQLiteStore) claimWakeEventFor(agent string, ttl time.Duration) (*WakeEvent, error) {
	var event *WakeEvent
	err := s.retryWrite(func() error {
		var attemptErr error
		event, attemptErr = s.claimWakeEventForOnce(agent, ttl)
		return attemptErr
	})
	return event, err
}

func (s *SQLiteStore) claimWakeEventForOnce(agent string, ttl time.Duration) (*WakeEvent, error) {
	if ttl <= 0 {
		ttl = time.Minute
	}
	now := s.clock().UTC()
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	retiredExclusion, err := retiredTaskWakeExclusion(tx)
	if err != nil {
		return nil, err
	}
	// Wake scheduling and expiry use the same database time as the lease.
	now, err = s.databaseClockTime(tx)
	if err != nil {
		return nil, err
	}
	// A lane-scoped claim only needs that lane's expired deliveries. Sweeping
	// every lane here can make unrelated claims wait behind an active transfer.
	if _, err = expireWakeLeasesVersionLockedTx(tx, now, agent, s.databaseClockSQL()); err != nil {
		return nil, err
	}
	if retiredExclusion != "" {
		if err := s.ensureReversedTaskWakeTx(tx, agent, now); err != nil {
			return nil, err
		}
	}
	var id, selectedLane string
	query := `SELECT event_id,agent FROM wake_events WHERE status='pending' AND (next_attempt='' OR next_attempt<=?) AND NOT ` + completedTaskWakePredicate("wake_events") + retiredExclusion
	if retiredExclusion != "" {
		query += pendingBoundWakeExclusionSQL
	}
	args := []any{now.Format(time.RFC3339)}
	if agent != "" {
		query += ` AND agent=?`
		args = append(args, agent)
	}
	err = tx.QueryRow(query+` ORDER BY created,event_id LIMIT 1;`, args...).Scan(&id, &selectedLane)
	if errors.Is(err, sql.ErrNoRows) {
		// Expiry is a durable outcome even when no wake is currently eligible.
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("routerstore: commit wake lease expiry: %w", err)
		}
		return nil, ErrNoWork
	}
	if err != nil {
		return nil, err
	}
	// The row trigger's lane try-lock alone runs after UPDATE takes its
	// statement snapshot. Acquire it first, then recheck custody in a new
	// statement snapshot; contention aborts and retryWrite retries the whole tx.
	if tx.d.name == "postgres" && retiredExclusion != "" {
		if _, err := tx.Exec(`SELECT router.bump_task_transfer_lane(?)`, selectedLane); err != nil {
			return nil, err
		}
	}
	// PostgreSQL may wait on a row held by another transaction even after
	// the lane fence. Hold the selected row before sampling the deadline.
	// SQLite's immediate transaction already owns its writer lock.
	if tx.d.name == "postgres" {
		var lockedID string
		if err := tx.QueryRow(`SELECT event_id FROM wake_events WHERE event_id=? FOR UPDATE`, id).Scan(&lockedID); errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoWork
		} else if err != nil {
			return nil, err
		}
	}
	// The database clock defines the lease duration even if the application
	// clock is fast or slow. Sample only after the selected row is locked.
	now, err = s.databaseClockTime(tx)
	if err != nil {
		return nil, err
	}
	expires := now.Add(ttl).Format(time.RFC3339)
	pendingExclusion := ""
	if retiredExclusion != "" {
		pendingExclusion = pendingBoundWakeExclusionSQL
	}
	res, err := tx.Exec(`UPDATE wake_events SET status='leased',attempts=attempts+1,lease_token=?,lease_expires=?,updated=?
		WHERE event_id=? AND status='pending' AND NOT `+completedTaskWakePredicate("wake_events")+retiredExclusion+pendingExclusion+`;`, token, expires, now.Format(time.RFC3339), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrNoWork
	}
	e, err := scanWakeEvent(tx.QueryRow(wakeEventSelect+` WHERE event_id=?;`, id))
	if err != nil {
		return nil, err
	}
	// Do not commit a delivery lease that expired during any later wait.
	deadline, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil {
		return nil, err
	}
	dbNow, err := s.databaseClockTime(tx)
	if err != nil {
		return nil, err
	}
	if !deadline.After(dbNow) {
		return nil, ErrLeaseInvalid
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &e, nil
}

// Mint work for the current dispatchable occupant. Historical reversal is a
// discovery hint, not proof that this row is the historically restored task;
// never attribute or alter the address-only wake.
func (s *SQLiteStore) ensureReversedTaskWakeTx(tx *txHandle, agent string, now time.Time) error {
	legacyToAgent := `json_extract(CASE WHEN json_valid(a.reason) THEN a.reason ELSE '{}' END,'$.to_agent')`
	legacyToTask := `json_extract(CASE WHEN json_valid(a.reason) THEN a.reason ELSE '{}' END,'$.to_task_id')`
	if tx.d.name == "postgres" {
		legacyToAgent = `router.legacy_transfer_json(a.reason)->>'to_agent'`
		legacyToTask = `router.legacy_transfer_json(a.reason)->>'to_task_id'`
	}
	query := `SELECT t.agent,t.task_id,t.row_identity,t.attempts FROM tasks t WHERE t.row_identity<>'' AND ` + dispatchableTaskPredicate("t") + ` AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=t.agent AND r.task_id=t.task_id) AND EXISTS (SELECT 1 FROM task_transfer_legacy_audit a WHERE a.op='alias-transfer-reverse' AND ` + legacyToAgent + `=t.agent AND ` + legacyToTask + `=t.task_id) AND NOT EXISTS (SELECT 1 FROM wake_events oldwake WHERE oldwake.agent=t.agent AND oldwake.source_kind='ledger_task' AND oldwake.source_id=t.task_id AND oldwake.status='leased') AND NOT EXISTS (SELECT 1 FROM wake_events existing WHERE existing.event_key='identity-recovery:'||t.row_identity||':'||t.attempts)`
	args := []any{}
	if agent != "" {
		query += ` AND t.agent=?`
		args = append(args, agent)
	}
	query += ` ORDER BY t.agent,t.task_id LIMIT 1`
	if tx.d.name == "postgres" {
		query += ` FOR UPDATE`
	}
	var lane, id, identity string
	var attempts int
	err := tx.QueryRow(query, args...).Scan(&lane, &id, &identity, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	key := fmt.Sprintf("identity-recovery:%s:%d", identity, attempts)
	eventID, err := randomHex(16)
	if err != nil {
		return err
	}
	// Serialize concurrent creators on the task row/write transaction. Existing
	// event keys (including settled history) are not replaced.
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM wake_events WHERE event_key=?`, key).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO wake_task_binding(event_id,row_identity) VALUES(?,?)`, eventID, identity); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated) VALUES(?,?,?,'ledger_task',?,'current task identity recovery','pending',?,?)`, eventID, key, lane, id, now.Format(time.RFC3339), now.Format(time.RFC3339))
	return err
}

// AckWakeEvent accepts only a non-empty store-action reference (for example a
// router claim ID or task lease ID), never a process heartbeat.
func (s *SQLiteStore) AckWakeEvent(eventID, token, ackRef string) error {
	return s.retryWrite(func() error { return s.ackWakeEventOnce(eventID, token, ackRef) })
}

func (s *SQLiteStore) ackWakeEventOnce(eventID, token, ackRef string) error {
	ackRef = strings.TrimSpace(ackRef)
	if ackRef == "" {
		return fmt.Errorf("%w: routerstore: wake acknowledgment requires a store-action reference", ErrInvalidInput)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	exclusion, err := retiredTaskWakeExclusion(tx)
	if err != nil {
		return err
	}
	// Check that the reference belongs to this wake before acquiring either a
	// lane fence or a potentially unrelated source-row lock. Revalidate after
	// locking because the preliminary read is only a contention filter.
	var preliminaryAgent, preliminaryKind, preliminaryID string
	if tx.d.name == "postgres" {
		if err := tx.QueryRow(`SELECT agent,source_kind,source_id FROM wake_events WHERE event_id=? AND status='leased' AND lease_token=?`+exclusion, eventID, token).Scan(&preliminaryAgent, &preliminaryKind, &preliminaryID); errors.Is(err, sql.ErrNoRows) {
			return ErrLeaseInvalid
		} else if err != nil {
			return err
		}
		if err := s.validateWakeAckRefTx(tx, preliminaryAgent, preliminaryKind, preliminaryID, ackRef); err != nil {
			return err
		}
		if exclusion != "" {
			if _, err := tx.Exec(`SELECT router.bump_task_transfer_lane(?)`, preliminaryAgent); err != nil {
				return err
			}
		}
		// Lock the source before the wake row. The lock also applies to the v30
		// bridge, where the newer lane-fence function is not available.
		parts := strings.Split(ackRef, ":")
		var locked string
		var lockErr error
		switch {
		case len(parts) == 3 && parts[0] == "router-lease":
			lockErr = tx.QueryRow(`SELECT id FROM items WHERE id=? FOR UPDATE`, parts[1]).Scan(&locked)
		case len(parts) == 4 && parts[0] == "task-lease":
			lockErr = tx.QueryRow(`SELECT task_id FROM tasks WHERE agent=? AND task_id=? FOR UPDATE`, parts[1], parts[2]).Scan(&locked)
		case len(parts) == 2 && parts[0] == "requirement-audit":
			// The marker is the store action being acknowledged. Hold it until
			// commit so a clear cannot invalidate the final validation.
			lockErr = tx.QueryRow(`SELECT key FROM state WHERE key=? AND value<>'' FOR UPDATE`, requirementAuditPrefix+parts[1]).Scan(&locked)
		}
		if errors.Is(lockErr, sql.ErrNoRows) {
			return fmt.Errorf("%w: routerstore: wake acknowledgment source changed", ErrInvalidInput)
		}
		if lockErr != nil {
			return lockErr
		}
	}

	lock := ""
	if tx.d.name == "postgres" {
		lock = " FOR UPDATE"
	} else if _, err := tx.Exec(`UPDATE wake_events SET event_id=event_id WHERE 0`); err != nil {
		return err
	}
	var agent, sourceKind, sourceID, expiryText string
	if err := tx.QueryRow(`SELECT agent,source_kind,source_id,lease_expires FROM wake_events
		WHERE event_id=? AND status='leased' AND lease_token=?`+exclusion+lock+`;`, eventID, token).
		Scan(&agent, &sourceKind, &sourceID, &expiryText); errors.Is(err, sql.ErrNoRows) {
		return ErrLeaseInvalid
	} else if err != nil {
		return err
	}
	if tx.d.name == "postgres" && (agent != preliminaryAgent || sourceKind != preliminaryKind || sourceID != preliminaryID) {
		return ErrLeaseInvalid
	}
	if err := s.validateWakeAckRefTx(tx, agent, sourceKind, sourceID, ackRef); err != nil {
		return err
	}
	expires, parseErr := time.Parse(time.RFC3339Nano, expiryText)
	dbNow, clockErr := s.databaseClockTime(tx)
	if clockErr != nil {
		return clockErr
	}
	if parseErr != nil || !expires.After(dbNow) {
		return ErrLeaseInvalid
	}
	nowTime := dbNow
	clockPredicate := `julianday(?)>julianday(` + s.databaseClockSQL() + `)`
	if tx.d.name == "postgres" {
		clockPredicate = `?::timestamptz>(` + s.databaseClockSQL() + `)::timestamptz`
	}
	if exclusion != "" {
		if _, err := tx.Exec(`INSERT INTO wake_legacy_failure_scope(event_id,lease_token) VALUES(?,?)`, eventID, token); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE wake_events SET status='acked',ack_ref=?,lease_token='',lease_expires='',updated=?
		WHERE event_id=? AND status='leased' AND lease_token=? AND lease_expires=? AND `+clockPredicate+`;`, ackRef, nowTime.Format(time.RFC3339), eventID, token, expiryText, expiryText)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLeaseInvalid
	}
	if exclusion != "" {
		if _, err := tx.Exec(`DELETE FROM wake_legacy_failure_scope WHERE event_id=? AND lease_token=?`, eventID, token); err != nil {
			return err
		}
	}
	// The source lease can expire while waiting on the wake update.
	if err := s.validateWakeAckRefTx(tx, agent, sourceKind, sourceID, ackRef); err != nil {
		return err
	}
	dbNow, clockErr = s.databaseClockTime(tx)
	if clockErr != nil {
		return clockErr
	}
	if !expires.After(dbNow) {
		return ErrLeaseInvalid
	}
	return tx.Commit()
}

func (s *SQLiteStore) validateWakeAckRefTx(tx *txHandle, agent, sourceKind, sourceID, ref string) error {
	parts := strings.Split(ref, ":")
	var expiry string
	var err error
	switch {
	case len(parts) == 3 && parts[0] == "router-lease" && sourceKind == "router_item" && sourceID == parts[1]:
		err = tx.QueryRow(`SELECT lease_expires FROM items WHERE id=? AND to_agent=? AND lease_token=? AND status IN ('claimed','working');`, parts[1], agent, parts[2]).Scan(&expiry)
	case len(parts) == 3 && parts[0] == "router-lease" && sourceKind == "lane" && sourceID == agent:
		err = tx.QueryRow(`SELECT lease_expires FROM items WHERE id=? AND to_agent=? AND lease_token=? AND status IN ('claimed','working');`, parts[1], agent, parts[2]).Scan(&expiry)
	case len(parts) == 4 && parts[0] == "task-lease" && parts[1] == agent && ((sourceKind == "ledger_task" && sourceID == parts[2]) || (sourceKind == "requirement" && "requirement/"+sourceID == parts[2]) || (sourceKind == "lane" && sourceID == agent)):
		err = tx.QueryRow(`SELECT lease_expires FROM tasks WHERE agent=? AND task_id=? AND lease_token=? AND status='in-progress';`, parts[1], parts[2], parts[3]).Scan(&expiry)
	case len(parts) == 2 && parts[0] == "requirement-audit" && sourceKind == "requirement_audit" && sourceID == parts[1] && agent == parts[1]:
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM state WHERE key=? AND value<>'';`, requirementAuditPrefix+parts[1]).Scan(&n); err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
	default:
		return fmt.Errorf("%w: routerstore: wake acknowledgment reference %q does not resolve to a real store action", ErrInvalidInput, ref)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		deadline, parseErr := time.Parse(time.RFC3339Nano, expiry)
		dbNow, clockErr := s.databaseClockTime(tx)
		if clockErr != nil {
			return clockErr
		}
		if parseErr == nil && deadline.After(dbNow) {
			return nil
		}
	}
	return fmt.Errorf("%w: routerstore: wake acknowledgment reference %q does not resolve to a live store action", ErrInvalidInput, ref)
}

// expireWakeLeasesTx treats delivery without a real store acknowledgment as a
// failed wake attempt. A successful process invocation is not success: after
// MaxWakeAttempts silent expiries the event terminally fails and must be
// escalated instead of being retried forever.
func expireWakeLeasesTx(tx *txHandle, now time.Time, agent string) (sql.Result, error) {
	_, err := retiredTaskWakeExclusion(tx)
	if err != nil {
		return nil, err
	}
	clockSQL := `strftime('%Y-%m-%dT%H:%M:%SZ','now')`
	if tx.d.name == "postgres" {
		clockSQL = `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`
	}
	return expireWakeLeasesVersionLockedTx(tx, now, agent, clockSQL)
}

func (s *SQLiteStore) expireWakeLeasesTx(tx *txHandle, now time.Time, agent string) (sql.Result, error) {
	if _, err := retiredTaskWakeExclusion(tx); err != nil {
		return nil, err
	}
	return expireWakeLeasesVersionLockedTx(tx, now, agent, s.databaseClockSQL())
}

type wakeExpiryResult int64

func (r wakeExpiryResult) LastInsertId() (int64, error) { return 0, errors.New("not supported") }
func (r wakeExpiryResult) RowsAffected() (int64, error) { return int64(r), nil }

func expireWakeLeasesVersionLockedTx(tx *txHandle, now time.Time, agent, dbClock string) (sql.Result, error) {
	// TEXT expiry values are RFC3339 instants, not lexicographically ordered
	// strings. Malformed legacy values are unknown custody and remain untouched.
	var dbText string
	if err := tx.QueryRow(`SELECT ` + dbClock).Scan(&dbText); err != nil {
		return nil, err
	}
	dbNow, err := time.Parse(time.RFC3339, dbText)
	if err != nil {
		return nil, err
	}
	q := `SELECT event_id,lease_token,lease_expires FROM wake_events WHERE status='leased' AND lease_expires<>'' AND NOT ` + completedTaskWakePredicate("wake_events")
	var args []any
	if strings.TrimSpace(agent) != "" {
		q += ` AND agent=?`
		args = append(args, strings.TrimSpace(agent))
	}
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	type candidate struct{ id, token, expires string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.token, &c.expires); err != nil {
			_ = rows.Close()
			return nil, err
		}
		expires, err := time.Parse(time.RFC3339Nano, c.expires)
		if err == nil && !expires.After(now) && !expires.After(dbNow) {
			candidates = append(candidates, c)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var affected int64
	nowText := now.UTC().Format(time.RFC3339)
	for _, c := range candidates {
		result, err := tx.Exec(`UPDATE wake_events SET status=CASE WHEN attempts>=? THEN 'terminal_failed' ELSE 'pending' END,
   next_attempt=CASE WHEN attempts>=? THEN '' ELSE ? END,last_error='wake lease expired without a store acknowledgment',
   lease_token='',lease_expires='',updated=? WHERE event_id=? AND status='leased' AND lease_token=? AND lease_expires=? AND NOT `+completedTaskWakePredicate("wake_events"), MaxWakeAttempts, MaxWakeAttempts, nowText, nowText, c.id, c.token, c.expires)
		if err != nil {
			return nil, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		affected += n
	}
	return wakeExpiryResult(affected), nil
}

// FailWakeEvent schedules bounded exponential retry. The third failure is a
// durable terminal escalation state for reconciliation/Horus.
func (s *SQLiteStore) FailWakeEvent(eventID, token, failure string) error {
	return s.retryWrite(func() error { return s.failWakeEventOnce(eventID, token, failure) })
}

func (s *SQLiteStore) failWakeEventOnce(eventID, token, failure string) error {
	now := s.clock().UTC()
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	version, err := supportedSchemaVersionTx(tx)
	if err != nil {
		return err
	}
	lock := ""
	if tx.d.name == "postgres" {
		lock = " FOR UPDATE"
	} else if _, err := tx.Exec(`UPDATE wake_events SET event_id=event_id WHERE 0`); err != nil {
		return err
	}
	var attempts int
	var expiryText string
	err = tx.QueryRow(`SELECT attempts,lease_expires FROM wake_events WHERE event_id=? AND status='leased' AND lease_token=? AND NOT `+completedTaskWakePredicate("wake_events")+lock+`;`, eventID, token).Scan(&attempts, &expiryText)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLeaseInvalid
	}
	if err != nil {
		return err
	}
	expires, parseErr := time.Parse(time.RFC3339Nano, expiryText)
	dbNow, clockErr := s.databaseClockTime(tx)
	if clockErr != nil {
		return clockErr
	}
	if parseErr != nil || !expires.After(dbNow) {
		return ErrLeaseInvalid
	}
	now = dbNow
	clockPredicate := `julianday(?)>julianday(` + s.databaseClockSQL() + `)`
	if tx.d.name == "postgres" {
		clockPredicate = `?::timestamptz>(` + s.databaseClockSQL() + `)::timestamptz`
	}
	status, next := "pending", now.Add(time.Duration(1<<uint(attempts-1))*time.Minute).Format(time.RFC3339)
	if attempts >= MaxWakeAttempts {
		status, next = "terminal_failed", ""
	}
	if version >= 32 {
		if _, err := tx.Exec(`INSERT INTO wake_legacy_failure_scope(event_id,lease_token) VALUES(?,?)`, eventID, token); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE wake_events SET status=?,next_attempt=?,last_error=?,lease_token='',lease_expires='',updated=? WHERE event_id=? AND status='leased' AND lease_token=? AND lease_expires=? AND `+clockPredicate+` AND NOT `+completedTaskWakePredicate("wake_events")+`;`,
		status, next, strings.TrimSpace(failure), now.Format(time.RFC3339), eventID, token, expiryText, expiryText)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLeaseInvalid
	}
	if version >= 32 {
		if _, err := tx.Exec(`DELETE FROM wake_legacy_failure_scope WHERE event_id=? AND lease_token=?`, eventID, token); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLiteStore) ListWakeEvents(agent string) ([]WakeEvent, error) {
	query := wakeEventSelect
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(agent) == "" {
		rows, err = s.db.Query(query + ` ORDER BY created,event_id;`)
	} else {
		rows, err = s.db.Query(query+` WHERE agent=? ORDER BY created,event_id;`, agent)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WakeEvent
	for rows.Next() {
		e, scanErr := scanWakeEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
