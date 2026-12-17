package routerstore

// Authoritative three-source work predicate — ADR-061 step 3.
//
// A lane may park only when this result is false. Session/process liveness is
// deliberately absent: a heartbeat says that a worker exists, never that work
// is absent or being executed.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// These expressions are the single executable definition of dependency
// actionability. Every runnable, claim, reconcile, and classification query
// composes them rather than retyping a subset.
func actionableItemDependency(alias string) string {
	return fmt.Sprintf(`(%[1]s.blocked_by='' OR EXISTS (SELECT 1 FROM items d WHERE d.id=%[1]s.blocked_by AND d.status IN ('closed','completed')))`, alias)
}

func actionableTaskDependency(alias string) string {
	return fmt.Sprintf(`(%[1]s.blocked_by='' OR EXISTS (SELECT 1 FROM tasks d WHERE d.agent=%[1]s.agent AND d.task_id=%[1]s.blocked_by AND d.status='done'))`, alias)
}

// actionableTaskPredicate names durable ledger work whether it is waiting for
// a worker or already held by one. That total keeps the three-source runnable
// predicate truthful while claimableTaskPredicate below controls dispatch.
func actionableTaskPredicate(alias string) string {
	return fmt.Sprintf(`%[1]s.status IN ('pending','in-progress') AND %[2]s`, alias, actionableTaskDependency(alias))
}

// claimableTaskPredicate is the single definition used by claim and wake
// backfill. A live/expired lease is not another worker's invitation; per-agent
// reconciliation clears expired leases before this predicate is evaluated.
//
// attempts < MaxRetriesPerItem lives here so the count, the wake backfill and the
// claim select agree: a task at the retry ceiling is refused by claim, so it must
// never read as claimable/dispatchable (it would wake a worker that can only
// report "claim-refused-no-claimable-task"). It stays actionable (visible to
// RunnableFor/ClassifyLane/doctor/task why) and is counted in ExhaustedLedgerTasks.
func claimableTaskPredicate(alias string) string {
	return fmt.Sprintf(`%s AND %s.lease_token='' AND %s.attempts<%d`, actionableTaskPredicate(alias), alias, alias, MaxRetriesPerItem)
}

// exhaustedTaskPredicate: actionable, unleased, and at the retry ceiling.
func exhaustedTaskPredicate(alias string) string {
	return fmt.Sprintf(`%s AND %s.lease_token='' AND %s.attempts>=%d`, actionableTaskPredicate(alias), alias, alias, MaxRetriesPerItem)
}

// dispatchableTaskPredicate is what a wake loop may START A WORKER for: a task
// that is claimable AND is the lane's own to do. Work assigned to the owner (an
// escrow step, a decision) or to another party cannot be done by this lane's
// consumer, so counting it would spawn a worker every cycle that can only
// achieve "no progress". claimableTaskPredicate stays the claim/backfill
// definition; this one only gates dispatch.
func dispatchableTaskPredicate(alias string) string {
	return fmt.Sprintf(`%[1]s AND (%[2]s.responsible_party IN ('','self') OR %[2]s.responsible_party=%[2]s.agent)`, claimableTaskPredicate(alias), alias)
}

// parkedItemTaskPredicate is the task-row half of a "parked" inbox item: the row
// holds no lease and no new run can claim it: status blocked, or pending/in-progress
// with an unresolved dependency or at the retry ceiling. Composed from the same
// predicates claim uses, never retyped.
func parkedItemTaskPredicate(alias string) string {
	return fmt.Sprintf(`%[1]s.lease_token='' AND (%[1]s.status='blocked'
		OR (%[1]s.status IN ('pending','in-progress') AND NOT %[2]s)
		OR (%[3]s))`, alias, actionableTaskDependency(alias), exhaustedTaskPredicate(alias))
}

const requirementAuditPrefix = "requirements:audit:"

