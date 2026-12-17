package routerstore

import (
	"fmt"
	"strings"
	"time"
)

const (
	LaneWorking      = "WORKING"
	LaneAssigned     = "ASSIGNED"
	LaneIdleWithWork = "IDLE_WITH_WORK"
	LaneBlocked      = "BLOCKED"
	LaneUnroutable   = "UNROUTABLE"
	LaneComplete     = "COMPLETE"
)

type LaneOperationalState struct {
	Agent                       string        `json:"agent"`
	Classification              string        `json:"classification"`
	Runnable                    RunnableState `json:"runnable"`
	LiveLeases                  int           `json:"live_leases"`
	RecentMutation              bool          `json:"recent_task_record_mutation"`
	BlockedWork                 int           `json:"blocked_work"`
	WakeRoutable                bool          `json:"wake_routable"`
	UnresolvedWakeFailures      int           `json:"unresolved_wake_failures"`
	TerminalWakeFailures        int           `json:"terminal_wake_failures"`
	CompletionIntegrityFailures int           `json:"completion_integrity_failures"`
}

// ClassifyLane is the sole operational-state classifier for Horus and the
// reconciler. wakeRoutable is supplied by the runtime wake registry; process
// existence and thread heartbeat are intentionally not accepted as inputs.
func (s *SQLiteStore) ClassifyLane(agent string, wakeRoutable bool, recentWithin time.Duration) (LaneOperationalState, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return LaneOperationalState{}, fmt.Errorf("%w: routerstore: lane agent is required", ErrInvalidInput)
	}
	if recentWithin <= 0 {
		recentWithin = 5 * time.Minute
	}
	now := s.clock().UTC()
	runnable, err := s.RunnableFor(agent)
	if err != nil {
		return LaneOperationalState{}, err
	}
	out := LaneOperationalState{Agent: agent, Runnable: runnable, WakeRoutable: wakeRoutable}

	cutoff := now.Add(-recentWithin).Format(time.RFC3339)
	var workingItems, assignedItems, recentWorkingItems, liveTaskLeases, recentTaskLeases int
	if err = s.db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN status='working' AND lease_token<>'' AND lease_expires>? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='claimed' AND lease_token<>'' AND lease_expires>? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='working' AND lease_token<>'' AND lease_expires>? AND lease_updated>=? THEN 1 ELSE 0 END),0)
		FROM items WHERE to_agent=?;`, now.Format(time.RFC3339), now.Format(time.RFC3339), now.Format(time.RFC3339), cutoff, agent).
		Scan(&workingItems, &assignedItems, &recentWorkingItems); err != nil {
		return LaneOperationalState{}, fmt.Errorf("routerstore: classify item leases: %w", err)
	}
	if err = s.db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN lease_token<>'' AND lease_expires>? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN lease_token<>'' AND lease_expires>? AND updated>=? THEN 1 ELSE 0 END),0)
		FROM tasks WHERE agent=? AND status='in-progress';`, now.Format(time.RFC3339), now.Format(time.RFC3339), cutoff, agent).
		Scan(&liveTaskLeases, &recentTaskLeases); err != nil {
		return LaneOperationalState{}, fmt.Errorf("routerstore: classify task leases: %w", err)
	}
	out.LiveLeases = workingItems + assignedItems + liveTaskLeases
	out.RecentMutation = recentWorkingItems > 0 || recentTaskLeases > 0

	if err = s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM items i WHERE i.to_agent=? AND (i.status='blocked' OR (i.status='open' AND NOT `+actionableItemDependency("i")+`))) +
		(SELECT COUNT(*) FROM tasks t WHERE t.agent=? AND (t.status='blocked' OR (t.status IN ('pending','in-progress') AND NOT `+actionableTaskDependency("t")+`)));`, agent, agent).
		Scan(&out.BlockedWork); err != nil {
		return LaneOperationalState{}, fmt.Errorf("routerstore: classify blockers: %w", err)
	}
	if out.TerminalWakeFailures, out.UnresolvedWakeFailures, err = s.laneWakeFailures(agent); err != nil {
		return LaneOperationalState{}, err
	}
	if err = s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM items WHERE to_agent=? AND status='dead_letter') +
		(SELECT COUNT(*) FROM requirements WHERE owner=? AND status='satisfied' AND (commit_ref='' OR tests_ref='' OR security_ref='' OR design_ref='' OR deployment_ref='' OR production_ref='')) +
		(SELECT COUNT(*) FROM tasks WHERE agent=? AND status='done' AND result_ref='' AND `+postEnforcementTaskPredicate("tasks")+`)`,
		agent, agent, agent).Scan(&out.CompletionIntegrityFailures); err != nil {
		return LaneOperationalState{}, fmt.Errorf("routerstore: classify completion integrity: %w", err)
	}

	out.Classification = out.classify()
	return out, nil
}

