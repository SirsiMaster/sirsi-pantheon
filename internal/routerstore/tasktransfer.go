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
// suffixed id. Durable row identities and custody records are stored in v31.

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
	From                     string         `json:"from"`
	To                       string         `json:"to"`
	DryRun                   bool           `json:"dry_run"`
	SnapshotOnly             bool           `json:"snapshot_only"`
	LegacyEvidenceIncomplete bool           `json:"legacy_evidence_incomplete,omitempty"`
	Moved                    int            `json:"moved"`
	WouldMove                int            `json:"would_move"`
	Skipped                  int            `json:"skipped"`
	Collisions               int            `json:"collisions"`
	Transfers                []TaskTransfer `json:"transfers"`
}

// lockTaskTransferLanes runs before task and wake row locks. Other PostgreSQL
// row writers use a nonblocking try-lock, allowing their whole transaction to
// retry instead of deadlocking after it has acquired a row lock.
func lockTaskTransferLanes(tx *txHandle, from, to string) error {
	lanes := []string{from, to}
	sort.Strings(lanes)
	for _, lane := range lanes {
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,782341));`, lane); err != nil {
			return err
		}
		if _, err := tx.Exec(`SELECT router.bump_task_transfer_lane(?);`, lane); err != nil {
			return err
		}
	}
	return nil
}

func requireTaskTransferSchema(tx *txHandle, readOnly bool) error {
	if tx.d.name != "postgres" {
		return nil
	}
	query := `SELECT version FROM router.schema_version`
	if !readOnly {
		query += ` FOR SHARE`
	}
	var version int
	if err := tx.QueryRow(query).Scan(&version); err != nil {
		return fmt.Errorf("routerstore: read transfer schema: %w", err)
	}
	if version != postgresSchemaVersion {
		return fmt.Errorf("routerstore: safe task transfer requires schema %d; current schema is %d", postgresSchemaVersion, version)
	}
	return nil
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
	if err := requireTaskTransferSchema(tx, dryRun); err != nil {
		return rep, err
	}
	lock := ""
	if !dryRun && s.dialect().name == "sqlite" {
		if _, err := tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return rep, fmt.Errorf("routerstore: transfer write lock: %w", err)
		}
	} else if !dryRun {
		if err := lockTaskTransferLanes(tx, from, to); err != nil {
			return rep, fmt.Errorf("routerstore: transfer generation lock: %w", err)
		}
		lock = " FOR UPDATE"
	}
	type row struct {
		id, status, token, expires, blockedBy string
		liveWake                              bool
	}
	now, err := s.transferLeaseClock(tx)
	if err != nil {
		return rep, err
	}
	var rows []row
	q, err := tx.Query(`SELECT task_id,status,lease_token,lease_expires,blocked_by
		FROM tasks WHERE agent=? ORDER BY task_id`+lock+`;`, from)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list %s tasks: %w", from, err)
	}
	for q.Next() {
		var r row
		if err := q.Scan(&r.id, &r.status, &r.token, &r.expires, &r.blockedBy); err != nil {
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
	// Read the lane's leased wakes once. An unreadable expiry represents
	// uncertain active custody; the final mutation still locks and rechecks.
	liveWakes := map[string]bool{}
	q, err = tx.Query(`SELECT source_id,lease_expires FROM wake_events WHERE agent=? AND source_kind='ledger_task' AND status='leased'`, from)
	if err != nil {
		return rep, fmt.Errorf("routerstore: inspect forward wake leases: %w", err)
	}
	for q.Next() {
		var id, expiry string
		if err := q.Scan(&id, &expiry); err != nil {
			_ = q.Close()
			return rep, err
		}
		parsed, err := time.Parse(time.RFC3339, expiry)
		if err != nil || !parsed.Before(now) {
			liveWakes[id] = true
		}
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	for i := range rows {
		rows[i].liveWake = liveWakes[rows[i].id]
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
	// An unresolved destination dependency is an external reason, not an
	// available task ID: occupying it would silently change its meaning.
	q, err = tx.Query(`SELECT DISTINCT t.blocked_by FROM tasks t WHERE t.agent=? AND t.blocked_by<>'' AND NOT EXISTS (SELECT 1 FROM tasks d WHERE d.agent=t.agent AND d.task_id=t.blocked_by);`, to)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list unresolved destination dependencies: %w", err)
	}
	for q.Next() {
		var dependency string
		if err := q.Scan(&dependency); err != nil {
			_ = q.Close()
			return rep, err
		}
		taken[dependency] = true
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	// Retired destination addresses cannot be occupied by unrelated rows.
	// Reserve them during preview too, so apply chooses the same safe suffix.
	occupied := make(map[string]bool, len(taken))
	for id := range taken {
		occupied[id] = true
	}
	retired := map[string]bool{}
	q, err = tx.Query(`SELECT DISTINCT task_id FROM task_retired_addresses WHERE agent=?`, to)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list retired destination addresses: %w", err)
	}
	for q.Next() {
		var id string
		if err := q.Scan(&id); err != nil {
			_ = q.Close()
			return rep, err
		}
		retired[id], taken[id] = true, true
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
		if exp, perr := time.Parse(time.RFC3339, r.expires); r.token != "" && (perr != nil || !exp.Before(now)) {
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
	planTaken := make(map[string]bool, len(occupied)+len(rows))
	for id := range occupied {
		planTaken[id] = true
	}
	canUse := func(source, target string) (bool, error) {
		if planTaken[target] {
			return false, nil
		}
		if !retired[target] {
			return true, nil
		}
		// Match the database's same-identity return exception, including
		// collision-generated addresses from an earlier transfer.
		var n int
		err := tx.QueryRow(`SELECT count(*) FROM task_transfer_custody c JOIN tasks t ON t.row_identity=c.row_identity
			WHERE t.agent=? AND t.task_id=? AND ((c.active=1 AND c.to_agent=? AND c.to_task_id=? AND c.from_agent=? AND c.from_task_id=?)
			 OR (c.active=0 AND c.from_agent=? AND c.from_task_id=? AND c.to_agent=? AND c.to_task_id=?))`,
			from, source, from, source, to, target, from, source, to, target).Scan(&n)
		return n > 0, err
	}
	// Reserve natural IDs before generating suffixes so one row's suffix
	// cannot steal another row's original destination.
	for _, r := range rows {
		if held[r.id] {
			continue
		}
		allowed, err := canUse(r.id, r.id)
		if err != nil {
			return rep, err
		}
		if allowed {
			planned[r.id], planTaken[r.id] = r.id, true
		}
	}
	for _, r := range rows {
		if held[r.id] || planned[r.id] != "" {
			continue
		}
		base := r.id + "--from-" + from
		for n := 1; ; n++ {
			candidate := base
			if n > 1 {
				candidate = fmt.Sprintf("%s-%d", base, n)
			}
			allowed, err := canUse(r.id, candidate)
			if err != nil {
				return rep, err
			}
			if allowed {
				planned[r.id], planTaken[candidate] = candidate, true
				break
			}
		}
	}

	for _, r := range rows {
		t := TaskTransfer{FromAgent: from, FromTaskID: r.id, ToAgent: to, ToTaskID: r.id, Status: r.status}
		if exp, perr := time.Parse(time.RFC3339, r.expires); r.token != "" && (perr != nil || !exp.Before(now)) {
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
			if err := scopedTaskMove(tx, from, r.id, to, expectedID, blockedBy); err != nil {
				return TaskTransferReport{From: from, To: to}, err
			}
			moved, merr := s.transferTaskTx(tx, from, r.id, to, actor, reason, &expectedID, &blockedBy)
			if merr != nil {
				return TaskTransferReport{From: from, To: to}, merr
			}
			if moved.Outcome != "moved" || moved.ToTaskID != expectedID {
				return TaskTransferReport{From: from, To: to}, fmt.Errorf("routerstore: task transfer changed during drain; transaction rolled back")
			}
			if err := clearTaskMoveScope(tx, from, r.id, to, expectedID); err != nil {
				return TaskTransferReport{From: from, To: to}, err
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
		if err := s.wakeMovedTasks(tx, rep.Transfers, to, s.clock().UTC()); err != nil {
			return TaskTransferReport{From: from, To: to}, err
		}
		if err := tx.Commit(); err != nil {
			return TaskTransferReport{From: from, To: to}, fmt.Errorf("routerstore: transfer commit: %w", err)
		}
	}
	return rep, nil
}

// scopedTaskMove authorizes only this exact planned row move in the current
// transaction. The scope is consumed immediately and rolls back on failure.
// This is a correctness guard for trusted store writers, not a privilege boundary.
func scopedTaskMove(tx *txHandle, from, id, to, target, blocked string) error {
	res, err := tx.Exec(`INSERT INTO task_transfer_scope(row_identity,from_agent,from_task_id,to_agent,to_task_id,blocked_by)
 SELECT row_identity,agent,task_id,?,?,? FROM tasks WHERE agent=? AND task_id=? AND row_identity<>''`, to, target, blocked, from, id)
	if err != nil {
		return fmt.Errorf("routerstore: scope task move: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("routerstore: scope task move: source identity missing")
	}
	return nil
}
func clearTaskMoveScope(tx *txHandle, from, id, to, target string) error {
	res, err := tx.Exec(`DELETE FROM task_transfer_scope WHERE from_agent=? AND from_task_id=? AND to_agent=? AND to_task_id=?`, from, id, to, target)
	if err != nil {
		return fmt.Errorf("routerstore: clear task move scope: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("routerstore: task move scope missing")
	}
	return nil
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
	if err := requireTaskTransferSchema(tx, false); err != nil {
		return out, err
	}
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
	now, err := s.transferLeaseClock(tx)
	if err != nil {
		return out, err
	}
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
	dbNow := s.databaseClockSQL()
	var rowIdentity string
	if err := tx.QueryRow(`SELECT row_identity FROM tasks WHERE agent=? AND task_id=?`, from, id).Scan(&rowIdentity); err != nil {
		return out, fmt.Errorf("routerstore: transfer task identity %s/%s: %w", from, id, err)
	}
	if rowIdentity == "" {
		return out, fmt.Errorf("routerstore: transfer task %s/%s has no row identity", from, id)
	}
	// Status, attempts, updated, lease columns and result_ref are not in the SET list: history is kept.
	// responsible_party naming the alias follows it, or the successor could never dispatch the row.
	blockedBy := t.BlockedBy
	if plannedBlockedBy != nil {
		blockedBy = *plannedBlockedBy
	}
	res, err := tx.Exec(`UPDATE tasks SET agent=?,task_id=?,timeline=?,blocked_by=?,
		responsible_party=CASE WHEN responsible_party=? THEN ? ELSE responsible_party END
		WHERE agent=? AND task_id=? AND (lease_token='' OR `+transferExpiryPredicate(tx, "lease_expires", dbNow)+`);`,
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
	if plannedID == nil {
		if err = s.wakeMovedTasks(tx, []TaskTransfer{{ToTaskID: out.ToTaskID, Outcome: "moved"}}, to, now); err != nil {
			return out, err
		}
	}
	if _, err = tx.Exec(`UPDATE state SET key=? WHERE key=?;`, receiptKey(to, out.ToTaskID), receiptKey(from, id)); err != nil {
		return out, fmt.Errorf("routerstore: transfer receipt of %s/%s: %w", from, id, err)
	}
	var custodyCount int
	if err := tx.QueryRow(`SELECT count(*) FROM task_transfer_custody WHERE row_identity=? AND from_agent=? AND from_task_id=? AND to_agent=? AND to_task_id=? AND active=1`, rowIdentity, from, id, to, out.ToTaskID).Scan(&custodyCount); err != nil {
		return out, fmt.Errorf("routerstore: verify transfer custody: %w", err)
	}
	if custodyCount != 1 {
		return out, fmt.Errorf("routerstore: transfer custody count is %d, want one", custodyCount)
	}
	audit, _ := json.Marshal(map[string]any{
		"from_agent": from, "from_task_id": id, "to_agent": to, "to_task_id": out.ToTaskID,
		"row_identity": rowIdentity,
		"actor":        actor, "reason": reason, "status": t.Status, "responsible_party": t.ResponsibleParty,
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

func (s *SQLiteStore) wakeMovedTasks(tx *txHandle, transfers []TaskTransfer, agent string, now time.Time) error {
	for _, transfer := range transfers {
		if transfer.Outcome != "moved" {
			continue
		}
		// An expired in-progress holder must be reclaimed in this same
		// transaction; otherwise its old wake is superseded but the successor
		// has no wake to prompt the claim path that would clear that lease.
		_, err := tx.Exec(`UPDATE tasks SET
			status=CASE WHEN attempts>=? THEN 'blocked' ELSE status END,
			failure_reason=CASE WHEN attempts>=? THEN 'task lease attempts exhausted after expiry without completion' ELSE failure_reason END,
			lease_token='',lease_expires='',claimed_by='',thread_id='',updated=?
			WHERE agent=? AND task_id=? AND status='in-progress' AND lease_token<>'' AND `+transferExpiryPredicate(tx, "lease_expires", s.databaseClockSQL()),
			MaxRetriesPerItem, MaxRetriesPerItem, now.UTC().Format(time.RFC3339), agent, transfer.ToTaskID, now.UTC().Format(time.RFC3339))
		if err != nil {
			return fmt.Errorf("routerstore: reclaim moved task %s/%s: %w", agent, transfer.ToTaskID, err)
		}
		needsWake, err := taskNeedsWakeTx(tx, agent, transfer.ToTaskID)
		if err != nil {
			return fmt.Errorf("routerstore: inspect actionability for %s/%s: %w", agent, transfer.ToTaskID, err)
		}
		if needsWake {
			if err := insertAliasTransferWake(tx, agent, transfer.ToTaskID, now); err != nil {
				return fmt.Errorf("routerstore: wake %s/%s: %w", agent, transfer.ToTaskID, err)
			}
		}
	}
	return nil
}

// transferExpiryPredicate compares actual instants, including RFC3339 offsets.
// Invalid stored expiries evaluate false and retain custody.
func transferExpiryPredicate(tx *txHandle, column string, databaseClock string) string {
	return expiryPredicate(tx.d, column, databaseClock)
}

func expiryPredicate(d *dialect, column string, databaseClock string) string {
	if d.name == "postgres" {
		return `CASE WHEN ` + column + ` ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$' AND pg_input_is_valid(` + column + `, 'timestamp with time zone') THEN (` + column + `::timestamptz<?::timestamptz AND ` + column + `::timestamptz<(` + databaseClock + `)::timestamptz) ELSE false END`
	}
	// SQLite accepts malformed dates and rounds fractions. Validate the full
	// RFC3339 shape and calendar date, and retain equality to avoid rounding
	// a fractionally future deadline into an expired one.
	fraction := `CASE WHEN substr(` + column + `,-1)='Z' THEN substr(` + column + `,20,length(` + column + `)-20) ELSE substr(` + column + `,20,length(` + column + `)-25) END`
	zone := `(substr(` + column + `,-1)='Z' OR (length(` + column + `)>=25 AND substr(` + column + `,-6,1) IN ('+','-') AND substr(` + column + `,-5) GLOB '[0-9][0-9]:[0-9][0-9]'))`
	return `CASE WHEN length(` + column + `)>=20 AND substr(` + column + `,1,19) GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]' AND date(substr(` + column + `,1,10),'+0 days')=substr(` + column + `,1,10) AND CAST(substr(` + column + `,12,2) AS INTEGER)<24 AND CAST(substr(` + column + `,15,2) AS INTEGER)<60 AND CAST(substr(` + column + `,18,2) AS INTEGER)<60 AND ` + zone + ` AND ((` + fraction + `)='' OR (substr((` + fraction + `),1,1)='.' AND length((` + fraction + `))>1 AND substr((` + fraction + `),2) NOT GLOB '*[^0-9]*')) THEN (julianday(` + column + `)<julianday(?) AND julianday(` + column + `)<julianday(` + databaseClock + `)) ELSE false END`
}

