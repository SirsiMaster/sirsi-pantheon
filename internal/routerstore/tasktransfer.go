package routerstore

import (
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
	From       string         `json:"from"`
	To         string         `json:"to"`
	DryRun     bool           `json:"dry_run"`
	Moved      int            `json:"moved"`
	WouldMove  int            `json:"would_move"`
	Skipped    int            `json:"skipped"`
	Collisions int            `json:"collisions"`
	Transfers  []TaskTransfer `json:"transfers"`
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
	from, to, actor, reason = strings.TrimSpace(from), strings.TrimSpace(to), strings.TrimSpace(actor), strings.TrimSpace(reason)
	rep := TaskTransferReport{From: from, To: to, DryRun: dryRun, Transfers: []TaskTransfer{}}
	if from == "" || to == "" || from == to {
		return rep, fmt.Errorf("%w: task transfer needs two different agents", ErrInvalidInput)
	}
	if actor == "" || reason == "" {
		return rep, fmt.Errorf("%w: task transfer needs an actor and a reason", ErrReasonRequired)
	}
	type row struct{ id, status, token, expires string }
	var rows []row
	q, err := s.db.Query(`SELECT task_id,status,lease_token,lease_expires FROM tasks WHERE agent=? ORDER BY task_id;`, from)
	if err != nil {
		return rep, fmt.Errorf("routerstore: list %s tasks: %w", from, err)
	}
	for q.Next() {
		var r row
		if err := q.Scan(&r.id, &r.status, &r.token, &r.expires); err != nil {
			q.Close()
			return rep, err
		}
		rows = append(rows, r)
	}
	q.Close()
	taken := map[string]bool{}
	q, err = s.db.Query(`SELECT task_id FROM tasks WHERE agent=?;`, to)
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
	q.Close()
	// Collisions first: their dependents still under from get blocked_by
	// rewritten to the suffixed id before they move.
	// ponytail: a dependent moved in an EARLIER run while its colliding blocker was leased keeps the
	// bare id; real data has one collision and no dependents on it. Add a post-move rewrite if that changes.
	sort.SliceStable(rows, func(i, j int) bool { return taken[rows[i].id] && !taken[rows[j].id] })

	now := s.clock().UTC()
	for _, r := range rows {
		t := TaskTransfer{FromAgent: from, FromTaskID: r.id, ToAgent: to, ToTaskID: r.id, Status: r.status}
		if exp, perr := time.Parse(time.RFC3339, r.expires); r.token != "" && (perr != nil || exp.After(now)) {
			t.Outcome, t.Detail = "skipped-leased", "live lease until "+r.expires
			rep.Skipped++
			rep.Transfers = append(rep.Transfers, t)
			continue
		}
		if dryRun {
			t.ToTaskID = freeTaskID(r.id, from, taken)
			t.Collision = t.ToTaskID != r.id
			taken[t.ToTaskID] = true
			t.Outcome = "would-move"
			rep.WouldMove++
		} else {
			moved, merr := s.transferTask(from, r.id, to, actor, reason)
			if merr != nil {
				return rep, merr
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
	lock := ""
	if s.dialect().name == "sqlite" {
		if _, err = tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return out, fmt.Errorf("routerstore: transfer write lock: %w", err)
		}
	} else {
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
	out.Collision = out.ToTaskID != id
	now := s.clock().UTC()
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
	res, err := tx.Exec(`UPDATE tasks SET agent=?,task_id=?,timeline=?,
		responsible_party=CASE WHEN responsible_party=? THEN ? ELSE responsible_party END
		WHERE agent=? AND task_id=? AND (lease_token='' OR (lease_expires<=? AND lease_expires<=`+dbNow+`));`,
		to, out.ToTaskID, string(timeline), from, to, from, id, nowS)
	if err != nil {
		return out, fmt.Errorf("routerstore: transfer %s/%s: %w", from, id, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		out.Outcome, out.Detail = "skipped-leased", "leased while transferring"
		return out, nil
	}
	if out.Collision {
		if _, err = tx.Exec(`UPDATE tasks SET blocked_by=? WHERE agent=? AND blocked_by=?;`, out.ToTaskID, from, id); err != nil {
			return out, fmt.Errorf("routerstore: transfer dependents of %s/%s: %w", from, id, err)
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
	if err = tx.Commit(); err != nil {
		return out, fmt.Errorf("routerstore: transfer commit %s/%s: %w", from, id, err)
	}
	out.Outcome = "moved"
	return out, nil
}
