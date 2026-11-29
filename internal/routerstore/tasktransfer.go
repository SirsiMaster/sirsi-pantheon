package routerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Ledger counterpart of the inbox alias drain (ADR-072 C5): every task row
// owned by a retired registry alias moves to the alias's declared successor.
// The row keeps its status, attempts, timeline, links, receipt and blocked_by;
// the move only re-keys it, appends a "transferredFrom" timeline entry, and
// writes one append-only task_lease_log row (op alias-transfer). A row holding
// a live lease is skipped and reported, never moved under its worker. A row
// whose id is already taken by the successor keeps both: the moved one gets a
// suffixed id. No schema change: the audit table, timeline and state rows exist.

// TaskTransfer is one row's outcome.
type TaskTransfer struct {
	FromAgent  string `json:"from_agent"`
	FromTaskID string `json:"from_task_id"`
	ToAgent    string `json:"to_agent"`
	ToTaskID   string `json:"to_task_id"`
	Status     string `json:"status"`  // the row's status, unchanged by the move
	Outcome    string `json:"outcome"` // moved | would-move | skipped-leased | gone
	Collision  bool   `json:"collision,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// TaskTransferReport is one alias's drain.
type TaskTransferReport struct {
	From         string         `json:"from"`
	To           string         `json:"to"`
	DryRun       bool           `json:"dry_run"`
	SnapshotOnly bool           `json:"snapshot_only"`
	Moved        int            `json:"moved"`
	WouldMove    int            `json:"would_move"`
	Skipped      int            `json:"skipped"`
	Collisions   int            `json:"collisions"`
	Transfers    []TaskTransfer `json:"transfers"`
}

// TaskTransferOp is the task_lease_log op of a transfer's audit row.
const TaskTransferOp = "alias-transfer"

// RetiredAliases reads only the "aliases" map (retired name → successor) of the
// registry at path. Service mail_to redirects are deliberately not included: a
// service keeps its own ledger. An alias that is still a declared agent, or a
// successor that is not one, is a registry defect and is refused.
func RetiredAliases(path string) (map[string]string, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: no recipient registry configured", ErrInvalidInput)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("recipient registry: %w", err)
	}
	var reg struct {
		Agents  map[string]json.RawMessage `json:"agents"`
		Aliases map[string]string          `json:"aliases"`
	}
	if err := json.Unmarshal(b, &reg); err != nil {
		return nil, fmt.Errorf("recipient registry: %w", err)
	}
	out := make(map[string]string, len(reg.Aliases))
	for old, succ := range reg.Aliases {
		old, succ = strings.TrimSpace(old), strings.TrimSpace(succ)
		if _, declared := reg.Agents[old]; declared {
			return nil, fmt.Errorf("%w: alias %q is also a declared agent", ErrInvalidInput, old)
		}
		if _, declared := reg.Agents[succ]; !declared || succ == old {
			return nil, fmt.Errorf("%w: alias %q successor %q is not a declared agent", ErrInvalidInput, old, succ)
		}
		out[old] = succ
	}
	return out, nil
}

// TransferAliasTasks moves every task row of from to to. The store does not
// decide whether from is an alias of to: the dispatch facade and the router
// service check that against the registry before calling. Over the wire actor
// is replaced with the authenticated session.
func (s *SQLiteStore) TransferAliasTasks(from, to, actor, reason string, dryRun bool) (TaskTransferReport, error) {
	return s.transferAliasTasks(from, to, actor, reason, dryRun, nil)
}

func (s *SQLiteStore) transferAliasTasks(from, to, actor, reason string, dryRun bool, beforeMove func(string)) (TaskTransferReport, error) {
	from, to, actor, reason = strings.TrimSpace(from), strings.TrimSpace(to), strings.TrimSpace(actor), strings.TrimSpace(reason)
	rep := TaskTransferReport{From: from, To: to, DryRun: dryRun, SnapshotOnly: true, Transfers: []TaskTransfer{}}
	if from == "" || to == "" || from == to {
		return rep, fmt.Errorf("%w: task transfer needs two different agents", ErrInvalidInput)
	}
	if actor == "" || reason == "" {
		return rep, fmt.Errorf("%w: task transfer needs an actor and a reason", ErrReasonRequired)
	}
	// Keep the complete dependency graph invisible until every move and audit
	// commits. A late collision must roll back earlier rows, not rebind them.
	var tx *txHandle
	var err error
	if dryRun {
		tx, err = s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	} else {
		tx, err = s.beginImmediate()
	}
	if err != nil {
		return rep, fmt.Errorf("routerstore: transfer begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	lock := ""
	if !dryRun && s.dialect().name == "sqlite" {
		if _, err := tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return rep, fmt.Errorf("routerstore: transfer write lock: %w", err)
		}
	} else if !dryRun {
		lock = " FOR UPDATE"
	}
	type row struct {
		id, status, token, expires, blockedBy string
		liveWake                              bool
	}
	now := s.clock().UTC()
	var rows []row
	q, err := tx.Query(`SELECT task_id,status,lease_token,lease_expires,blocked_by,
		EXISTS(SELECT 1 FROM wake_events w WHERE w.agent=tasks.agent AND w.source_kind='ledger_task' AND w.source_id=tasks.task_id AND w.status='leased' AND w.lease_expires>?)
		FROM tasks WHERE agent=? ORDER BY task_id`+lock+`;`, now.Format(time.RFC3339), from)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list %s tasks: %w", from, err)
	}
	for q.Next() {
		var r row
		if err := q.Scan(&r.id, &r.status, &r.token, &r.expires, &r.blockedBy, &r.liveWake); err != nil {
			q.Close()
			return rep, err
		}
		rows = append(rows, r)
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	taken := map[string]bool{}
	q, err = tx.Query(`SELECT task_id FROM tasks WHERE agent=?;`, to)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list %s tasks: %w", to, err)
	}
	for q.Next() {
		var id string
		if err := q.Scan(&id); err != nil {
			q.Close()
			return rep, err
		}
		taken[id] = true
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	if beforeMove != nil {
		beforeMove("") // test seam: the read snapshot has been collected
	}
	// Collisions first: their dependents still under from get blocked_by
	// rewritten to the suffixed id before they move. A colliding blocker that
	// stays behind (leased) holds its dependents back too, or they would land
	// pointing at the successor's own task of the same id.
	collides := make(map[string]bool, len(taken))
	for id := range taken {
		collides[id] = true
	}
	sort.SliceStable(rows, func(i, j int) bool { return collides[rows[i].id] && !collides[rows[j].id] })
	held := map[string]bool{}
	known := map[string]bool{}
	for _, r := range rows {
		known[r.id] = true
		if r.liveWake {
			held[r.id] = true
		}
		if exp, perr := time.Parse(time.RFC3339, r.expires); r.token != "" && (perr != nil || exp.After(now)) {
			held[r.id] = true
		}
	}
	// Dependencies with no source task may be an external reason or a missing
	// source row. Moving them would reinterpret the same text in the successor's
	// namespace, possibly matching an unrelated completed task now or later.
	for _, r := range rows {
		if r.blockedBy != "" && !known[r.blockedBy] {
			held[r.id] = true
		}
	}
	// A live lease fences its entire connected dependency component. Neither a
	// blocker nor a dependent may move while that would split or rewrite it.
	for changed := true; changed; {
		changed = false
		for _, r := range rows {
			if !known[r.blockedBy] {
				continue
			}
			if held[r.id] && !held[r.blockedBy] {
				held[r.blockedBy], changed = true, true
			}
			if held[r.blockedBy] && !held[r.id] {
				held[r.id], changed = true, true
			}
		}
	}
	// Reserve all destination IDs before moving any row. Dependencies must use
	// this complete mapping even when their blockers sort after their children.
	planned := make(map[string]string, len(rows))
	planTaken := make(map[string]bool, len(taken)+len(rows))
	for id := range taken {
		planTaken[id] = true
	}
	// Reserve all naturally available source IDs first, so a generated suffix
	// cannot needlessly steal another row's original ID.
	for _, r := range rows {
		if !held[r.id] && !taken[r.id] {
			planned[r.id], planTaken[r.id] = r.id, true
		}
	}
	for _, r := range rows {
		if held[r.id] || planned[r.id] != "" {
			continue
		}
		planned[r.id] = freeTaskID(r.id, from, planTaken)
		planTaken[planned[r.id]] = true
	}
	for _, r := range rows {
		t := TaskTransfer{FromAgent: from, FromTaskID: r.id, ToAgent: to, ToTaskID: r.id, Status: r.status}
		if exp, perr := time.Parse(time.RFC3339, r.expires); r.token != "" && (perr != nil || exp.After(now)) {
			t.Outcome, t.Detail = "skipped-leased", "live lease until "+r.expires
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, t)
			continue
		}
		if r.liveWake {
			t.Outcome, t.Detail = "skipped-leased", "live wake-delivery lease"
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, t)
			continue
		}
		if held[r.id] {
			t.Outcome, t.Detail = "skipped-blocker-held", "dependency component contains a live lease or unresolved source dependency"
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, t)
			continue
		}
		if dryRun {
			t.ToTaskID = planned[r.id]
			t.Collision = t.ToTaskID != r.id
			taken[t.ToTaskID] = true
			t.Outcome = "would-move"
			rep.WouldMove++
		} else {
			expectedID := planned[r.id]
			if beforeMove != nil {
				beforeMove(r.id)
			}
			blockedBy := r.blockedBy
			if mapped, ok := planned[blockedBy]; ok {
				blockedBy = mapped
			}
			moved, merr := s.transferTaskTx(tx, from, r.id, to, actor, reason, &expectedID, &blockedBy)
			if merr != nil {
				return TaskTransferReport{From: from, To: to}, merr
			}
			if moved.Outcome != "moved" || moved.ToTaskID != expectedID {
				return TaskTransferReport{From: from, To: to}, fmt.Errorf("routerstore: task transfer changed during drain; transaction rolled back")
			}
			t = moved
			if t.Outcome == "moved" {
				taken[t.ToTaskID] = true
				rep.Moved++
			} else {
				rep.Skipped++
			}
		}
		if t.Collision {
			rep.Collisions++
		}
		rep.Transfers = append(rep.Transfers, t)
	}
	if !dryRun {
		if err := tx.Commit(); err != nil {
			return TaskTransferReport{From: from, To: to}, fmt.Errorf("routerstore: transfer commit: %w", err)
		}
	}
	return rep, nil
}

// freeTaskID is id when free under the successor, else id--from-<alias>[-N].
func freeTaskID(id, from string, taken map[string]bool) string {
	if !taken[id] {
		return id
	}
	base := id + "--from-" + from
	cand := base
	for n := 2; taken[cand]; n++ {
		cand = fmt.Sprintf("%s-%d", base, n)
	}
	return cand
}

// transferTask moves one row in its own transaction with its audit row.
func (s *SQLiteStore) transferTask(from, id, to, actor, reason string) (TaskTransfer, error) {
	out := TaskTransfer{FromAgent: from, FromTaskID: id, ToAgent: to, ToTaskID: id}
	tx, err := s.beginImmediate()
	if err != nil {
		return out, fmt.Errorf("routerstore: transfer begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect().name == "sqlite" {
		if _, err = tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return out, fmt.Errorf("routerstore: transfer write lock: %w", err)
		}
	}
	out, err = s.transferTaskTx(tx, from, id, to, actor, reason, nil, nil)
	if err != nil || out.Outcome != "moved" {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("routerstore: transfer commit %s/%s: %w", from, id, err)
	}
	return out, nil
}

func (s *SQLiteStore) transferTaskTx(tx *txHandle, from, id, to, actor, reason string, plannedID, plannedBlockedBy *string) (TaskTransfer, error) {
	out := TaskTransfer{FromAgent: from, FromTaskID: id, ToAgent: to, ToTaskID: id}
	lock := ""
	if s.dialect().name == "postgres" {
		lock = " FOR UPDATE"
	}
	t, _, err := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`+lock+`;`, from, id))
	if errors.Is(err, sql.ErrNoRows) {
		out.Outcome, out.Detail = "gone", "row no longer under "+from
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("routerstore: transfer read %s/%s: %w", from, id, err)
	}
	out.Status = t.Status
	now := s.clock().UTC()
	liveWake, err := taskWakeLeaseActiveTx(tx, from, id, now, true)
	if err != nil {
		return out, fmt.Errorf("routerstore: inspect wake leases for %s/%s: %w", from, id, err)
	}
	if liveWake {
		out.Outcome, out.Detail = "skipped-leased", "live wake-delivery lease"
		return out, nil
	}
	if plannedID != nil {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM tasks WHERE agent=? AND task_id=?;`, to, *plannedID).Scan(&one)
		if err == nil {
			return out, fmt.Errorf("routerstore: destination task %s/%s appeared during transfer", to, *plannedID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, fmt.Errorf("routerstore: transfer collision check: %w", err)
		}
		out.ToTaskID = *plannedID
	} else {
		taken := map[string]bool{}
		for cand := id; ; cand = freeTaskID(id, from, taken) {
			var one int
			err := tx.QueryRow(`SELECT 1 FROM tasks WHERE agent=? AND task_id=?;`, to, cand).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				out.ToTaskID = cand
				break
			}
			if err != nil {
				return out, fmt.Errorf("routerstore: transfer collision check: %w", err)
			}
			taken[cand] = true
		}
	}
	out.Collision = out.ToTaskID != id
	nowS := now.Format(time.RFC3339)
	label := fmt.Sprintf("transferredFrom %s/%s (retired alias of %s) by %s: %s", from, id, to, actor, reason)
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: actor, Label: label})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return out, err
	}
	dbNow := `strftime('%Y-%m-%dT%H:%M:%SZ','now')`
	if s.dialect().name == "postgres" {
		dbNow = `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`
	}
	// Status, attempts, updated, lease columns and result_ref are not in the SET list: history is kept.
	// responsible_party naming the alias follows it, or the successor could never dispatch the row.
	blockedBy := t.BlockedBy
	if plannedBlockedBy != nil {
		blockedBy = *plannedBlockedBy
	}
	res, err := tx.Exec(`UPDATE tasks SET agent=?,task_id=?,timeline=?,blocked_by=?,
		responsible_party=CASE WHEN responsible_party=? THEN ? ELSE responsible_party END
		WHERE agent=? AND task_id=? AND (lease_token='' OR (lease_expires<=? AND lease_expires<=`+dbNow+`));`,
		to, out.ToTaskID, string(timeline), blockedBy, from, to, from, id, nowS)
	if err != nil {
		return out, fmt.Errorf("routerstore: transfer %s/%s: %w", from, id, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		out.Outcome, out.Detail = "skipped-leased", "leased while transferring"
		return out, nil
	}
	if out.Collision && plannedBlockedBy == nil {
		if _, err = tx.Exec(`UPDATE tasks SET blocked_by=? WHERE agent=? AND blocked_by=?;`, out.ToTaskID, from, id); err != nil {
			return out, fmt.Errorf("routerstore: transfer dependents of %s/%s: %w", from, id, err)
		}
	}
	if err = supersedeTransferredTaskWakesTx(tx, from, id, to, now); err != nil {
		return out, fmt.Errorf("routerstore: supersede old wakes for %s/%s: %w", from, id, err)
	}
	needsWake, err := taskNeedsWakeTx(tx, to, out.ToTaskID)
	if err != nil {
		return out, fmt.Errorf("routerstore: inspect successor actionability for %s/%s: %w", to, out.ToTaskID, err)
	}
	if needsWake {
		if err = insertAliasTransferWake(tx, to, out.ToTaskID, now); err != nil {
			return out, fmt.Errorf("routerstore: wake successor for %s/%s: %w", from, id, err)
		}
	}
	if _, err = tx.Exec(`UPDATE state SET key=? WHERE key=?;`, receiptKey(to, out.ToTaskID), receiptKey(from, id)); err != nil {
		return out, fmt.Errorf("routerstore: transfer receipt of %s/%s: %w", from, id, err)
	}
	audit, _ := json.Marshal(map[string]any{
		"from_agent": from, "from_task_id": id, "to_agent": to, "to_task_id": out.ToTaskID,
		"actor": actor, "reason": reason, "status": t.Status, "responsible_party": t.ResponsibleParty,
		"blocked_by": t.BlockedBy, "collision": out.Collision,
	})
	if _, err = tx.Exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`,
		now.Format(AudienceTS), out.ToTaskID, to, TaskTransferOp, "", "", "", "transferred", string(audit)); err != nil {
		return out, fmt.Errorf("routerstore: transfer audit %s/%s: %w", from, id, err)
	}
	out.Outcome = "moved"
	return out, nil
}

