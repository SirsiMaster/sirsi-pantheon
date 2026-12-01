package routerstore

// Fenced-lease lifecycle — Phase 2 Dispatch Contract §2b axioms 1–3 (ADR-035).
//
// The routerstore is the ONLY executable dispatch authority. Claim is the only
// door to execution (pull stays read-only observation); every lifecycle
// mutation is atomic (BEGIN IMMEDIATE) and fenced on the lease token IN THE
// WHERE CLAUSE, so there is no check→update race window. Terminal states are
// terminal: "give up" is a dead_letter with metadata, never an item left open
// forever — the structural negation of the 19,195-sessions/0-closed incident.

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Lifecycle states (§2b axiom 1). "closed" remains valid as the legacy
// terminal state carried by mirrored file items (Phase-1 fidelity).
const (
	StatusOpen       = "open"
	StatusClaimed    = "claimed"
	StatusWorking    = "working"
	StatusBlocked    = "blocked"
	StatusDeadLetter = "dead_letter"
	StatusCompleted  = "completed"
	StatusClosed     = "closed" // legacy terminal (file-router vocabulary)
)

// IsTerminal reports whether a status is terminal. Terminal states are
// terminal — no lifecycle op may leave one (only a human ForceOwner reopen).
func IsTerminal(status string) bool {
	return status == StatusDeadLetter || status == StatusCompleted || status == StatusClosed
}

// Budgets & backpressure (§2b axiom 7). Vars, not consts, so tests can
// tighten them; production callers treat them as configuration defaults.
var (
	// MaxConcurrentClaimsPerTarget caps live leases held per target agent.
	MaxConcurrentClaimsPerTarget = 2
	// MaxRetriesPerItem is the attempts ceiling before an item dead-letters.
	MaxRetriesPerItem = 3
	// MaxTotalActive caps items in claimed/working across the whole store.
	MaxTotalActive = 200
	// MaxLeaseTTL is the hard ceiling for every item/task claim and renewal.
	// Legitimate long work renews periodically; no caller may suppress recovery
	// for an arbitrary duration by minting a year-long lease.
	MaxLeaseTTL = 30 * time.Minute
)

func boundedLeaseTTL(ttl time.Duration) (time.Duration, error) {
	if ttl <= 0 {
		return 10 * time.Minute, nil
	}
	if ttl > MaxLeaseTTL {
		return 0, fmt.Errorf("%w: routerstore: lease ttl %s exceeds maximum %s; renew bounded leases for long work", ErrInvalidInput, ttl, MaxLeaseTTL)
	}
	return ttl, nil
}

// Lifecycle errors.
var (
	// ErrNoWork means the agent's inbox has no claimable open item.
	ErrNoWork = errors.New("routerstore: no open item to claim")
	// ErrNoClaimableTask is the TASK-ledger counterpart of ErrNoWork.
	//
	// It exists because the two sources are independent: an agent can have an
	// empty inbox and a full task ledger at the same time. Returning ErrNoWork
	// ("no open ITEM to claim") from the task path told such an agent it had no
	// work, which is false about the source it just queried.
	//
	// Measured cost, 2026-08-07: codex-finalwishes held two pending, unblocked,
	// unleased, zero-attempt task rows — provably claimable, verified by running
	// the claim by hand — read this message as "the store will not let me claim",
	// and escalated to the owner for "router-store repair" that was never needed.
	// The message names the ledger and the verb so the next agent does not.
	ErrNoClaimableTask = errors.New("routerstore: no claimable task in the ledger (rows may be done, blocked on an unfinished dependency, already leased, or at the retry ceiling; `router task list <agent>` shows which — note this is the TASK ledger, separate from the inbox; a row stuck at the retry ceiling is cleared with `router task reset-attempts <agent> <task-id>`, not a store repair)")
	// ErrLeaseInvalid means the token is missing, expired, or mismatched —
	// including an expired worker trying to complete newer-leased work.
	ErrLeaseInvalid = errors.New("routerstore: lease token invalid, expired, or superseded")
	// ErrLeaseHeld means another worker holds an unexpired lease on the task, so a
	// lane-side retirement (WithdrawTask) is refused. Wait for expiry or release.
	ErrLeaseHeld = errors.New("routerstore: task is held under a live lease")
	// ErrTerminal means the item is in a terminal state; terminal is terminal.
	ErrTerminal = errors.New("routerstore: item is in a terminal state")
	// ErrBudgetExceeded means a §2b budget (concurrent claims, total active)
	// refused the operation. Back off; do not retry in a tight loop.
	ErrBudgetExceeded = errors.New("routerstore: dispatch budget exceeded")
	// ErrReasonRequired guards the human-only override path.
	ErrReasonRequired = errors.New("routerstore: --force-owner requires an explicit reason")
)