// supersedeTransferredTaskWakesTx preserves old delivery rows as audit history
// while preventing pending/expired notifications for the retired identity
// from being delivered after the task itself has moved.
func supersedeTransferredTaskWakesTx(tx *txHandle, from, taskID, to string, now time.Time) error {
	_, err := tx.Exec(`UPDATE wake_events SET status='superseded',ack_ref=?,lease_token='',lease_expires='',updated=?
		WHERE agent=? AND source_kind='ledger_task' AND source_id=?
		AND (status='pending' OR (status='leased' AND `+transferExpiryPredicate(tx, "lease_expires", "?")+`));`,
		"superseded:alias-transferred:"+to+"/"+taskID, now.UTC().Format(time.RFC3339), from, taskID, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	return err
}

// transferLeaseClock treats a lease as live until both the application and
// database clocks agree it has expired. This keeps preview and apply aligned
// when the application clock is ahead of the database.
func (s *SQLiteStore) transferLeaseClock(tx *txHandle) (time.Time, error) {
	now := s.clock().UTC()
	databaseNow, err := s.databaseClockTime(tx)
	if err != nil {
		return time.Time{}, err
	}
	if databaseNow.Before(now) {
		now = databaseNow
	}
	// SQL comparisons receive whole-second RFC3339 values; plan against the
	// same boundary so preview never calls an equality-bound lease expired.
	return now.Truncate(time.Second), nil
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
		if err != nil || !exp.Before(now) {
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
	TransferID       string `json:"transfer_id"`
	FromAgent        string `json:"from_agent"`
	FromTaskID       string `json:"from_task_id"`
	ToAgent          string `json:"to_agent"`
	ToTaskID         string `json:"to_task_id"`
	ResponsibleParty string `json:"responsible_party"`
	Collision        bool   `json:"collision"`
	RowIdentity      string `json:"row_identity"`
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
	if err := requireTaskTransferSchema(tx, dryRun); err != nil {
		return rep, err
	}
	lock := ""
	if !dryRun && s.dialect().name == "sqlite" {
		if _, err := tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return rep, fmt.Errorf("routerstore: reverse write lock: %w", err)
		}
	} else if !dryRun {
		if err := lockTaskTransferLanes(tx, from, to); err != nil {
			return rep, fmt.Errorf("routerstore: reverse generation lock: %w", err)
		}
		lock = " FOR UPDATE"
	}
	q, err := tx.Query(`SELECT transfer_id,row_identity,from_agent,from_task_id,to_agent,to_task_id,responsible_party,collision FROM task_transfer_custody WHERE from_agent=? AND to_agent=? AND active=1 ORDER BY transfer_id;`, from, to)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list transfer audits: %w", err)
	}
	latest := map[string]transferAudit{}
	for q.Next() {
		var a transferAudit
		var collision int
		if err := q.Scan(&a.TransferID, &a.RowIdentity, &a.FromAgent, &a.FromTaskID, &a.ToAgent, &a.ToTaskID, &a.ResponsibleParty, &collision); err != nil {
			q.Close()
			return rep, err
		}
		a.Collision = collision != 0
		if _, duplicate := latest[a.ToTaskID]; duplicate {
			return rep, fmt.Errorf("routerstore: ambiguous active transfer custody for %s/%s", to, a.ToTaskID)
		}
		latest[a.ToTaskID] = a
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
	}
	// Old transfer audits have no immutable row identity. Preserve visibility
	// of a possible surviving row without treating the old label as proof that
	// a current task is the same one.
	legacyRows, err := tx.Query(`SELECT reason FROM task_lease_log WHERE agent=? AND op=? UNION ALL SELECT reason FROM task_transfer_legacy_audit WHERE agent=? AND op=?;`, to, TaskTransferOp, to, TaskTransferOp)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list legacy transfer audits: %w", err)
	}
	legacy := map[string]transferAudit{}
	for legacyRows.Next() {
		var raw string
		var a transferAudit
		if err := legacyRows.Scan(&raw); err != nil {
			_ = legacyRows.Close()
			return rep, err
		}
		if err := json.Unmarshal([]byte(raw), &a); err != nil || a.FromAgent == "" || a.ToAgent == "" || a.FromTaskID == "" || a.ToTaskID == "" {
			rep.LegacyEvidenceIncomplete = true
			continue
		}
		if a.RowIdentity == "" && a.FromAgent == from && a.ToAgent == to {
			if _, hasCurrent := latest[a.ToTaskID]; !hasCurrent {
				legacy[a.ToTaskID] = a
			}
		}
	}
	if err := legacyRows.Err(); err != nil {
		_ = legacyRows.Close()
		return rep, err
	}
	if err := legacyRows.Close(); err != nil {
		return rep, err
	}
	legacyIDs := make([]string, 0, len(legacy))
	for id := range legacy {
		legacyIDs = append(legacyIDs, id)
	}
	sort.Strings(legacyIDs)
	for _, id := range legacyIDs {
		a := legacy[id]
		var status string
		err := tx.QueryRow(`SELECT status FROM tasks WHERE agent=? AND task_id=?`, to, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return rep, err
		}
		rep.Skipped++
		rep.Transfers = append(rep.Transfers, TaskTransfer{FromAgent: to, FromTaskID: id, ToAgent: from, ToTaskID: a.FromTaskID, Status: status, Outcome: "skipped-identity", Detail: "legacy transfer record cannot establish the current row identity", Collision: a.Collision})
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
	now, err := s.transferLeaseClock(tx)
	if err != nil {
		return rep, err
	}
	for _, a := range audits {
		task, _, err := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`+lock+`;`, to, a.ToTaskID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return rep, err
		}
		owns, err := transferAuditOwnsTask(tx, a)
		if err != nil {
			return rep, err
		}
		if !owns {
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, TaskTransfer{FromAgent: to, FromTaskID: a.ToTaskID, ToAgent: from, ToTaskID: a.FromTaskID, Status: task.Status, Outcome: "skipped-identity", Detail: "transfer audit does not establish the current row identity", Collision: a.Collision})
			continue
		}
		var token, expires string
		if err := tx.QueryRow(`SELECT lease_token,lease_expires FROM tasks WHERE agent=? AND task_id=?;`, to, a.ToTaskID).Scan(&token, &expires); err != nil {
			return rep, err
		}
		states[a.ToTaskID] = reverseState{task: task}
		if exp, perr := time.Parse(time.RFC3339, expires); token != "" && (perr != nil || !exp.Before(now)) {
			held[a.ToTaskID], reasons[a.ToTaskID] = true, "live lease"
		}
		liveWake, err := taskWakeLeaseActiveTx(tx, to, a.ToTaskID, now, !dryRun)
		if err != nil {
			return rep, fmt.Errorf("routerstore: inspect reverse wake leases: %w", err)
		}
		if liveWake {
			held[a.ToTaskID], reasons[a.ToTaskID] = true, "live wake-delivery lease"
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
	q, err = tx.Query(`SELECT task_id,blocked_by FROM tasks WHERE agent=? AND blocked_by<>'';`, to)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list successor dependencies: %w", err)
	}
	for q.Next() {
		var id, dependency string
		if err := q.Scan(&id, &dependency); err != nil {
			_ = q.Close()
			return rep, err
		}
		if _, moving := states[id]; !moving {
			if _, reversible := states[dependency]; reversible {
				held[dependency], reasons[dependency] = true, "successor-owned dependent remains"
			}
		}
	}
	if err := q.Err(); err != nil {
		_ = q.Close()
		return rep, err
	}
	if err := q.Close(); err != nil {
		return rep, err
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
		if !dryRun {
			blocked := states[a.ToTaskID].task.BlockedBy
			if orig, ok := original[blocked]; ok {
				blocked = orig
			}
			if err := scopedTaskMove(tx, to, a.ToTaskID, from, a.FromTaskID, blocked); err != nil {
				return TaskTransferReport{From: to, To: from}, err
			}
		}
		t, err := s.reverseTaskTx(tx, a, original, actor, reason, dryRun)
		if err != nil {
			return TaskTransferReport{From: to, To: from, DryRun: dryRun}, err
		}
		if (!dryRun && t.Outcome != "moved") || (dryRun && t.Outcome != "would-move") {
			return TaskTransferReport{From: to, To: from, DryRun: dryRun}, fmt.Errorf("routerstore: reverse changed during drain; transaction rolled back")
		}
		if !dryRun {
			if err := clearTaskMoveScope(tx, to, a.ToTaskID, from, a.FromTaskID); err != nil {
				return TaskTransferReport{From: to, To: from}, err
			}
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
		if err := s.wakeMovedTasks(tx, rep.Transfers, from, s.clock().UTC()); err != nil {
			return TaskTransferReport{From: to, To: from}, err
		}
		if err := tx.Commit(); err != nil {
			return TaskTransferReport{From: to, To: from}, fmt.Errorf("routerstore: reverse commit: %w", err)
		}
	}
	return rep, nil
}

func transferAuditOwnsTask(tx *txHandle, a transferAudit) (bool, error) {
	// Legacy audit rows lack an identity and cannot establish row custody.
	if a.RowIdentity == "" {
		return false, nil
	}
	var identity string
	err := tx.QueryRow(`SELECT row_identity FROM tasks WHERE agent=? AND task_id=?`, a.ToAgent, a.ToTaskID).Scan(&identity)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: read reversal task identity: %w", err)
	}
	return identity == a.RowIdentity, nil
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
	owns, err := transferAuditOwnsTask(tx, a)
	if err != nil {
		return out, err
	}
	if !owns {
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
	now, err := s.transferLeaseClock(tx)
	if err != nil {
		return out, err
	}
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
		if exp, perr := time.Parse(time.RFC3339, expires); token != "" && (perr != nil || !exp.Before(now)) {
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
	dbNow := s.databaseClockSQL()
	// responsible_party returns to the alias only where the forward move rewrote it.
	set, args := "", []any{a.FromAgent, a.FromTaskID, string(timeline), blockedBy}
	if a.ResponsibleParty == a.FromAgent {
		set = `,responsible_party=CASE WHEN responsible_party=? THEN ? ELSE responsible_party END`
		args = append(args, a.ToAgent, a.FromAgent)
	}
	res, err := tx.Exec(`UPDATE tasks SET agent=?,task_id=?,timeline=?,blocked_by=?`+set+`
		WHERE agent=? AND task_id=? AND (lease_token='' OR `+transferExpiryPredicate(tx, "lease_expires", dbNow)+`);`,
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
	if _, err = tx.Exec(`UPDATE state SET key=? WHERE key=?;`, receiptKey(a.FromAgent, a.FromTaskID), receiptKey(a.ToAgent, a.ToTaskID)); err != nil {
		return out, fmt.Errorf("routerstore: reverse receipt of %s/%s: %w", a.ToAgent, a.ToTaskID, err)
	}
	var closed bool
	if err := tx.QueryRow(`SELECT active=0 FROM task_transfer_custody WHERE transfer_id=? AND row_identity=?`, a.TransferID, a.RowIdentity).Scan(&closed); err != nil {
		return out, fmt.Errorf("routerstore: close transfer custody: %w", err)
	}
	if !closed {
		return out, fmt.Errorf("routerstore: transfer custody changed during reversal")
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