func taskNeedsWakeTx(tx *txHandle, agent, taskID string) (bool, error) {
	var claimable bool
	err := tx.QueryRow(`SELECT `+dispatchableTaskPredicate("tasks")+` FROM tasks WHERE agent=? AND task_id=?`, agent, taskID).Scan(&claimable)
	if err != nil {
		return false, err
	}
	return claimable, nil
}

// supersedeTransferredTaskWakesTx preserves old delivery rows as audit history
// while preventing pending/expired notifications for the retired identity
// from being delivered after the task itself has moved.
func supersedeTransferredTaskWakesTx(tx *txHandle, from, taskID, to string, now time.Time) error {
	_, err := tx.Exec(`UPDATE wake_events SET status='superseded',ack_ref=?,lease_token='',lease_expires='',updated=?
		WHERE agent=? AND source_kind='ledger_task' AND source_id=?
		AND (status='pending' OR (status='leased' AND lease_expires<=?));`,
		"superseded:alias-transferred:"+to+"/"+taskID, now.UTC().Format(time.RFC3339), from, taskID, now.UTC().Format(time.RFC3339))
	return err
}

// taskWakeLeaseActiveTx serializes transfer against concurrent wake delivery.
// PostgreSQL locks the old wake rows before deciding; SQLite's immediate
// transaction already owns the write lock. Malformed leased expirations fail
// closed rather than allowing a notification with uncertain ownership through.
func taskWakeLeaseActiveTx(tx *txHandle, agent, taskID string, now time.Time, lock bool) (bool, error) {
	query := `SELECT status,lease_expires FROM wake_events WHERE agent=? AND source_kind='ledger_task' AND source_id=? AND status IN ('pending','leased')`
	if lock && tx.d.name == "postgres" {
		query += ` FOR UPDATE`
	}
	rows, err := tx.Query(query, agent, taskID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var status, expires string
		if err := rows.Scan(&status, &expires); err != nil {
			return false, err
		}
		if status != "leased" {
			continue
		}
		exp, err := time.Parse(time.RFC3339, expires)
		if err != nil || exp.After(now) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// insertAliasTransferWake gives the successor a durable, task-scoped wake in
// the same transaction as the namespace move. Existing wake rows stay intact
// as history under the retired identity; a process-local NotifyAgent alone is
// not sufficient because it can be missed while the successor is offline.
func insertAliasTransferWake(tx *txHandle, agent, taskID string, now time.Time) error {
	eventID, err := randomHex(16)
	if err != nil {
		return fmt.Errorf("generate successor wake id: %w", err)
	}
	nowS := now.UTC().Format(time.RFC3339)
	key := "task:alias-transfer:" + eventID
	_, err = tx.Exec(`INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,status,created,updated)
		VALUES(?,?,?,?,?,?,?,?,?);`, eventID, key, agent, "ledger_task", taskID,
		"retired-alias task transferred; inspect durable task row", "pending", nowS, nowS)
	return err
}

// TaskTransferReverseOp is the task_lease_log op of a reversal's audit row.
const TaskTransferReverseOp = "alias-transfer-reverse"

type transferAudit struct {
	FromAgent        string `json:"from_agent"`
	FromTaskID       string `json:"from_task_id"`
	ToAgent          string `json:"to_agent"`
	ToTaskID         string `json:"to_task_id"`
	ResponsibleParty string `json:"responsible_party"`
	Collision        bool   `json:"collision"`
}

// ReverseAliasTasks undoes TransferAliasTasks for one alias pair, driven only
// by its alias-transfer audit rows: each row still at its audited successor
// id, whose latest transfer note is that transfer, returns to its original
// alias id. Live leases and an original id that is in use again are skipped
// and reported. Same move the other way with its own audit row: never a
// status change, and re-runnable.
func (s *SQLiteStore) ReverseAliasTasks(from, to, actor, reason string, dryRun bool) (TaskTransferReport, error) {
	return s.reverseAliasTasks(from, to, actor, reason, dryRun, nil)
}

func (s *SQLiteStore) reverseAliasTasks(from, to, actor, reason string, dryRun bool, afterSnapshot func()) (TaskTransferReport, error) {
	from, to, actor, reason = strings.TrimSpace(from), strings.TrimSpace(to), strings.TrimSpace(actor), strings.TrimSpace(reason)
	rep := TaskTransferReport{From: to, To: from, DryRun: dryRun, SnapshotOnly: true, Transfers: []TaskTransfer{}}
	if from == "" || to == "" || from == to {
		return rep, fmt.Errorf("%w: task transfer reverse needs two different agents", ErrInvalidInput)
	}
	if actor == "" || reason == "" {
		return rep, fmt.Errorf("%w: task transfer reverse needs an actor and a reason", ErrReasonRequired)
	}
	var tx *txHandle
	var err error
	if dryRun {
		tx, err = s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	} else {
		tx, err = s.beginImmediate()
	}
	if err != nil {
		return rep, fmt.Errorf("routerstore: reverse begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	lock := ""
	if !dryRun && s.dialect().name == "sqlite" {
		if _, err := tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return rep, fmt.Errorf("routerstore: reverse write lock: %w", err)
		}
	} else if !dryRun {
		lock = " FOR UPDATE"
	}
	q, err := tx.Query(`SELECT reason FROM task_lease_log WHERE agent=? AND op=? ORDER BY ts;`, to, TaskTransferOp)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list transfer audits: %w", err)
	}
	latest := map[string]transferAudit{}
	for q.Next() {
		var raw string
		var a transferAudit
		if err := q.Scan(&raw); err != nil {
			q.Close()
			return rep, err
		}
		if json.Unmarshal([]byte(raw), &a) == nil && a.FromAgent == from && a.ToAgent == to && a.FromTaskID != "" && a.ToTaskID != "" {
			latest[a.ToTaskID] = a
		}
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	audits := make([]transferAudit, 0, len(latest))
	original := map[string]string{} // suffixed successor id -> original alias id
	for _, a := range latest {
		audits = append(audits, a)
		if a.Collision {
			original[a.ToTaskID] = a.FromTaskID
		}
	}
	sort.Slice(audits, func(i, j int) bool { return audits[i].ToTaskID < audits[j].ToTaskID })
	type reverseState struct{ task Task }
	states := map[string]reverseState{}
	held := map[string]bool{}
	reasons := map[string]string{}
	for _, a := range audits {
		task, _, err := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`+lock+`;`, to, a.ToTaskID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return rep, err
		}
		if !transferAuditOwnsTask(a, task) {
			continue
		}
		var token, expires string
		if err := tx.QueryRow(`SELECT lease_token,lease_expires FROM tasks WHERE agent=? AND task_id=?;`, to, a.ToTaskID).Scan(&token, &expires); err != nil {
			return rep, err
		}
		states[a.ToTaskID] = reverseState{task: task}
		if exp, perr := time.Parse(time.RFC3339, expires); token != "" && (perr != nil || exp.After(s.clock().UTC())) {
			held[a.ToTaskID], reasons[a.ToTaskID] = true, "live lease"
		}
		var one int
		switch err := tx.QueryRow(`SELECT 1 FROM tasks WHERE agent=? AND task_id=?;`, from, a.FromTaskID).Scan(&one); {
		case err == nil:
			held[a.ToTaskID], reasons[a.ToTaskID] = true, "original id is in use again"
		case !errors.Is(err, sql.ErrNoRows):
			return rep, err
		}
	}
	if afterSnapshot != nil {
		afterSnapshot()
	}
	for id, state := range states {
		if state.task.BlockedBy != "" {
			if _, ok := states[state.task.BlockedBy]; !ok {
				held[id], reasons[id] = true, "dependency is outside the reversible set"
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for id, state := range states {
			dep := state.task.BlockedBy
			if _, ok := states[dep]; !ok {
				continue
			}
			if held[id] && !held[dep] {
				held[dep], changed = true, true
			}
			if held[dep] && !held[id] {
				held[id], changed = true, true
			}
		}
	}
	for _, a := range audits {
		if _, ok := states[a.ToTaskID]; !ok {
			continue
		}
		if held[a.ToTaskID] {
			detail := reasons[a.ToTaskID]
			if detail == "" {
				detail = "dependency component cannot be safely reversed"
			}
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, TaskTransfer{FromAgent: to, FromTaskID: a.ToTaskID, ToAgent: from, ToTaskID: a.FromTaskID, Status: states[a.ToTaskID].task.Status, Outcome: "skipped-dependency", Detail: detail, Collision: a.Collision})
			continue
		}
		t, err := s.reverseTaskTx(tx, a, original, actor, reason, dryRun)
		if err != nil {
			return TaskTransferReport{From: to, To: from, DryRun: dryRun}, err
		}
		if (!dryRun && t.Outcome != "moved") || (dryRun && t.Outcome != "would-move") {
			return TaskTransferReport{From: to, To: from, DryRun: dryRun}, fmt.Errorf("routerstore: reverse changed during drain; transaction rolled back")
		}
		switch t.Outcome {
		case "gone":
			continue // already reversed: nothing to report
		case "moved":
			rep.Moved++
		case "would-move":
			rep.WouldMove++
		default:
			rep.Skipped++
		}
		if t.Collision {
			rep.Collisions++
		}
		rep.Transfers = append(rep.Transfers, t)
	}
	if !dryRun {
		if err := tx.Commit(); err != nil {
			return TaskTransferReport{From: to, To: from}, fmt.Errorf("routerstore: reverse commit: %w", err)
		}
	}
	return rep, nil
}

func transferAuditOwnsTask(a transferAudit, t Task) bool {
	mine := false
	for _, e := range t.Timeline {
		switch {
		case strings.HasPrefix(e.Label, "transferredFrom "+a.FromAgent+"/"+a.FromTaskID+" "):
			mine = true
		case strings.HasPrefix(e.Label, "transferredBack "):
			mine = false
		}
	}
	return mine
}

func (s *SQLiteStore) reverseTaskTx(tx *txHandle, a transferAudit, original map[string]string, actor, reason string, dryRun bool) (TaskTransfer, error) {
	out := TaskTransfer{FromAgent: a.ToAgent, FromTaskID: a.ToTaskID, ToAgent: a.FromAgent, ToTaskID: a.FromTaskID, Collision: a.Collision}
	lock := ""
	if !dryRun && s.dialect().name == "postgres" {
		lock = " FOR UPDATE"
	}
	t, _, err := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`+lock+`;`, a.ToAgent, a.ToTaskID))
	if errors.Is(err, sql.ErrNoRows) {
		out.Outcome = "gone"
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("routerstore: reverse read %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	out.Status = t.Status
	// The row at the successor id must be the one this audit moved, and not moved back since.
	if !transferAuditOwnsTask(a, t) {
		out.Outcome = "gone"
		return out, nil
	}
	var one int
	switch err := tx.QueryRow(`SELECT 1 FROM tasks WHERE agent=? AND task_id=?;`, a.FromAgent, a.FromTaskID).Scan(&one); {
	case err == nil:
		out.Outcome, out.Detail = "skipped-occupied", "original id is in use again"
		return out, nil
	case !errors.Is(err, sql.ErrNoRows):
		return out, fmt.Errorf("routerstore: reverse origin check: %w", err)
	}
	now := s.clock().UTC()
	nowS := now.Format(time.RFC3339)
	liveWake, err := taskWakeLeaseActiveTx(tx, a.ToAgent, a.ToTaskID, now, !dryRun)
	if err != nil {
		return out, fmt.Errorf("routerstore: inspect reverse wake leases for %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	if liveWake {
		out.Outcome, out.Detail = "skipped-leased", "live wake-delivery lease"
		return out, nil
	}
	if dryRun {
		var token, expires string
		if err := tx.QueryRow(`SELECT lease_token,lease_expires FROM tasks WHERE agent=? AND task_id=?;`, a.ToAgent, a.ToTaskID).Scan(&token, &expires); err != nil {
			return out, err
		}
		if exp, perr := time.Parse(time.RFC3339, expires); token != "" && (perr != nil || exp.After(now)) {
			out.Outcome, out.Detail = "skipped-leased", "live lease until "+expires
		} else {
			out.Outcome = "would-move"
		}
		return out, nil
	}
	// A dependent of a collided row points at its suffixed id; it goes back to the original.
	blockedBy := t.BlockedBy
	if orig, ok := original[blockedBy]; ok {
		blockedBy = orig
	}
	label := fmt.Sprintf("transferredBack to %s/%s from %s/%s by %s: %s", a.FromAgent, a.FromTaskID, a.ToAgent, a.ToTaskID, actor, reason)
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: actor, Label: label})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return out, err
	}
	dbNow := `strftime('%Y-%m-%dT%H:%M:%SZ','now')`
	if s.dialect().name == "postgres" {
		dbNow = `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`
	}
	// responsible_party returns to the alias only where the forward move rewrote it.
	set, args := "", []any{a.FromAgent, a.FromTaskID, string(timeline), blockedBy}
	if a.ResponsibleParty == a.FromAgent {
		set = `,responsible_party=CASE WHEN responsible_party=? THEN ? ELSE responsible_party END`
		args = append(args, a.ToAgent, a.FromAgent)
	}
	res, err := tx.Exec(`UPDATE tasks SET agent=?,task_id=?,timeline=?,blocked_by=?`+set+`
		WHERE agent=? AND task_id=? AND (lease_token='' OR (lease_expires<=? AND lease_expires<=`+dbNow+`));`,
		append(args, a.ToAgent, a.ToTaskID, nowS)...)
	if err != nil {
		return out, fmt.Errorf("routerstore: reverse %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		out.Outcome, out.Detail = "skipped-leased", "live lease"
		return out, nil
	}
	if err = supersedeTransferredTaskWakesTx(tx, a.ToAgent, a.ToTaskID, a.FromAgent, now); err != nil {
		return out, fmt.Errorf("routerstore: supersede reverse wakes for %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	needsWake, err := taskNeedsWakeTx(tx, a.FromAgent, a.FromTaskID)
	if err != nil {
		return out, fmt.Errorf("routerstore: inspect restored actionability for %s/%s: %w", a.FromAgent, a.FromTaskID, err)
	}
	if needsWake {
		if err = insertAliasTransferWake(tx, a.FromAgent, a.FromTaskID, now); err != nil {
			return out, fmt.Errorf("routerstore: wake restored task for %s/%s: %w", a.FromAgent, a.FromTaskID, err)
		}
	}
	if _, err = tx.Exec(`UPDATE state SET key=? WHERE key=?;`, receiptKey(a.FromAgent, a.FromTaskID), receiptKey(a.ToAgent, a.ToTaskID)); err != nil {
		return out, fmt.Errorf("routerstore: reverse receipt of %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	audit, _ := json.Marshal(map[string]any{
		"from_agent": a.ToAgent, "from_task_id": a.ToTaskID, "to_agent": a.FromAgent, "to_task_id": a.FromTaskID,
		"actor": actor, "reason": reason, "status": t.Status, "blocked_by": t.BlockedBy, "collision": a.Collision,
	})
	if _, err = tx.Exec(`INSERT INTO task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES(?,?,?,?,?,?,?,?,?)`,
		now.Format(AudienceTS), a.FromTaskID, a.FromAgent, TaskTransferReverseOp, "", "", "", "transferred", string(audit)); err != nil {
		return out, fmt.Errorf("routerstore: reverse audit %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	out.Outcome = "moved"
	return out, nil
}