// Lease is executable ownership of one item, held by one agent, until expiry.
type Lease struct {
	ItemID  string
	Agent   string
	Token   string
	Expires time.Time
}

// newToken returns a 128-bit random hex fence token.
func newToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("routerstore: token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// databaseClockSQL uses the database clock for production fences. The private
// injected clock models that clock in deterministic tests; no production
// construction path sets it.
func (s *SQLiteStore) databaseClockSQL() string {
	if s.databaseNow != nil {
		return "'" + s.databaseNow().UTC().Format(time.RFC3339) + "'"
	}
	if s.now != nil && !s.realDatabaseClock {
		return "'" + s.clock().UTC().Format(time.RFC3339) + "'"
	}
	if s.dialect().name == "postgres" {
		return `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`
	}
	return `strftime('%Y-%m-%dT%H:%M:%SZ','now')`
}

// databaseClockTime samples the same authority used by lease predicates.
func (s *SQLiteStore) databaseClockTime(tx *txHandle) (time.Time, error) {
	var value string
	if err := tx.QueryRow(`SELECT ` + s.databaseClockSQL()).Scan(&value); err != nil {
		return time.Time{}, fmt.Errorf("routerstore: read database clock: %w", err)
	}
	valueTime, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("routerstore: parse database clock: %w", err)
	}
	return valueTime, nil
}

// beginImmediate opens a write transaction that takes the write lock up front
// (SQLite BEGIN IMMEDIATE), so every lifecycle mutation serializes cleanly
// under WAL instead of failing mid-transaction on lock upgrade.
func (s *SQLiteStore) beginImmediate() (*txHandle, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	// database/sql has no IMMEDIATE knob; with MaxOpenConns(1) + busy_timeout
	// the single connection serializes writers, which is the property we need.
	return tx, nil
}