// postEnforcementTaskPredicate scopes evidence admission to tasks updated on or
// after a real cutover timestamp. Empty/missing legacy state means "cutover not
// established" instead of comparing every RFC3339 timestamp greater than ”.
func postEnforcementTaskPredicate(alias string) string {
	return fmt.Sprintf(`(SELECT value FROM state WHERE key='operational_enforcement_since')<>'' AND %[1]s.updated>=(SELECT value FROM state WHERE key='operational_enforcement_since')`, alias)
}

// OperationalAgents returns every lane named by durable nonterminal work.
// Supervisors union this with configured adapters and live thread records so a
// missing registry entry cannot hide a stranded lane. The task union is also
// load-bearing recovery coverage: task-lease expiry is reconciled per agent, so
// a crashed holder must keep its lane enumerated until reconciliation repairs it.
func (s *SQLiteStore) OperationalAgents() ([]string, error) {
	rows, err := s.db.Query(`SELECT agent FROM (
		SELECT to_agent AS agent FROM items WHERE status IN ('open','claimed','working','blocked')
		UNION SELECT agent FROM tasks WHERE status NOT IN ('done','canceled','withdrawn')
		UNION SELECT owner AS agent FROM requirements WHERE status NOT IN ('satisfied','waived')
	) WHERE agent<>'' ORDER BY agent`)
	if err != nil {
		return nil, fmt.Errorf("routerstore: operational agents: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var agent string
		if err := rows.Scan(&agent); err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// RunnableState is the durable explanation for a lane's work predicate.
// Counts are returned instead of a bare boolean so Horus and the reconciler
// can report which store makes the lane runnable without reimplementing the
// predicate (and drifting from it).
type RunnableState struct {
	Agent                 string `json:"agent"`
	OpenRouterItems       int    `json:"open_router_items"`
	ActionableLedgerTasks int    `json:"actionable_ledger_tasks"`
	ClaimableLedgerTasks  int    `json:"claimable_ledger_tasks"`
	// DispatchableLedgerTasks is the subset of claimable tasks the lane itself
	// can work (see dispatchableTaskPredicate): the wake loop's task trigger.
	// Added 2026-10-01; an older service returns 0 here, which reads as "no task
	// trigger" (the previous behavior), never as spurious work.
	DispatchableLedgerTasks int `json:"dispatchable_ledger_tasks"`
	LeasedLedgerTasks       int `json:"leased_ledger_tasks"`
	// ExhaustedLedgerTasks are actionable, unleased tasks at the retry ceiling:
	// not claimable, not dispatchable, still counted in ActionableLedgerTasks so
	// the lane never reads COMPLETE while one waits for an operator.
	ExhaustedLedgerTasks int `json:"exhausted_ledger_tasks"`
	// ParkedOpenItems counts open inbox items to this agent that it acknowledged
	// and whose own task row (same id, same agent) no new run can claim (see
	// parkedItemTaskPredicate). The wake loop subtracts it from dispatch depth.
	// Added 2026-12-16; an older service omits it, which reads as 0 (every item
	// counts: the previous behavior). It is informational for every other reader:
	// OpenRouterItems and Runnable are unchanged.
	ParkedOpenItems        int  `json:"parked_open_items"`
	UnmetRequirements      int  `json:"unmet_requirements"`
	RequirementAuditNeeded bool `json:"requirement_audit_needed"`
	Runnable               bool `json:"runnable"`
}

// MarkRequirementAudit records that canon was enumerated for agent. The audit
// marker is distinct from the requirements themselves: an empty registry may
// mean "audited and empty" or "never audited", and only the former may permit
// COMPLETE/parked state.
func (s *SQLiteStore) MarkRequirementAudit(agent, evidenceRef string) error {
	agent = strings.TrimSpace(agent)
	evidenceRef = strings.TrimSpace(evidenceRef)
	if agent == "" {
		return fmt.Errorf("%w: routerstore: requirement audit agent is required", ErrInvalidInput)
	}
	if evidenceRef == "" {
		return fmt.Errorf("%w: routerstore: requirement audit evidence reference is required", ErrInvalidInput)
	}
	value := fmt.Sprintf("audited_at=%s evidence=%s", s.clock().UTC().Format(time.RFC3339), evidenceRef)
	_, err := s.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value;`, requirementAuditPrefix+agent, value)
	if err != nil {
		return fmt.Errorf("routerstore: mark requirement audit for %s: %w", agent, err)
	}
	return nil
}

func requirementAuditExistsTx(tx *txHandle, agent string) (bool, error) {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM state WHERE key=? AND value<>'';`, requirementAuditPrefix+agent).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// RunnableFor evaluates router inbox, task ledger, and canonical requirement
// registry in one serialized read transaction. Callers MUST consume this API;
// duplicating any subset of its SQL would recreate the contradictory surfaces
// ADR-061 exists to eliminate.
func (s *SQLiteStore) RunnableFor(agent string) (RunnableState, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return RunnableState{}, fmt.Errorf("%w: routerstore: runnable agent is required", ErrInvalidInput)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	state := RunnableState{Agent: agent}
	// An item with a dependency is actionable only after that dependency has a
	// terminal disposition. A missing dependency fails closed as non-actionable.
	if err = tx.QueryRow(`SELECT COUNT(*) FROM items i WHERE i.to_agent=? AND i.status='open' AND `+actionableItemDependency("i")+`;`, agent).Scan(&state.OpenRouterItems); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable router items: %w", err)
	}

	if err = tx.QueryRow(`SELECT COUNT(*) FROM tasks t WHERE t.agent=? AND `+actionableTaskPredicate("t")+`;`, agent).
		Scan(&state.ActionableLedgerTasks); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable ledger tasks: %w", err)
	}
	if err = tx.QueryRow(`SELECT COUNT(*) FROM tasks t WHERE t.agent=? AND `+claimableTaskPredicate("t")+`;`, agent).
		Scan(&state.ClaimableLedgerTasks); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable claimable ledger tasks: %w", err)
	}
	if err = tx.QueryRow(`SELECT COUNT(*) FROM tasks t WHERE t.agent=? AND `+exhaustedTaskPredicate("t")+`;`, agent).
		Scan(&state.ExhaustedLedgerTasks); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable exhausted ledger tasks: %w", err)
	}
	state.LeasedLedgerTasks = state.ActionableLedgerTasks - state.ClaimableLedgerTasks - state.ExhaustedLedgerTasks
	if err = tx.QueryRow(`SELECT COUNT(*) FROM tasks t WHERE t.agent=? AND `+dispatchableTaskPredicate("t")+`;`, agent).
		Scan(&state.DispatchableLedgerTasks); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable dispatchable ledger tasks: %w", err)
	}

	if err = tx.QueryRow(`SELECT COUNT(*) FROM items i JOIN tasks t ON t.agent=i.to_agent AND t.task_id=i.id
		WHERE i.to_agent=? AND i.status='open' AND i.acked_at<>'' AND `+parkedItemTaskPredicate("t")+`;`, agent).
		Scan(&state.ParkedOpenItems); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable parked open items: %w", err)
	}

	if err = tx.QueryRow(`SELECT COUNT(*) FROM requirements
		WHERE owner=? AND status NOT IN ('satisfied','waived');`, agent).
		Scan(&state.UnmetRequirements); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable requirements: %w", err)
	}
	audited, err := requirementAuditExistsTx(tx, agent)
	if err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable requirement audit: %w", err)
	}
	state.RequirementAuditNeeded = !audited
	state.Runnable = state.OpenRouterItems > 0 || state.ActionableLedgerTasks > 0 ||
		state.UnmetRequirements > 0 || state.RequirementAuditNeeded
	if err := tx.Commit(); err != nil {
		return RunnableState{}, fmt.Errorf("routerstore: runnable commit: %w", err)
	}
	return state, nil
}