func (l LaneOperationalState) classify() string {
	switch {
	case l.RecentMutation:
		return LaneWorking
	case l.LiveLeases > 0:
		return LaneAssigned
	case l.CompletionIntegrityFailures > 0:
		return LaneBlocked
	case l.Runnable.Runnable && (!l.WakeRoutable || l.UnresolvedWakeFailures > 0):
		return LaneUnroutable
	case l.Runnable.Runnable:
		return LaneIdleWithWork
	case l.UnresolvedWakeFailures > 0 || l.CompletionIntegrityFailures > 0:
		return LaneBlocked
	case l.BlockedWork > 0:
		return LaneBlocked
	default:
		return LaneComplete
	}
}

// WithoutLedgerWork is the lane as seen by a one-pass worker (ADR-079 D3),
// which never starts ledger tasks: they cannot make it runnable, so a lane whose
// only work is ledger tasks is not IDLE_WITH_WORK for wake purposes. Use it for
// "can a worker start" decisions only; the stored state, boards and the
// completion gate keep the full ledger.
func (l LaneOperationalState) WithoutLedgerWork() LaneOperationalState {
	r := &l.Runnable
	r.ActionableLedgerTasks = 0
	r.Runnable = r.OpenRouterItems > 0 || r.UnmetRequirements > 0 || r.RequirementAuditNeeded
	l.Classification = l.classify()
	return l
}