// ClaimNext atomically claims the oldest open item addressed to agent and
// returns its fenced lease. It is the ONLY transition into executable
// ownership (§2b axiom 3). Order of checks inside one transaction:
//
//  1. Reclaim expired leases store-wide (crash-safe self-heal; an item whose
//     holder died returns to open — or dead-letters when attempts are spent).
//  2. Circuit breakers (global, target) — a tripped breaker pauses dispatch.
//  3. Budgets — per-target concurrent claims and total active work.
//  4. Claim: status open→claimed with a fresh token, guarded in the UPDATE.
func (s *SQLiteStore) ClaimNext(agent string, ttl time.Duration) (*Lease, error) {
	// Retry the WHOLE transaction under READONLY contention. ClaimNext is the only
	// transition into executable ownership, so a lane that loses this race does not
	// merely retry later — it silently fails to pick up work at all.
	//
	// Contention arrives as SQLITE_READONLY(8), never SQLITE_BUSY(5), so the DSN's
	// busy_timeout never engages (see writeretry.go). The transaction body must
	// re-run rather than a single statement: SQLite frequently surfaces the lock
	// failure at Commit, and nothing is committed on the failing path, so a re-run
	// observes no partial work. A fresh token is minted per attempt because
	// claimNextOnce generates it inside the body.
	//
	// Budget and breaker errors are not contention, so retryWrite returns them
	// immediately rather than burning the budget on a decision that will not change.
	var out *Lease
	err := s.retryWrite(func() error {
		l, err := s.claimNextOnce(agent, ttl)
		if err != nil {
			return err
		}
		out = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ClaimItem atomically claims the exact open item addressed to agent. It is a
// selection fence for bounded workers: a caller may never substitute an older
// inbox item merely because it sorts first. Eligibility remains identical to
// ClaimNext, including expired-lease recovery, circuit breakers, budgets, and
// dependency enforcement.
func (s *SQLiteStore) ClaimItem(agent, id string, ttl time.Duration) (*Lease, error) {
	var out *Lease
	err := s.retryWrite(func() error {
		l, err := s.claimItemOnce(agent, id, ttl)
		if err != nil {
			return err
		}
		out = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// claimItemOnce is one retriable ClaimItem transaction. Never call it outside
// ClaimItem: readonly contention must repeat the complete decision.
func (s *SQLiteStore) claimItemOnce(agent, id string, ttl time.Duration) (*Lease, error) {
	return s.claimItemSessionOnce(agent, id, ttl, "")
}

func (s *SQLiteStore) claimItemSessionOnce(agent, id string, ttl time.Duration, session string) (*Lease, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, fmt.Errorf("%w: routerstore: ClaimItem: agent is required", ErrInvalidInput)
	}
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: routerstore: ClaimItem: item id is required", ErrInvalidInput)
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
	now := s.clock()
	tx, err := s.beginImmediate()
	if err != nil {
		return nil, fmt.Errorf("routerstore: ClaimItem: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.laneClaimGateTx(tx, agent); err != nil {
		return nil, err
	}

	if err = s.reclaimExpiredTx(tx, now); err != nil {
		return nil, err
	}
	if err = s.breakerGateTx(tx, now, "global", "target:"+agent); err != nil {
		return nil, err
	}
	var active int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM items WHERE status IN ('claimed','working');`).Scan(&active); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimItem: count active: %w", err)
	}
	if active >= MaxTotalActive {
		return nil, fmt.Errorf("%w: %d items already active (max %d)", ErrBudgetExceeded, active, MaxTotalActive)
	}
	var mine int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM items WHERE status IN ('claimed','working') AND claimed_by = ?;`, agent).Scan(&mine); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimItem: count agent claims: %w", err)
	}
	if mine >= MaxConcurrentClaimsPerTarget {
		return nil, fmt.Errorf("%w: %s already holds %d leases (max %d)", ErrBudgetExceeded, agent, mine, MaxConcurrentClaimsPerTarget)
	}
	expires := now.Add(ttl)
	res, err := tx.Exec(
		`UPDATE items AS i SET status='claimed', claimed_by=?, lease_token=?, lease_expires=?, lease_updated=?, first_claimed_at=CASE WHEN first_claimed_at='' THEN ? ELSE first_claimed_at END WHERE id=? AND to_agent=? AND status='open' AND `+actionableItemDependency("i")+`;`,
		agent, token, expires.Format(time.RFC3339), now.Format(time.RFC3339), now.Format(time.RFC3339), id, agent,
	)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ClaimItem: claim: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrNoWork
	}
	if err := bindClaimSessionTx(tx, id, session); err != nil {
		return nil, err
	}
	if err := bumpCounterTx(tx, "claims", 1); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimItem: commit: %w", err)
	}
	return &Lease{ItemID: id, Agent: agent, Token: token, Expires: expires}, nil
}

// claimNextOnce is one attempt of ClaimNext. Never call it directly — callers
// must go through ClaimNext so contention is retried.
func (s *SQLiteStore) claimNextOnce(agent string, ttl time.Duration) (*Lease, error) {
	return s.claimNextSessionOnce(agent, ttl, "")
}

func (s *SQLiteStore) claimNextSessionOnce(agent string, ttl time.Duration, session string) (*Lease, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, fmt.Errorf("%w: routerstore: ClaimNext: agent is required", ErrInvalidInput)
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
	now := s.clock()

	tx, err := s.beginImmediate()
	if err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.laneClaimGateTx(tx, agent); err != nil {
		return nil, err
	}

	if err = s.reclaimExpiredTx(tx, now); err != nil {
		return nil, err
	}
	if err = s.breakerGateTx(tx, now, "global", "target:"+agent); err != nil {
		return nil, err
	}

	// Budgets (§2b axiom 7).
	var active int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM items WHERE status IN ('claimed','working');`).Scan(&active); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: count active: %w", err)
	}
	if active >= MaxTotalActive {
		return nil, fmt.Errorf("%w: %d items already active (max %d)", ErrBudgetExceeded, active, MaxTotalActive)
	}
	var mine int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM items WHERE status IN ('claimed','working') AND claimed_by = ?;`, agent).Scan(&mine); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: count agent claims: %w", err)
	}
	if mine >= MaxConcurrentClaimsPerTarget {
		return nil, fmt.Errorf("%w: %s already holds %d leases (max %d)", ErrBudgetExceeded, agent, mine, MaxConcurrentClaimsPerTarget)
	}

	var id string
	err = tx.QueryRow(`SELECT i.id FROM items i WHERE i.status = 'open' AND i.to_agent = ? AND `+
		actionableItemDependency("i")+` ORDER BY i.id ASC LIMIT 1`+s.dialect().claimLock+`;`, agent).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoWork
	}
	if err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: select: %w", err)
	}

	expires := now.Add(ttl)
	res, err := tx.Exec(
		`UPDATE items AS i SET status='claimed', claimed_by=?, lease_token=?, lease_expires=?, lease_updated=?, first_claimed_at=CASE WHEN first_claimed_at='' THEN ? ELSE first_claimed_at END WHERE id=? AND status='open' AND `+actionableItemDependency("i")+`;`,
		agent, token, expires.Format(time.RFC3339), now.Format(time.RFC3339), now.Format(time.RFC3339), id,
	)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: claim: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		// Another claimant won between SELECT and UPDATE within our own lock —
		// cannot happen with one write connection, but stay honest if it does.
		return nil, ErrNoWork
	}
	if err := bindClaimSessionTx(tx, id, session); err != nil {
		return nil, err
	}
	if err := bumpCounterTx(tx, "claims", 1); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("routerstore: ClaimNext: commit: %w", err)
	}
	return &Lease{ItemID: id, Agent: agent, Token: token, Expires: expires}, nil
}

