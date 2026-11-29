package routerstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// TaskLease is executable ownership of one ledger task. Agent identifies the
// lane; Worker identifies the concrete worker; ThreadID binds the claim to the
// durable conversation/task surface that must acknowledge wake delivery.
type TaskLease struct {
	Agent    string    `json:"agent"`
	TaskID   string    `json:"task_id"`
	Worker   string    `json:"worker"`
	ThreadID string    `json:"thread_id"`
	Token    string    `json:"lease_id"`
	Expires  time.Time `json:"expires"`
	Attempt  int       `json:"attempt"`
}

const taskLeaseFence = ` AND lease_token=? AND lease_expires>? AND status='in-progress'`

// ClaimNextTask atomically reclaims expired claims and leases the oldest
// actionable task. Blocked and done tasks never enter the claim path.
func (s *SQLiteStore) ClaimNextTask(agent, worker, threadID string, ttl time.Duration) (*TaskLease, error) {
	return s.claimTask(agent, "", worker, threadID, ttl)
}

// ClaimTask atomically leases one exact actionable task. It applies the same
// expiry reconciliation, dependency, retry, contention, and TTL fences as
// ClaimNextTask; taskID changes selection only, never eligibility.
func (s *SQLiteStore) ClaimTask(agent, taskID, worker, threadID string, ttl time.Duration) (*TaskLease, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, fmt.Errorf("%w: routerstore: exact task claim requires task id", ErrInvalidInput)
	}
	return s.claimTask(agent, taskID, worker, threadID, ttl)
}

func (s *SQLiteStore) claimTask(agent, exactTaskID, worker, threadID string, ttl time.Duration) (*TaskLease, error) {
	return s.claimTaskSession(agent, exactTaskID, worker, threadID, "", ttl)
}

// claimTaskSession is server-internal, not a reflected Store RPC. A remote
// authenticated claim commits its exact session owner with its executable lease.
// Local injected callers retain the existing sessionless path.
func (s *SQLiteStore) claimTaskSession(agent, exactTaskID, worker, threadID, session string, ttl time.Duration) (*TaskLease, error) {
	var lease *TaskLease
	err := s.retryWrite(func() error {
		var attemptErr error
		lease, attemptErr = s.claimTaskSessionOnce(agent, exactTaskID, worker, threadID, session, ttl)
		return attemptErr
	})
	return lease, err
}