// laneWakeFailures preserves every historical failure while requiring
// strictly newer successful durable work to resolve its routing effect. No
// process, heartbeat, clock tick or manual readiness flag is an input.
func (s *SQLiteStore) laneWakeFailures(agent string) (int, int, error) {
	var latest time.Time
	// Item closed is a terminal transition timestamp, not a mutable metadata touch.
	// Empty/default results and unfenced legacy/admin-only rows are not success.
	// The two-argument trim is supported by SQLite and PostgreSQL. Pass the
	// Unicode White_Space set used by strings.TrimSpace as data, keeping result
	// bodies in the database rather than transferring them to this projection.
	const completionWhitespace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
	rows, err := s.db.Query(`SELECT closed FROM items WHERE to_agent=? AND status='completed'
 AND attempts>0 AND TRIM(result, ?) NOT IN ('', '(completed without result)')`, agent, completionWhitespace)
	if err != nil {
		return 0, 0, fmt.Errorf("routerstore: lane item completion evidence: %w", err)
	}
	for rows.Next() {
		var stamp string
		if err = rows.Scan(&stamp); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if t, e := time.Parse(time.RFC3339Nano, stamp); e == nil && t.After(latest) {
			latest = t
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	// A task's updated can be changed after completion. Require its acknowledged
	// fenced claim as well as done/result; the earlier timestamp is a conservative
	// lower bound on that successful run. Metadata edits cannot move this bound.
	rows, err = s.db.Query(`SELECT t.updated,w.updated FROM tasks t JOIN wake_events w
 ON w.agent=t.agent AND w.source_kind='ledger_task' AND w.source_id=t.task_id
 WHERE t.agent=? AND t.status='done' AND t.attempts>0 AND TRIM(t.result_ref)<>''
 AND w.status='acked' AND substr(w.ack_ref,1,length('task-lease:'||t.agent||':'||t.task_id||':'))='task-lease:'||t.agent||':'||t.task_id||':'
 AND length(w.ack_ref)>length('task-lease:'||t.agent||':'||t.task_id||':')`, agent)
	if err != nil {
		return 0, 0, fmt.Errorf("routerstore: lane task completion evidence: %w", err)
	}
	for rows.Next() {
		var done, claim string
		if err = rows.Scan(&done, &claim); err != nil {
			rows.Close()
			return 0, 0, err
		}
		d, de := time.Parse(time.RFC3339Nano, done)
		c, ce := time.Parse(time.RFC3339Nano, claim)
		if de != nil || ce != nil {
			continue
		}
		if c.Before(d) {
			d = c
		}
		if d.After(latest) {
			latest = d
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	// A later acknowledged wake is direct evidence the wake path works: AckWakeEvent
	// only accepts a validated store-action ref (router claim or task lease), so
	// lanes that finish work without tripping the two paths above still resolve.
	rows, err = s.db.Query(`SELECT updated FROM wake_events WHERE agent=? AND status='acked'`, agent)
	if err != nil {
		return 0, 0, fmt.Errorf("routerstore: lane acked wake evidence: %w", err)
	}
	for rows.Next() {
		var stamp string
		if err = rows.Scan(&stamp); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if t, e := time.Parse(time.RFC3339Nano, stamp); e == nil && t.After(latest) {
			latest = t
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	// A recipient acknowledgement (items.acked_at) is the lane's own action:
	// Facade.AckItem is recipient-only (no delegation), so no other agent can
	// stamp it. An attended session that reads its inbox without claiming under
	// a lease leaves no wake ack, yet proves the lane consumes it. Closes are
	// NOT used: items record no closer and CloseItem allows close:any.
	rows, err = s.db.Query(`SELECT acked_at FROM items WHERE to_agent=? AND acked_at<>''`, agent)
	if err != nil {
		return 0, 0, fmt.Errorf("routerstore: lane recipient ack evidence: %w", err)
	}
	for rows.Next() {
		var stamp string
		if err = rows.Scan(&stamp); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if t, e := time.Parse(time.RFC3339Nano, stamp); e == nil && t.After(latest) {
			latest = t
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	rows, err = s.db.Query(`SELECT updated FROM wake_events WHERE agent=? AND status='terminal_failed'`, agent)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	total, unresolved := 0, 0
	for rows.Next() {
		var stamp string
		if err = rows.Scan(&stamp); err != nil {
			return 0, 0, err
		}
		total++
		failed, e := time.Parse(time.RFC3339Nano, stamp)
		if e != nil || !latest.After(failed) {
			unresolved++
		}
	}
	return total, unresolved, rows.Err()
}

// WakeLatencySample is one item's or task's elapsed time from opened/created
// to FIRST claim (first_claimed_at, set once by the first claim, migration
// v27), the M0 charter's T4 delivery+claim latency measurement. Kind is "item"
// or "task"; lanes close items without claiming, so item samples are sparse in
// production while tasks (claim-id) carry the real signal. For tasks, Agent is
// tasks.agent and Opened is tasks.created.
type WakeLatencySample struct {
	Kind           string  `json:"kind,omitempty"`
	ID             string  `json:"id"`
	Agent          string  `json:"agent"`
	Opened         string  `json:"opened"`
	FirstClaimedAt string  `json:"first_claimed_at"`
	LatencySeconds float64 `json:"latency_seconds"`
}

// WakeLatencySamples returns up to limit items, then up to limit tasks, that
// have a first-claim timestamp for agent (every agent if empty), newest-opened
// first within each kind. Rows first claimed before v27 have
// first_claimed_at=” (no backfill, by design) and are excluded, as are
// never-claimed rows. It deliberately does not read lease_updated: RenewLease
// and StartWork overwrite that column.
func (s *SQLiteStore) WakeLatencySamples(agent string, limit int) ([]WakeLatencySample, error) {
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	var out []WakeLatencySample
	for _, k := range []struct{ kind, sel, agentCol, openCol string }{
		{"item", `SELECT id, to_agent, opened, first_claimed_at FROM items`, "to_agent", "opened"},
		{"task", `SELECT task_id, agent, created, first_claimed_at FROM tasks`, "agent", "created"},
	} {
		query := k.sel + ` WHERE first_claimed_at <> ''`
		args := []any{}
		if agent != "" {
			query += ` AND ` + k.agentCol + ` = ?`
			args = append(args, agent)
		}
		query += ` ORDER BY ` + k.openCol + ` DESC LIMIT ?`
		args = append(args, limit)

		rows, err := s.db.Query(query, args...)
		if err != nil {
			return nil, fmt.Errorf("routerstore: wake latency samples: %w", err)
		}
		for rows.Next() {
			smp := WakeLatencySample{Kind: k.kind}
			if err := rows.Scan(&smp.ID, &smp.Agent, &smp.Opened, &smp.FirstClaimedAt); err != nil {
				rows.Close()
				return nil, fmt.Errorf("routerstore: scan wake latency sample: %w", err)
			}
			o, oerr := time.Parse(time.RFC3339, smp.Opened)
			u, uerr := time.Parse(time.RFC3339, smp.FirstClaimedAt)
			if oerr == nil && uerr == nil {
				smp.LatencySeconds = u.Sub(o).Seconds()
			}
			out = append(out, smp)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