// claimItemSession is server-internal, never a reflected Store RPC. The service
// supplies its authenticated session, not an owner argument from the wire. Empty
// id retains ClaimNext selection; all eligibility and retry rules stay shared.
func (s *SQLiteStore) claimItemSession(agent, id, session string, ttl time.Duration) (*Lease, error) {
	if strings.TrimSpace(session) == "" {
		return nil, ErrSessionUnknown
	}
	var out *Lease
	err := s.retryWrite(func() error {
		var err error
		if id == "" {
			out, err = s.claimNextSessionOnce(agent, ttl, session)
		} else {
			out, err = s.claimItemSessionOnce(agent, id, ttl, session)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// The same transaction commits lease + owner + counter, or none of them.
// Legacy local claims alone keep the existing explicitly unbound behavior.
func bindClaimSessionTx(tx *txHandle, id, session string) error {
	if session == "" {
		return nil
	}
	res, err := tx.Exec(`INSERT INTO lease_sessions(kind,key,session)
		SELECT 'item',?,session_id FROM sessions WHERE session_id=? AND revoked=''
		ON CONFLICT(kind,key) DO UPDATE SET session=excluded.session`, id, session)
	if err != nil {
		return fmt.Errorf("routerstore: authenticated claim owner binding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: authenticated claim owner readback: %w", err)
	}
	if n != 1 {
		return ErrSessionUnknown
	}
	return nil
}

// fenceTx returns the item's current status iff the (id, token) fence holds:
// token matches AND the lease is unexpired AND the item is in a live claimed/
// working state. Every mutation below embeds the same predicate in its UPDATE;
// this pre-read only exists to disambiguate the error.
func (s *SQLiteStore) fenceErrTx(tx *txHandle, id, token string, now time.Time) error {
	var status, curToken, expires string
	err := tx.QueryRow(`SELECT status, lease_token, lease_expires FROM items WHERE id = ?;`, id).
		Scan(&status, &curToken, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("routerstore: fence read %q: %w", id, err)
	}
	if IsTerminal(status) {
		return ErrTerminal
	}
	if curToken == "" || curToken != token {
		return ErrLeaseInvalid
	}
	if exp, perr := time.Parse(time.RFC3339, expires); perr != nil || !exp.After(now) {
		return ErrLeaseInvalid
	}
	return nil
}

// leaseFence is the shared SQL predicate every fenced mutation embeds.
const leaseFence = ` AND lease_token = ? AND lease_expires > ? AND status IN ('claimed','working')`

// VerifyLease reports whether (id, token) is a live, current lease — read-
// only, no mutation. It exists so a caller holding a lease can confirm it is
// still current before acting on stale local state (router item
// 20261001-031502, Ra ACCEPTED 2026-10-01: fences the MCP server's
// router_close against the durable lease instead of a process-local map that
// never expires).
//
// false, nil covers every fencing failure uniformly — unknown item, wrong
// token, expired lease, reassigned lease, terminal item — so a caller has
// ONE refusal branch ("not safe to act on this") rather than needing to
// special-case ErrNotFound/ErrTerminal/ErrLeaseInvalid identically anyway.
// A non-nil error is reserved for an actual read failure (a database
// problem), which the caller should treat as "cannot verify" and fail
// closed, never as permission to proceed unfenced.
func (s *SQLiteStore) VerifyLease(id, token string) (bool, error) {
	now := s.clock()
	var status, curToken, expires string
	err := s.db.QueryRow(`SELECT status, lease_token, lease_expires FROM items WHERE id = ?;`, id).
		Scan(&status, &curToken, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: VerifyLease read %q: %w", id, err)
	}
	if IsTerminal(status) {
		return false, nil
	}
	if curToken == "" || curToken != token {
		return false, nil
	}
	exp, perr := time.Parse(time.RFC3339, expires)
	if perr != nil || !exp.After(now) {
		return false, nil
	}
	return true, nil
}

// RenewLease extends a live lease's expiry (token-fenced).
func (s *SQLiteStore) RenewLease(id, token string, ttl time.Duration) error {
	return s.retryWrite(func() error { return s.renewLeaseOnce(id, token, ttl) })
}

func (s *SQLiteStore) renewLeaseOnce(id, token string, ttl time.Duration) error {
	var err error
	ttl, err = boundedLeaseTTL(ttl)
	if err != nil {
		return err
	}
	now := s.clock()
	return s.fencedUpdate(id, token, true, ttl,
		`UPDATE items SET lease_expires = ?, lease_updated = ? WHERE id = ?`+leaseFence+`;`,
		now.Add(ttl).Format(time.RFC3339), now.Format(time.RFC3339), id, token, now.Format(time.RFC3339))
}

// StartWork transitions claimed→working (token-fenced). Idempotent for an
// item already working under the same live lease.
func (s *SQLiteStore) StartWork(id, token string) error {
	return s.retryWrite(func() error { return s.startWorkOnce(id, token) })
}

func (s *SQLiteStore) startWorkOnce(id, token string) error {
	now := s.clock()
	return s.fencedUpdate(id, token, true, 0,
		`UPDATE items SET status = 'working', lease_updated = ? WHERE id = ?`+leaseFence+`;`,
		now.Format(time.RFC3339), id, token, now.Format(time.RFC3339))
}

// Complete terminally finishes an item under a live lease (token-fenced) —
// an expired or superseded worker CANNOT complete newer-leased work, because
// its token no longer matches the fence. This includes owner-session closes:
// there is no unfenced complete short of the audited ForceOwner.
func (s *SQLiteStore) Complete(id, token, result string) error {
	return s.retryWrite(func() error { return s.completeOnce(id, token, result) })
}

func (s *SQLiteStore) completeOnce(id, token, result string) error {
	now := s.clock()
	body := strings.TrimSpace(result)
	if body == "" {
		body = "(completed without result)"
	}
	return s.fencedUpdate(id, token, true, 0,
		`UPDATE items SET status='completed', closed=?, result=?, lease_token='', lease_expires='' WHERE id = ?`+leaseFence+`;`,
		now.Format(time.RFC3339), body, id, token, now.Format(time.RFC3339))
}

// Fail records a failed attempt under a live lease (token-fenced). Below the
// retry ceiling the item returns to open (lease cleared) for a later claim;
// at the ceiling it dead-letters TERMINALLY, emits exactly one keyed-singleton
// escalation (§2b axiom 5 — occurrences grow, rows do not), and records the
// failure against the sender/target/class breaker domains.
func (s *SQLiteStore) Fail(id, token, reason, failureClass string) error {
	return s.retryWrite(func() error { return s.failOnce(id, token, reason, failureClass) })
}

func (s *SQLiteStore) failOnce(id, token, reason, failureClass string) error {
	if failureClass == "" {
		failureClass = "unclassified"
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return fmt.Errorf("routerstore: Fail: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect().name == "postgres" {
		var locked string
		if err := tx.QueryRow(`SELECT id FROM items WHERE id=? FOR UPDATE`, id).Scan(&locked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("routerstore: Fail: lock: %w", err)
		}
	} else if _, err := tx.Exec(`UPDATE items SET result=result WHERE 0`); err != nil {
		return fmt.Errorf("routerstore: Fail: lock writer: %w", err)
	}
	now := s.clock()

	if err = s.fenceErrTx(tx, id, token, now); err != nil {
		return err
	}
	var attempts int
	var from, to string
	if err = tx.QueryRow(`SELECT attempts, from_agent, to_agent FROM items WHERE id = ?;`, id).Scan(&attempts, &from, &to); err != nil {
		return fmt.Errorf("routerstore: Fail: read: %w", err)
	}
	attempts++
	if err = bumpCounterTx(tx, "retries", 1); err != nil {
		return err
	}
	dbNow := s.databaseClockSQL()
	var res sql.Result

	if attempts >= MaxRetriesPerItem {
		res, err = tx.Exec(
			`UPDATE items SET status='dead_letter', attempts=?, failure_class=?, closed=?, result=?, lease_token='', lease_expires='' WHERE id=?`+leaseFence+` AND lease_expires>`+dbNow+`;`,
			attempts, failureClass, now.Format(time.RFC3339),
			fmt.Sprintf("DEAD LETTER after %d attempts — %s", attempts, strings.TrimSpace(reason)), id, token, now.Format(time.RFC3339),
		)
		if err != nil {
			return fmt.Errorf("routerstore: Fail: dead-letter: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrLeaseInvalid
		}
		if err = bumpCounterTx(tx, "dead_letters", 1); err != nil {
			return err
		}
		if _, err = s.escalateTx(tx, now, id, failureClass,
			fmt.Sprintf("dead-letter: %s (→%s)", id, to),
			fmt.Sprintf("Item %s dead-lettered after %d attempts. Class: %s. Last error: %s", id, attempts, failureClass, strings.TrimSpace(reason)),
		); err != nil {
			return err
		}
		if err = s.recordFailureTx(tx, now, "sender:"+from, "target:"+to, "class:"+failureClass, "global"); err != nil {
			return err
		}
	} else {
		res, err = tx.Exec(
			`UPDATE items SET status='open', attempts=?, failure_class=?, lease_token='', lease_expires='', claimed_by='' WHERE id=?`+leaseFence+` AND lease_expires>`+dbNow+`;`,
			attempts, failureClass, id, token, now.Format(time.RFC3339),
		)
		if err != nil {
			return fmt.Errorf("routerstore: Fail: reopen: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrLeaseInvalid
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: Fail: commit: %w", err)
	}
	return nil
}

// Block parks an item as waiting on an external/owner dependency (token-
// fenced). Blocked is NOT terminal: an owner reopen or a future facade verb
// unblocks it deliberately — but it is out of every claim path meanwhile.
func (s *SQLiteStore) Block(id, token, reason string) error {
	return s.retryWrite(func() error { return s.blockOnce(id, token, reason) })
}

func (s *SQLiteStore) blockOnce(id, token, reason string) error {
	now := s.clock()
	return s.fencedUpdate(id, token, false, 0,
		`UPDATE items SET status='blocked', result=?, lease_token='', lease_expires='' WHERE id = ?`+leaseFence+`;`,
		"BLOCKED: "+strings.TrimSpace(reason), id, token, now.Format(time.RFC3339))
}

// ForceOwner is the HUMAN-ONLY override (§2b axiom 2): it bypasses the token
// fence, requires an explicit reason, and writes an audit record in the same
// transaction. action ∈ {complete, dead_letter, reopen}.
func (s *SQLiteStore) ForceOwner(id, action, reason string) error {
	return s.retryWrite(func() error { return s.forceOwnerOnce(id, action, reason) })
}

func (s *SQLiteStore) forceOwnerOnce(id, action, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return fmt.Errorf("routerstore: ForceOwner: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var status string
	if s.dialect().name == "sqlite" {
		if _, err := tx.Exec(`UPDATE items SET result=result WHERE 0`); err != nil {
			return err
		}
	}
	lock := ""
	if s.dialect().name == "postgres" {
		lock = " FOR UPDATE"
	}
	err = tx.QueryRow(`SELECT status FROM items WHERE id = ?`+lock+`;`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("routerstore: ForceOwner: read: %w", err)
	}
	now := s.clock()

	var q string
	switch action {
	case "complete":
		q = `UPDATE items SET status='completed', closed=?, result=?, lease_token='', lease_expires='' WHERE id=?;`
	case "dead_letter":
		q = `UPDATE items SET status='dead_letter', closed=?, result=?, lease_token='', lease_expires='' WHERE id=?;`
	case "reopen":
		q = `UPDATE items SET status='open', closed='', result=?, lease_token='', lease_expires='', claimed_by='', attempts=0 WHERE id=?;`
	default:
		return fmt.Errorf("%w: routerstore: ForceOwner: unknown action %q (complete|dead_letter|reopen)", ErrInvalidInput, action)
	}
	note := fmt.Sprintf("FORCE-OWNER %s: %s", action, strings.TrimSpace(reason))
	if action == "reopen" {
		_, err = tx.Exec(q, note, id)
	} else {
		_, err = tx.Exec(q, now.Format(time.RFC3339), note, id)
	}
	if err != nil {
		return fmt.Errorf("routerstore: ForceOwner: %w", err)
	}
	// Audited: who/when/what/why, durably, in the same transaction.
	_, err = tx.Exec(`INSERT INTO state(key, value) VALUES (?, ?);`,
		fmt.Sprintf("audit:force-owner:%s:%s", now.Format("20060102-150405.000000000"), id),
		fmt.Sprintf("action=%s prior_status=%s reason=%s", action, status, strings.TrimSpace(reason)))
	if err != nil {
		return fmt.Errorf("routerstore: ForceOwner: audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: ForceOwner: commit: %w", err)
	}
	return nil
}

// fencedUpdate runs one token-fenced UPDATE inside an immediate transaction
// and disambiguates a zero-row result into the precise lifecycle error.
func (s *SQLiteStore) fencedUpdate(id, token string, refreshFirst bool, renewalTTL time.Duration, q string, args ...any) error {
	tx, err := s.beginImmediate()
	if err != nil {
		return fmt.Errorf("routerstore: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect().name == "postgres" {
		var locked string
		if err := tx.QueryRow(`SELECT id FROM items WHERE id=? FOR UPDATE`, id).Scan(&locked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("routerstore: lock item: %w", err)
		}
	} else {
		if _, err := tx.Exec(`UPDATE items SET result=result WHERE 0`); err != nil {
			return fmt.Errorf("routerstore: lock item writer: %w", err)
		}
	}
	now := s.clock()
	if err := s.fenceErrTx(tx, id, token, now); err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("routerstore: missing lease fence argument")
	}
	args[len(args)-1] = now.Format(time.RFC3339)
	if refreshFirst {
		args[0] = now.Format(time.RFC3339)
	}
	if renewalTTL > 0 {
		args[0] = now.Add(renewalTTL).Format(time.RFC3339)
		args[1] = now.Format(time.RFC3339)
	}
	dbNow := s.databaseClockSQL()
	q = strings.TrimSuffix(strings.TrimSpace(q), ";") + ` AND lease_expires>` + dbNow
	if renewalTTL > 0 {
		// A process can pause after calculating the new deadline. Never report
		// a successful renewal whose new deadline has already passed.
		q += ` AND ?>` + dbNow
		args = append(args, args[0])
	}
	res, err := tx.Exec(q, args...)
	if err != nil {
		return fmt.Errorf("routerstore: fenced update: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if err := s.fenceErrTx(tx, id, token, s.clock()); err != nil {
			return err
		}
		return ErrLeaseInvalid // the database clock rejected the expired lease
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit: %w", err)
	}
	return nil
}

// reclaimExpiredTx returns expired-lease items to the claimable pool (or
// dead-letters them when attempts are spent) — the crash-safe path that makes
// "restart mid-lease" survivable without stranding work. Counted so the next
// incident is one red number (§2b axiom 9).
func (s *SQLiteStore) reclaimExpiredTx(tx *txHandle, now time.Time) error {
	return s.reclaimExpiredForTx(tx, now, "")
}

func (s *SQLiteStore) reclaimExpiredForTx(tx *txHandle, now time.Time, agent string) error {
	filter := ""
	args := []any{now.Format(time.RFC3339)}
	if agent != "" {
		filter = " AND to_agent = ?"
		args = append(args, agent)
	}
	rows, err := tx.Query(
		`SELECT id, attempts, from_agent, to_agent, failure_class, status, lease_token, lease_expires FROM items
		 WHERE status IN ('claimed','working') AND lease_expires <> '' AND lease_expires <= ?`+filter+`;`, args...)
	if err != nil {
		return fmt.Errorf("routerstore: reclaim: select: %w", err)
	}
	type expired struct {
		id, from, to, class, status, token, expires string
		attempts                                    int
	}
	var exp []expired
	for rows.Next() {
		var e expired
		if err = rows.Scan(&e.id, &e.attempts, &e.from, &e.to, &e.class, &e.status, &e.token, &e.expires); err != nil {
			_ = rows.Close()
			return fmt.Errorf("routerstore: reclaim: scan: %w", err)
		}
		exp = append(exp, e)
	}
	_ = rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("routerstore: reclaim: rows: %w", err)
	}

	dbNow := s.databaseClockSQL()
	for _, e := range exp {
		attempts := e.attempts + 1 // an expiry consumes an attempt: a crash-looping holder must still converge to dead_letter
		if e.class == "" {
			e.class = "lease_expired"
		}
		var res sql.Result
		if attempts >= MaxRetriesPerItem {
			res, err = tx.Exec(
				`UPDATE items SET status='dead_letter', attempts=?, failure_class=?, closed=?, result=?, lease_token='', lease_expires='' WHERE id=? AND status=? AND lease_token=? AND lease_expires=? AND attempts=? AND lease_expires<=`+dbNow+`;`,
				attempts, e.class, now.Format(time.RFC3339),
				fmt.Sprintf("DEAD LETTER after %d attempts — final lease expired unreleased", attempts), e.id, e.status, e.token, e.expires, e.attempts)
			if err != nil {
				return fmt.Errorf("routerstore: reclaim: dead-letter %s: %w", e.id, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n != 1 {
				continue
			}
			if err = bumpCounterTx(tx, "dead_letters", 1); err != nil {
				return err
			}
			if _, err = s.escalateTx(tx, now, e.id, e.class,
				fmt.Sprintf("dead-letter: %s (→%s)", e.id, e.to),
				fmt.Sprintf("Item %s dead-lettered after %d attempts (lease expired unreleased).", e.id, attempts),
			); err != nil {
				return err
			}
			if err = s.recordFailureTx(tx, now, "sender:"+e.from, "target:"+e.to, "class:"+e.class, "global"); err != nil {
				return err
			}
		} else {
			res, err = tx.Exec(
				`UPDATE items SET status='open', attempts=?, lease_token='', lease_expires='', claimed_by='' WHERE id=? AND status=? AND lease_token=? AND lease_expires=? AND attempts=? AND lease_expires<=`+dbNow+`;`,
				attempts, e.id, e.status, e.token, e.expires, e.attempts)
			if err != nil {
				return fmt.Errorf("routerstore: reclaim: reopen %s: %w", e.id, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n != 1 {
				continue
			}
		}
		if err := bumpCounterTx(tx, "lease_expiries", 1); err != nil {
			return err
		}
	}
	return nil
}

// bumpCounterTx increments a named dispatch counter (§2b axiom 9 observability).
func bumpCounterTx(tx *txHandle, name string, delta int) error {
	_, err := tx.Exec(
		`INSERT INTO counters(name, value) VALUES (?, ?)
		 ON CONFLICT(name) DO UPDATE SET value = counters.value + excluded.value;`, name, delta)
	if err != nil {
		return fmt.Errorf("routerstore: counter %s: %w", name, err)
	}
	return nil
}