func (s *SQLiteStore) claimTaskSessionOnce(agent, exactTaskID, worker, threadID, session string, ttl time.Duration) (*TaskLease, error) {
	agent = strings.TrimSpace(agent)
	worker = strings.TrimSpace(worker)
	threadID = strings.TrimSpace(threadID)
	if agent == "" || worker == "" || threadID == "" {
		return nil, fmt.Errorf("%w: routerstore: task claim requires agent, worker, and thread id", ErrInvalidInput)
	}
	var err error
	ttl, err = boundedLeaseTTL(ttl)
	if err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	now := s.clock().UTC()
	tx, err := s.beginImmediate()
	if err != nil {
		return nil, fmt.Errorf("routerstore: task claim begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	retiredWakeExclusion, err := retiredTaskWakeExclusion(tx)
	if err != nil {
		return nil, err
	}
	if err = s.laneClaimGateTx(tx, agent); err != nil {
		return nil, err
	}

	// Expiry is a failed execution attempt, not an ownership cleanup. Exhausted
	// crash loops are made visibly blocked instead of being reclaimed forever.
	if _, err = tx.Exec(`UPDATE tasks SET
		status=CASE WHEN attempts>=? THEN 'blocked' ELSE status END,
		failure_reason=CASE WHEN attempts>=? THEN 'task lease attempts exhausted after expiry without completion' ELSE failure_reason END,
		lease_token='',lease_expires='',claimed_by='',thread_id='',updated=?
		WHERE agent=? AND lease_token<>'' AND lease_expires<>'' AND `+transferExpiryPredicate(tx, "lease_expires", s.databaseClockSQL())+` AND status='in-progress';`,
		MaxRetriesPerItem, MaxRetriesPerItem, now.Format(time.RFC3339), agent, now.Format(time.RFC3339)); err != nil {
		return nil, fmt.Errorf("routerstore: reclaim task leases: %w", err)
	}

	// Lease poison repair. Only an in-progress row may hold a lease, but that
	// invariant had no enforcer, and the reclaim above cannot fix a violation
	// because its own WHERE clause assumes it holds: a non-active row carrying a
	// lease_token is excluded from reclaim AND from claimableTaskPredicate, so it
	// becomes permanently unclaimable — claim-id returns ErrNoWork while
	// renew/release reject the stale token. Observed in production on schema v15
	// (pantheon-serialized-binary-installer, lease 038b5d77…, expiry
	// 2026-08-06T07:40:25Z, reconciled blocked -> pending with ownership retained).
	//
	// Clearing here rather than shipping an operator repair command means every
	// claim pass self-heals; there is no poisoned state an operator must go into
	// SQLite to fix. Status is deliberately NOT changed — the row keeps whatever
	// disposition reconciliation gave it, so ledger history is not falsified.
	if _, err = tx.Exec(`UPDATE tasks SET
		lease_token='',lease_expires='',claimed_by='',thread_id='',updated=?
		WHERE agent=? AND status<>'in-progress'
		  AND (lease_token<>'' OR lease_expires<>'' OR claimed_by<>'' OR thread_id<>'');`,
		now.Format(time.RFC3339), agent); err != nil {
		return nil, fmt.Errorf("routerstore: clear non-active task leases: %w", err)
	}

	var taskID string
	selectQuery := `SELECT t.task_id FROM tasks t
		WHERE t.agent=? AND ` + claimableTaskPredicate("t") + ` AND t.attempts<?`
	selectArgs := []any{agent, MaxRetriesPerItem}
	if exactTaskID != "" {
		selectQuery += ` AND t.task_id=?`
		selectArgs = append(selectArgs, exactTaskID)
	}
	selectQuery += ` ORDER BY t.created,t.task_id LIMIT 1`
	if s.dialect().name == "postgres" {
		selectQuery += ` FOR UPDATE`
	}
	selectQuery += `;`
	err = tx.QueryRow(selectQuery, selectArgs...).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("routerstore: commit task expiry reconciliation: %w", commitErr)
		}
		return nil, ErrNoClaimableTask
	}
	if err != nil {
		return nil, fmt.Errorf("routerstore: select task claim: %w", err)
	}
	// Selection and writer/row locking can wait; start the lease only after
	// that wait and refuse to commit an already expired proposed deadline.
	now = s.clock().UTC()
	databaseTime, err := s.databaseClockTime(tx)
	if err != nil {
		return nil, err
	}
	expires := databaseTime.Add(ttl)
	res, err := tx.Exec(`UPDATE tasks AS t SET status='in-progress',claimed_by=?,thread_id=?,lease_token=?,lease_expires=?,attempts=attempts+1,updated=?,first_claimed_at=CASE WHEN first_claimed_at='' THEN ? ELSE first_claimed_at END
		WHERE agent=? AND task_id=? AND `+claimableTaskPredicate("t")+` AND ?>`+s.databaseClockSQL()+`;`,
		worker, threadID, token, expires.Format(time.RFC3339), now.Format(time.RFC3339), now.Format(time.RFC3339), agent, taskID, expires.Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("routerstore: claim task: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrNoClaimableTask
	}
	if session != "" {
		bound, bindErr := tx.Exec(`INSERT INTO lease_sessions(kind,key,session)
			SELECT 'task',?,session_id FROM sessions WHERE session_id=? AND agent=? AND thread_id=? AND revoked=''
			ON CONFLICT(kind,key) DO UPDATE SET session=excluded.session`, agent+"/"+taskID, session, agent, threadID)
		if bindErr != nil {
			return nil, fmt.Errorf("routerstore: bind authenticated task lease: %w", bindErr)
		}
		if n, bindErr := bound.RowsAffected(); bindErr != nil || n != 1 {
			return nil, ErrSessionUnknown
		}
	}
	// Direct authenticated claims do not require a supervisor wake lease. The
	// successful executable fence is delivery evidence for this exact source.
	// Keep it in this transaction so an ACK failure rolls the task claim back;
	// never rewrite another source, an existing ACK or terminal failure history.
	if _, err = tx.Exec(`UPDATE wake_events SET status='acked',ack_ref=?,
		lease_token='',lease_expires='',updated=?
		WHERE agent=? AND source_kind='ledger_task' AND source_id=?
		AND status IN ('pending','leased')`+retiredWakeExclusion+`;`,
		"task-lease:"+agent+":"+taskID+":"+token, now.Format(time.RFC3339), agent, taskID); err != nil {
		return nil, fmt.Errorf("routerstore: acknowledge exact task wake: %w", err)
	}
	var attempt int
	if err = tx.QueryRow(`SELECT attempts FROM tasks WHERE agent=? AND task_id=?;`, agent, taskID).Scan(&attempt); err != nil {
		return nil, fmt.Errorf("routerstore: read task attempt: %w", err)
	}
	// Session binding or wake acknowledgement can wait after the claim update.
	// Do not commit their side effects if that wait consumed the lease.
	var stillLive int
	if err := tx.QueryRow(`SELECT count(*) FROM tasks WHERE agent=? AND task_id=? AND status='in-progress' AND lease_token=? AND lease_expires>`+s.databaseClockSQL(), agent, taskID, token).Scan(&stillLive); err != nil {
		return nil, fmt.Errorf("routerstore: verify task claim deadline: %w", err)
	}
	if stillLive != 1 {
		return nil, ErrLeaseInvalid
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("routerstore: task claim commit: %w", err)
	}
	return &TaskLease{Agent: agent, TaskID: taskID, Worker: worker, ThreadID: threadID, Token: token, Expires: expires, Attempt: attempt}, nil
}

// lockTaskLeaseRow holds the authoritative row across clock sampling and the
// fenced update; SQLite acquires its writer lock before the read.
func (s *SQLiteStore) lockTaskLeaseRow(tx *txHandle, agent, taskID string) error {
	if s.dialect().name == "postgres" {
		var id string
		if err := tx.QueryRow(`SELECT task_id FROM tasks WHERE agent=? AND task_id=? FOR UPDATE`, agent, taskID).Scan(&id); errors.Is(err, sql.ErrNoRows) {
			return ErrLeaseInvalid
		} else if err != nil {
			return fmt.Errorf("routerstore: lock task: %w", err)
		}
	} else if _, err := tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0`); err != nil {
		return fmt.Errorf("routerstore: lock task writer: %w", err)
	}
	return nil
}

// RenewTaskLease heartbeats executable ownership. It is a store mutation, so
// supervisors can distinguish work acknowledgment from session liveness.
func (s *SQLiteStore) RenewTaskLease(agent, taskID, token string, ttl time.Duration) error {
	return s.retryWrite(func() error { return s.renewTaskLeaseOnce(agent, taskID, token, ttl) })
}

func (s *SQLiteStore) renewTaskLeaseOnce(agent, taskID, token string, ttl time.Duration) error {
	ttl, err := boundedLeaseTTL(ttl)
	if err != nil {
		return err
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockTaskLeaseRow(tx, agent, taskID); err != nil {
		return err
	}
	now := s.clock().UTC()
	databaseTime, err := s.databaseClockTime(tx)
	if err != nil {
		return err
	}
	expires := databaseTime.Add(ttl).Format(time.RFC3339)
	dbNow := s.databaseClockSQL()
	res, err := tx.Exec(`UPDATE tasks SET lease_expires=?,updated=? WHERE agent=? AND task_id=?`+taskLeaseFence+` AND lease_expires>`+dbNow+` AND ?>`+dbNow, expires, now.Format(time.RFC3339), agent, taskID, token, now.Format(time.RFC3339), expires)
	if err != nil {
		return fmt.Errorf("routerstore: renew task lease: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrLeaseInvalid
	}
	return tx.Commit()
}

// CompleteTaskLease completes the task under the live fence, and only on a
// receipt the router verifies itself (receipts.go). Free text is refused.
func (s *SQLiteStore) CompleteTaskLease(agent, taskID, token, resultRef string) error {
	if strings.TrimSpace(resultRef) == "" {
		return fmt.Errorf("%w: routerstore: task completion receipt is required (%s)", ErrInvalidInput, receipts)
	}
	now := s.clock().UTC()
	receipt, err := s.verifyReceipt(agent, resultRef, now)
	if err != nil {
		return err
	}
	err = s.completeTaskLeaseTx(agent, taskID, token, receipt, false)
	var used *receiptUsedError
	if receipt.Kind != "pr" || !errors.As(err, &used) {
		return err
	}
	// The PR receipt is already another task's. The network check runs outside
	// any transaction; the retry re-takes the fence and the receipt lock, so
	// concurrent completions stay serialized.
	if nerr := prNamesTask(receipt.Value, taskID); nerr != nil {
		return &receiptUsedError{used.msg + "; shared use refused: " + nerr.Error()}
	}
	receipt.Reason = "shared: merged PR description names task " + taskID
	return s.completeTaskLeaseTx(agent, taskID, token, receipt, true)
}

func (s *SQLiteStore) completeTaskLeaseTx(agent, taskID, token string, receipt Receipt, reuseOK bool) error {
	return s.retryWrite(func() error {
		return s.completeTaskLeaseTxOnce(agent, taskID, token, receipt, s.clock().UTC(), reuseOK)
	})
}

func (s *SQLiteStore) completeTaskLeaseTxOnce(agent, taskID, token string, receipt Receipt, now time.Time, reuseOK bool) error {
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect().name == "postgres" {
		// Fence the v30 bridge against the schema upgrade.
		var version int
		if err := tx.QueryRow(`SELECT version FROM router.schema_version WHERE singleton FOR SHARE`).Scan(&version); err != nil {
			return fmt.Errorf("routerstore: completion schema: %w", err)
		}
		if version != 30 && version != postgresSchemaVersion {
			return fmt.Errorf("routerstore: completion schema version %d is not supported by this binary", version)
		}
		if version == postgresSchemaVersion {
			var isolation string
			if err := tx.QueryRow(`SELECT current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
				return err
			}
			if isolation != "read committed" {
				return fmt.Errorf("routerstore: completion requires read committed isolation, got %q", isolation)
			}
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock_shared(hashtextextended('sirsi-receipt-epoch',782342))`); err != nil {
				return err
			}
			if err := s.lockTaskLeaseRow(tx, agent, taskID); err != nil {
				return err
			}
			now = s.clock().UTC()
			var live bool
			if err := tx.QueryRow(`SELECT lease_token=? AND status='in-progress' AND lease_expires>? AND lease_expires>to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM tasks WHERE agent=? AND task_id=?`, token, now.Format(time.RFC3339), agent, taskID).Scan(&live); err != nil {
				return err
			}
			if !live {
				return ErrLeaseInvalid
			}
			if err := s.checkReceiptUniqueTx(tx, agent, taskID, receipt, reuseOK); err != nil {
				return err
			}
			payload, err := json.Marshal(receipt)
			if err != nil {
				return err
			}
			var result string
			if err := tx.QueryRow(`SELECT router.complete_task_with_bound_receipt(?,?,?,?,?,?,?)`, agent, taskID, token, s.clock().UTC().Format(time.RFC3339), receipt.String(), string(payload), reuseOK).Scan(&result); err != nil {
				return fmt.Errorf("routerstore: bound completion: %w", err)
			}
			switch result {
			case "lease-invalid":
				return ErrLeaseInvalid
			case "done":
				return tx.Commit()
			default:
				return fmt.Errorf("routerstore: unexpected bound completion result %q", result)
			}
		}
	}
	// A transaction or a row update can wait behind another writer. Reject a
	// lease that expired during that wait using the database's current clock,
	// in addition to the caller's clock; do not bind evidence to an expired lease.
	if err := s.lockTaskLeaseRow(tx, agent, taskID); err != nil {
		return err
	}
	now = s.clock().UTC()
	dbNow := s.databaseClockSQL()
	res, err := tx.Exec(`UPDATE tasks SET status='done',result_ref=?,lease_token='',lease_expires='',claimed_by='',thread_id='',updated=? WHERE agent=? AND task_id=?`+taskLeaseFence+` AND lease_expires>`+dbNow+`;`,
		receipt.String(), now.Format(time.RFC3339), agent, taskID, token, now.Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("routerstore: task lease update: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLeaseInvalid
	}
	if err = s.putReceiptTx(tx, agent, taskID, receipt, reuseOK); err != nil {
		return err
	}
	return tx.Commit()
}

// ReleaseTaskLease returns a live task to pending after a recoverable failure.
// The attempt counter is retained and the reason is recorded in failure_reason;
// blocked_by remains reserved exclusively for dependency identity.
func (s *SQLiteStore) ReleaseTaskLease(agent, taskID, token, reason string) error {
	return s.retryWrite(func() error { return s.releaseTaskLeaseOnce(agent, taskID, token, reason) })
}

func (s *SQLiteStore) releaseTaskLeaseOnce(agent, taskID, token, reason string) error {
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockTaskLeaseRow(tx, agent, taskID); err != nil {
		return err
	}
	now := s.clock().UTC()
	var attempts int
	err = tx.QueryRow(`SELECT attempts FROM tasks WHERE agent=? AND task_id=?`+taskLeaseFence, agent, taskID, token, now.Format(time.RFC3339)).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLeaseInvalid
	}
	if err != nil {
		return err
	}
	status, failureReason := "pending", strings.TrimSpace(reason)
	if attempts >= MaxRetriesPerItem {
		status, failureReason = "blocked", "task lease attempts exhausted: "+strings.TrimSpace(reason)
	}
	res, err := tx.Exec(`UPDATE tasks SET status=?,failure_reason=?,lease_token='',lease_expires='',claimed_by='',thread_id='',updated=? WHERE agent=? AND task_id=?`+taskLeaseFence+` AND lease_expires>`+s.databaseClockSQL(), status, failureReason, now.Format(time.RFC3339), agent, taskID, token, now.Format(time.RFC3339))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrLeaseInvalid
	}
	return tx.Commit()
}

// ExpiredLeaseReclaim is what one reclaim pass found and changed.
type ExpiredLeaseReclaim struct {
	Agent        string `json:"agent"`
	TaskID       string `json:"task_id"`
	AttemptsUsed int    `json:"attempts"`
	Blocked      bool   `json:"blocked"`
}

// ReclaimExpiredTaskLeases runs the same expiry reconciliation ClaimTask
// already applies per-agent as a side effect of that agent claiming — but
// across every agent's queue, not just the caller's own. Without this, a
// task orphaned by a session that claimed it and never returned (crashed,
// hit a session boundary, lost its lease token) stays lease-held and
// unclaimable until that exact agent happens to call claim again — every
// OTHER agent's queue self-heals on its own next claim, but a queue nobody
// is actively driving never gets the chance. Non-destructive: it only clears
// lease ownership pointers (lease_token, lease_expires, claimed_by,
// thread_id); status is left untouched except the same attempts-exhausted
// case ClaimTask already handles (flip to blocked, never silently reclaimed
// forever). dryRun reports what WOULD change without writing.
func (s *SQLiteStore) ReclaimExpiredTaskLeases(dryRun bool) ([]ExpiredLeaseReclaim, error) {
	if dryRun {
		return s.reclaimExpiredTaskLeasesOnce(true)
	}
	var reclaimed []ExpiredLeaseReclaim
	err := s.retryWrite(func() error {
		var attemptErr error
		reclaimed, attemptErr = s.reclaimExpiredTaskLeasesOnce(false)
		return attemptErr
	})
	return reclaimed, err
}

func (s *SQLiteStore) reclaimExpiredTaskLeasesOnce(dryRun bool) ([]ExpiredLeaseReclaim, error) {
	return s.reclaimExpiredTaskLeasesAt(dryRun, s.clock().UTC())
}

func (s *SQLiteStore) reclaimExpiredTaskLeasesAt(dryRun bool, now time.Time) ([]ExpiredLeaseReclaim, error) {
	var rows *sql.Rows
	var tx *txHandle
	var err error
	if dryRun {
		rows, err = s.db.Query(`SELECT agent,task_id,attempts FROM tasks
			WHERE lease_token<>'' AND lease_expires<>'' AND `+expiryPredicate(s.dialect(), "lease_expires", s.databaseClockSQL())+` AND status='in-progress'
			ORDER BY agent,task_id;`, now.Format(time.RFC3339))
	} else {
		tx, err = s.beginImmediate()
		if err != nil {
			return nil, fmt.Errorf("routerstore: reclaim expired task leases begin: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		rows, err = tx.Query(`UPDATE tasks SET
			status=CASE WHEN attempts>=? THEN 'blocked' ELSE status END,
			failure_reason=CASE WHEN attempts>=? THEN 'task lease attempts exhausted after expiry without completion' ELSE failure_reason END,
			lease_token='',lease_expires='',claimed_by='',thread_id='',updated=?
			WHERE lease_token<>'' AND lease_expires<>'' AND `+expiryPredicate(s.dialect(), "lease_expires", s.databaseClockSQL())+` AND status='in-progress'
			RETURNING agent,task_id,attempts;`, MaxRetriesPerItem, MaxRetriesPerItem, now.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if err != nil {
		return nil, fmt.Errorf("routerstore: find expired task leases: %w", err)
	}
	var found []ExpiredLeaseReclaim
	for rows.Next() {
		var r ExpiredLeaseReclaim
		if scanErr := rows.Scan(&r.Agent, &r.TaskID, &r.AttemptsUsed); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("routerstore: scan expired task lease: %w", scanErr)
		}
		r.Blocked = r.AttemptsUsed >= MaxRetriesPerItem
		found = append(found, r)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, rowsErr
	}
	rows.Close()
	if dryRun {
		return found, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("routerstore: reclaim expired task leases commit: %w", err)
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].Agent != found[j].Agent {
			return found[i].Agent < found[j].Agent
		}
		return found[i].TaskID < found[j].TaskID
	})
	return found, nil
}

// ResetTaskAttempts is the operator's deliberate re-arm of one task after the
// cause of its retry-ceiling exhaustion is fixed. Mirrors ResetBreaker
// (breaker.go): a row at attempts>=MaxRetriesPerItem is otherwise recoverable
// only by a hand UPDATE against the store, the same gap breaker-no-operator-path
// found for tripped sender domains.
//
// Zeroes attempts, clears any lease remnants, and — ONLY when status is
// 'blocked' AND blocked_by is empty — restores status to 'pending'. That
// guard matters: ClaimTask/ReclaimExpiredTaskLeases flip a row to 'blocked'
// purely as the side effect of attempts exhaustion (tasklease.go:197-198,
// 260-261), so undoing exhaustion means undoing that flip too, in the same
// operator action — a two-step reset (attempts here, status via a separate
// `task update --status pending`) is exactly the kind of thing an operator
// forgets the second half of. A row 'blocked' for a REAL reason (blocked_by
// set, i.e. waiting on a dependency) is left alone: attempts exhaustion did
// not cause that block, so this verb has no business clearing it.
func (s *SQLiteStore) ResetTaskAttempts(agent, taskID string) error {
	if strings.TrimSpace(agent) == "" || strings.TrimSpace(taskID) == "" {
		return fmt.Errorf("%w: routerstore: ResetTaskAttempts: agent and task-id are required", ErrInvalidInput)
	}
	res, err := s.exec(`UPDATE tasks SET attempts=0, failure_reason='', lease_token='', lease_expires='', claimed_by='', thread_id='',
		status=CASE WHEN status='blocked' AND (blocked_by IS NULL OR trim(blocked_by)='') THEN 'pending' ELSE status END
		WHERE agent=? AND task_id=?;`, agent, taskID)
	if err != nil {
		return fmt.Errorf("routerstore: ResetTaskAttempts %s/%s: %w", agent, taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
