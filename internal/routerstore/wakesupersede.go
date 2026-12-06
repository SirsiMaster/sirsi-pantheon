package routerstore

import "time"

// supersedeBatch bounds each relabel statement so one reconcile pass never
// holds a long lock on a large backlog; the remainder drains on later passes.
const supersedeBatch = 5000

// supersedeStaleWakesTx relabels `pending` wake rows whose reason to exist is
// already gone to status `superseded` (ack_ref names why). Rows are NEVER
// deleted, leased rows are never touched, and only pending rows for the given
// agent move. It exists because wakes are minted by triggers on many
// transitions but leave `pending` only when the supervisor leases them or a
// direct claim acks them: an item closed or acknowledged by its recipient with
// no supervisor lease otherwise leaves its wake pending forever.
//
//	router_item  source item closed/completed/dead_letter, or acked_at set
//	ledger_task  source task done (with evidence)/withdrawn/canceled
//	lane         all but the newest pending lane wake (they coalesce)
//
// requirement wakes are left alone: requirement status has no terminal state
// distinct from the runnable predicate that still needs them.
func supersedeStaleWakesTx(tx *txHandle, now time.Time, agent string) (int, error) {
	ts := now.UTC().Format(time.RFC3339)
	total := 0
	run := func(q string, args ...any) error {
		res, err := tx.Exec(q, args...)
		if err != nil {
			return err
		}
		n, _ := rowsAffectedInt(res)
		total += n
		return nil
	}

	if err := run(`UPDATE wake_events SET status='superseded',updated=?,
		ack_ref=CASE WHEN EXISTS (SELECT 1 FROM items i WHERE i.id=wake_events.source_id AND i.status IN ('closed','completed','dead_letter'))
			THEN 'superseded:source-closed' ELSE 'superseded:source-acked' END
		WHERE event_id IN (SELECT w.event_id FROM wake_events w JOIN items i ON i.id=w.source_id
			WHERE w.agent=? AND w.status='pending' AND w.source_kind='router_item'
			AND (i.status IN ('closed','completed','dead_letter') OR i.acked_at<>'') LIMIT ?);`,
		ts, agent, supersedeBatch); err != nil {
		return total, err
	}

	if err := run(`UPDATE wake_events SET status='superseded',updated=?,ack_ref='superseded:source-done'
		WHERE event_id IN (SELECT w.event_id FROM wake_events w
			WHERE w.agent=? AND w.status='pending' AND w.source_kind='ledger_task'
			AND (`+completedTaskWakePredicate("w")+` OR EXISTS (SELECT 1 FROM tasks t WHERE t.agent=w.agent AND t.task_id=w.source_id AND t.status IN ('withdrawn','canceled'))) LIMIT ?);`,
		ts, agent, supersedeBatch); err != nil {
		return total, err
	}

	err := run(`UPDATE wake_events SET status='superseded',updated=?,ack_ref='superseded:coalesced'
		WHERE event_id IN (SELECT w.event_id FROM wake_events w
			WHERE w.agent=? AND w.status='pending' AND w.source_kind='lane'
			AND EXISTS (SELECT 1 FROM wake_events n WHERE n.agent=w.agent AND n.status='pending' AND n.source_kind='lane'
				AND (n.created>w.created OR (n.created=w.created AND n.event_id>w.event_id))) LIMIT ?);`,
		ts, agent, supersedeBatch)
	return total, err
}

// SupersedeStaleWakes is the standalone form of the reconcile step.
func (s *SQLiteStore) SupersedeStaleWakes(agent string) (int, error) {
	var count int
	err := s.retryWrite(func() error {
		var attemptErr error
		count, attemptErr = s.supersedeStaleWakesOnce(agent)
		return attemptErr
	})
	return count, err
}

func (s *SQLiteStore) supersedeStaleWakesOnce(agent string) (int, error) {
	tx, err := s.beginImmediate()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := supportedSchemaVersionTx(tx); err != nil {
		return 0, err
	}
	n, err := supersedeStaleWakesTx(tx, s.clock().UTC(), agent)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
