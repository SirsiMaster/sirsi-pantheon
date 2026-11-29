// Package routerstore is the durable, queryable index for the multi-agent
// work queue — Phase 1 of Router v2 (docs/prd/ROUTER_V2_DURABLE_DISPATCH.md).
//
// # Relationship to internal/work (the source of truth)
//
// The filesystem markdown items under <router>/items/*.md remain the CANONICAL
// source of truth (PANTHEON_RULES.md A26; Rule A12 additive-only). This package
// does NOT replace them. It is an ADDITIVE SQLite mirror/index: a queryable
// projection of the same items, so surfaces (dashboard, node-status, future
// event-driven dispatch) can ask "what's open for agent X?" with an indexed
// query instead of walking and parsing every file on every read.
//
// Nothing in the live router is wired to this store yet. It ships behind tests,
// in isolation, at zero risk to the working file router (PRD Phase 1 acceptance).
//
// # Design
//
//   - CGO-free SQLite via modernc.org/sqlite (Rule A3 static-binary mandate).
//   - The DB lives OUTSIDE any git repo so runtime state never pollutes the
//     tree (PRD /goal #2). Production callers resolve the canonical service;
//     deliberate local callers pass an explicit path.
//   - WAL mode + a single *sql.DB with a serialized writer (busy_timeout +
//     one connection for writes) keeps concurrent writes safe (Rule A21 intent
//     applied at the DB layer).
//   - The schema mirrors internal/work.Item field-for-field so import/export is
//     lossless (PRD /goal #4).
package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // CGO-free SQLite driver (Rule A3)
)

// ErrNotFound is returned by Get/Close when no item has the given id.
var ErrNotFound = errors.New("routerstore: item not found")

// ErrInvalidInput marks a caller-side validation failure (bad argument,
// missing required field, unknown enum value) — never a store/DB fault.
// writeCallErr maps it to HTTP 400, same as ErrLaneScope maps to 403: a
// client mistake is not a retryable server error (router-client-errors-not-500).
var ErrInvalidInput = errors.New("routerstore: invalid input")

// ErrAlreadyClosed is returned by Close when the item is already closed,
// mirroring internal/work.Close semantics.
var ErrAlreadyClosed = errors.New("routerstore: item already closed")

// ErrConcurrentTaskUpdate is returned when a task's status changed between
// UpdateTask's read and its write. The caller must re-read and retry: landing
// the stale write would overwrite a newer status and, worse, could strip a
// fenced lease installed by a concurrent claim.
var ErrConcurrentTaskUpdate = errors.New("routerstore: task changed concurrently")

// afterTaskReadHook runs inside UpdateTask between the read and the write. It
// exists solely so concurrency regression tests can force the interleaving
// deterministically instead of racing goroutines and hoping. Always nil in
// production.
var afterTaskReadHook func()

// MaxSupportedSchemaVersion is the newest router-store schema this binary can
// safely open. It is exported into `sirsi version --json` so installers can
// reject an older candidate before replacing a live binary.
//
// This scans for the maximum rather than indexing the last element: the safety
// claim then holds structurally, not by the convention that migrations stay
// sorted. An empty slice reports 0, which CheckSchemaCeiling treats as
// "cannot prove compatibility" and fails closed.
func MaxSupportedSchemaVersion() int {
	max := 0
	for _, m := range migrations {
		if m.version > max {
			max = m.version
		}
	}
	return max
}

// ReadSchemaVersion reads PRAGMA user_version without opening Store or running
// migrations. Installer compatibility checks must be observational: probing a
// candidate must never mutate the live database it is deciding whether it can
// understand.
func ReadSchemaVersion(path string) (int, error) {
	db, err := sql.Open("sqlite", path+"?mode=ro")
	if err != nil {
		return 0, fmt.Errorf("routerstore: open schema probe: %w", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version;`).Scan(&version); err != nil {
		return 0, fmt.Errorf("routerstore: read user_version: %w", err)
	}
	return version, nil
}

// LocalPath returns the filesystem path of an explicitly selected LOCAL router
// store. SIRSI_ROUTER_DB must be set; there is deliberately no ~/.sirsi/router.db
// default. An implicit default created the second writable ledger that caused
// the 2026-10-07 split-brain incident.
//
// It is for read-only, local-only diagnostics (schema-check, self-update
// backup) — never for opening a store to mutate. Production mutation goes
// through Resolve(). When SIRSI_ROUTER_URL is set this host has no local
// ledger of record, so LocalPath refuses rather than hand back a path that
// would be written behind the service's back (ADR-062 §1, split-brain guard).
func LocalPath() (string, error) {
	if u := strings.TrimSpace(os.Getenv("SIRSI_ROUTER_URL")); u != "" {
		return "", fmt.Errorf("routerstore: SIRSI_ROUTER_URL is set (%s); this host has no local ledger of record", u)
	}
	if p := strings.TrimSpace(os.Getenv("SIRSI_ROUTER_DB")); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("routerstore: SIRSI_ROUTER_DB is unset; refusing an implicit local ledger")
}

// Item is the durable projection of one work item. Fields mirror
// internal/work.Item exactly — field-for-field, same names, same semantics —
// so a markdown item round-trips with zero loss (PRD /goal #4). The parity is
// enforced by TestFieldFidelityWithWorkItem: adding a field to work.Item fails
// that test until this struct AND the schema catch up.
type Item struct {
	ID           string
	From         string
	To           string
	Title        string
	Type         string // ADR-024 §5: "proposal" | "review" | "decision" | ""
	Status       string // "open" | "closed"
	Opened       string // RFC3339
	Closed       string // RFC3339, empty if open
	Instructions string
	Result       string
	BlockedBy    string // optional item id dependency; terminal dependencies do not block

	// Wake-delivery truth, mirroring internal/work.Item's wake_* frontmatter
	// (PR#2 wake-or-declare-unavailable). Dropping these in a backfill would
	// silently lose whether a stranded item was ever woken — exactly the data
	// loss PRD /goal #4 forbids.
	WakeStatus      string // "" when the wake pass has never touched this item
	WakeAttemptedAt string // RFC3339, set when an adapter was invoked
	WakeAdapter     string // the adapter that fired (cli-spawn/api-call/launchagent/...)
	WakeError       string // why the item is wake-unavailable, when it is

	// AckedAt is the recipient's FIRST acknowledgement that the item's body was
	// read (RFC3339; "" until acknowledged). Delivery truth like the wake_*
	// fields, mirrored into work.Item and the frontmatter for the same reason:
	// an item that was read but never acted on must not be indistinguishable
	// from one that never arrived (A2A property 6 — sirsi-hardware-admin
	// 20260913-071315). Set once by AckItem; never closes, never changes status.
	AckedAt string
}

// Store is a durable index over the work queue backed by SQLite.
// A Store is safe for concurrent use by multiple goroutines.
type SQLiteStore struct {
	db                *dbHandle
	d                 *dialect // SQL flavor the handle rewrites for; nil means sqlite
	path              string
	escalationAgent   string
	now               func() time.Time // injectable clock (Rule A16); nil means time.Now().UTC()
	databaseNow       func() time.Time // optional independent database-clock test seam
	realDatabaseClock bool             // test seam: observe the actual DB clock despite injected app time
	schemaVersion     int              // Postgres ledger version verified by OpenPostgres; 0 = not recorded (SQLite reads user_version)

	sessionGCMu   sync.Mutex // guards sessionGCNext: GC of dead sessions runs at most once per interval (sessions.go)
	sessionGCNext time.Time

	// Event-driven dispatch (Phase 2): in-process waiters per agent, woken by
	// SendGuarded/NotifyAgent. Guarded by waitMu per Rule A21.
	waitMu  sync.Mutex
	waiters map[string][]chan struct{}
	// notifyDir overrides the cross-process FIFO directory (tests); empty
	// means ~/.sirsi/notify.
	notifyDir string
}

// OpenPath opens (creating if absent) the SQLite store at path and applies the
// schema. Production code MUST NOT call it — use Resolve(); the direct-open
// gate (ADR-062 §1, rs-04) fails the build on any non-test caller. Tests and
// Resolve are its only callers. path is a filesystem path such as ~/.sirsi/router.db; it MUST live
// outside any git repo. Use ":memory:" for tests.
//
// The caller owns the returned Store and must Close it.
func OpenPath(path string) (*SQLiteStore, error) {
	// WAL for reader/writer concurrency; busy_timeout so a momentarily locked
	// DB retries instead of erroring; foreign_keys off (single-table core).
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("routerstore: open %q: %w", path, err)
	}
	// SQLite is single-writer; serializing to one connection avoids
	// "database is locked" under concurrent writes (Rule A21 intent).
	db.SetMaxOpenConns(1)
	escalationAgent := strings.TrimSpace(os.Getenv("SIRSI_ESCALATION_AGENT"))
	if escalationAgent == "" {
		escalationAgent = "owner"
	}
	s := &SQLiteStore{db: &dbHandle{db: db, d: sqliteDialect}, d: sqliteDialect, path: path, escalationAgent: escalationAgent}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// openPathReadOnly never creates or migrates the selected local database.
// Querying an old schema may fail rather than silently changing it.
func openPathReadOnly(path string) (*SQLiteStore, error) {
	if path == ":memory:" {
		return nil, errors.New("routerstore: read-only listing requires an existing database")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("routerstore: resolve read-only path: %w", err)
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("routerstore: open read-only %q: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("routerstore: open read-only %q: %w", path, err)
	}
	return &SQLiteStore{db: &dbHandle{db: db, d: sqliteDialect}, d: sqliteDialect, path: path}, nil
}

// Close releases the underlying database handle.
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// clock returns the store's time source (UTC), honoring an injected clock.
func (s *SQLiteStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

// migrations is the ordered, append-only list of schema migrations.
// Each entry advances to its explicit version. Gaps are reserved schema
// versions owned by companion lineages and are never filled with fake no-ops.
// NEVER edit an entry once it has shipped — append a new migration instead
// (e.g. `ALTER TABLE items ADD COLUMN ...`), so future column adds work
// against existing databases without wiping them.
//
// Migration 1 uses plain CREATE TABLE (no IF NOT EXISTS) deliberately: a
// database that has tables but user_version 0 predates schema versioning and
// has an unknown shape — failing loudly beats silently stamping it v1. No such
// database can exist outside tests (the store has never been wired to
// anything), so nothing shipped is stranded by this choice.
type schemaMigration struct {
	version int
	sql     string
}

var migrations = []schemaMigration{
	// v1 — initial schema. items mirrors internal/work.Item field-for-field
	// (incl. the wake_* delivery-truth columns; see Item).
	{1, `
CREATE TABLE items (
    id                TEXT PRIMARY KEY,
    from_agent        TEXT NOT NULL,
    to_agent          TEXT NOT NULL,
    title             TEXT NOT NULL,
    type              TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'open',
    opened            TEXT NOT NULL DEFAULT '',
    closed            TEXT NOT NULL DEFAULT '',
    instructions      TEXT NOT NULL DEFAULT '',
    result            TEXT NOT NULL DEFAULT '',
    wake_status       TEXT NOT NULL DEFAULT '',
    wake_attempted_at TEXT NOT NULL DEFAULT '',
    wake_adapter      TEXT NOT NULL DEFAULT '',
    wake_error        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_items_to_status ON items(to_agent, status);

CREATE TABLE agents (
    id            TEXT PRIMARY KEY,
    registered_at TEXT NOT NULL DEFAULT '',
    last_seen     TEXT NOT NULL DEFAULT '',
    pid           INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);
`},

	// v2 — Phase 2 Dispatch Contract (PRD §2b, codex-SME APPROVED 2026-07-04;
	// ADR-035). Fenced-lease lifecycle columns, idempotency + singleton keys
	// (enforced as DATABASE invariants via partial unique indexes — the
	// property whose absence produced the 11,564-item flood), send quotas,
	// circuit breakers, and dispatch counters.
	{2, `
ALTER TABLE items ADD COLUMN lease_token   TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN lease_expires TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN claimed_by    TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN attempts      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN idem_key      TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN source_item   TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN failure_class TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN occurrences   INTEGER NOT NULL DEFAULT 1;
ALTER TABLE items ADD COLUMN first_seen    TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN last_seen     TEXT    NOT NULL DEFAULT '';

CREATE UNIQUE INDEX idx_items_idem ON items(idem_key) WHERE idem_key <> '';
CREATE UNIQUE INDEX idx_items_singleton ON items(source_item, failure_class)
    WHERE source_item <> '' AND failure_class <> '';
CREATE INDEX idx_items_lease ON items(status, lease_expires);

CREATE TABLE breakers (
    domain        TEXT PRIMARY KEY,
    failures      INTEGER NOT NULL DEFAULT 0,
    tripped_at    TEXT    NOT NULL DEFAULT '',
    operator_item TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE send_quota (
    sender TEXT NOT NULL,
    bucket TEXT NOT NULL,
    count  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (sender, bucket)
);

CREATE TABLE counters (
    name  TEXT PRIMARY KEY,
    value INTEGER NOT NULL DEFAULT 0
);
	`},

	// v3 — Universal Task Ledger. Items gain an optional dependency edge and
	// agents gain a durable task registry distinct from routed messages.
	{3, `
ALTER TABLE items ADD COLUMN blocked_by TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_items_blocked_by ON items(blocked_by) WHERE blocked_by <> '';

CREATE TABLE tasks (
    agent             TEXT NOT NULL,
    task_id           TEXT NOT NULL,
    subject           TEXT NOT NULL,
    status            TEXT NOT NULL,
    responsible_party TEXT NOT NULL,
    blocked_by        TEXT NOT NULL DEFAULT '',
    created           TEXT NOT NULL,
    updated           TEXT NOT NULL,
    PRIMARY KEY (agent, task_id)
);
CREATE INDEX idx_tasks_agent_status ON tasks(agent, status);
`},

	// v4 — Phase grouping for the Ledger Board (ADR-050 cross-surface spec).
	// Phase clusters tasks into plain-English groups for owner-facing rendering.
	{4, `ALTER TABLE tasks ADD COLUMN phase TEXT NOT NULL DEFAULT '';`},

	// v7 — Ledger Board drill-down contract (ADR-054 Part B). Versions 5 and
	// 6 belong to the ADR-051 conduit lineage; this migration intentionally
	// advances directly from any v4-v6 database to v7 in one additive step.
	{7, `
ALTER TABLE tasks ADD COLUMN charter TEXT;
ALTER TABLE tasks ADD COLUMN commissioned_at TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN commissioned_by TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN outline TEXT;
ALTER TABLE tasks ADD COLUMN timeline TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tasks ADD COLUMN links TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tasks ADD COLUMN test_state TEXT NOT NULL DEFAULT 'untested';
ALTER TABLE tasks ADD COLUMN stage TEXT NOT NULL DEFAULT 'spec';
ALTER TABLE tasks ADD COLUMN tokens_consumed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN duration_seconds INTEGER NOT NULL DEFAULT 0;
UPDATE tasks SET commissioned_at = created WHERE commissioned_at = '';
UPDATE tasks SET commissioned_by = agent WHERE commissioned_by = '';
`},

	// v8 — ADR-061 step 1: canonical requirement registry, plus the durable
	// identifier allocator that makes cross-claimed document numbers structurally
	// impossible.
	//
	// Why the allocator exists: ADR numbers were picked by agents reading the
	// filesystem and counting. That races by construction — two agents branching
	// from the same main both see the same highest number and both claim it.
	// origin/main carries TWO distinct ADR-054 documents today, and four open PRs
	// claim 051/054/055/056 between them. A CI uniqueness gate detects the
	// collision after the fact; PRIMARY KEY (namespace, number) prevents it,
	// because allocation goes through the same serialized store that already
	// prevents duplicate router items.
	//
	// Withdrawn allocations are RETAINED, never deleted: MAX(number) must keep
	// advancing or a withdrawn number gets handed out again and every existing
	// citation of it silently retargets.
	{8, `
CREATE TABLE identifiers (
    namespace  TEXT NOT NULL,
    number     INTEGER NOT NULL,
    slug       TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL,
    owner      TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'claimed',
    claimed_at TEXT NOT NULL,
    PRIMARY KEY (namespace, number)
);
CREATE INDEX idx_identifiers_owner ON identifiers(namespace, owner);

CREATE TABLE requirements (
    req_id         TEXT PRIMARY KEY,
    title          TEXT NOT NULL,
    source         TEXT NOT NULL,
    source_ref     TEXT NOT NULL DEFAULT '',
    owner          TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'open',
    commit_ref     TEXT NOT NULL DEFAULT '',
    tests_ref      TEXT NOT NULL DEFAULT '',
    security_ref   TEXT NOT NULL DEFAULT '',
    design_ref     TEXT NOT NULL DEFAULT '',
    deployment_ref TEXT NOT NULL DEFAULT '',
    production_ref TEXT NOT NULL DEFAULT '',
    waiver_reason  TEXT NOT NULL DEFAULT '',
    created        TEXT NOT NULL,
    updated        TEXT NOT NULL
);
CREATE INDEX idx_requirements_status ON requirements(status);
CREATE INDEX idx_requirements_owner ON requirements(owner, status);
`},

	// v9 — ADR-061 step 2: task-ledger claims are durable, thread-bound, and
	// fenced exactly like router-item claims. A task cannot look "in progress"
	// merely because a worker process exists; executable ownership is represented
	// by a live lease row mutation.
	{9, `
ALTER TABLE tasks ADD COLUMN lease_token TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN lease_expires TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN claimed_by TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN thread_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN result_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN failure_reason TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_tasks_idempotency ON tasks(idempotency_key) WHERE idempotency_key <> '';
CREATE INDEX idx_tasks_lease ON tasks(status, lease_expires);
`},

	// v10 — ADR-061 step 3: source-store transitions create durable wake events
	// in the SAME SQLite transaction. Triggers prevent a new writer from
	// forgetting to call an emitter and silently stranding work.
	{10, `
CREATE TABLE wake_events (
    event_id       TEXT PRIMARY KEY,
    event_key      TEXT NOT NULL UNIQUE,
    agent          TEXT NOT NULL,
    source_kind    TEXT NOT NULL,
    source_id      TEXT NOT NULL,
    reason         TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'pending',
    attempts       INTEGER NOT NULL DEFAULT 0,
    next_attempt   TEXT NOT NULL DEFAULT '',
    lease_token    TEXT NOT NULL DEFAULT '',
    lease_expires  TEXT NOT NULL DEFAULT '',
    ack_ref        TEXT NOT NULL DEFAULT '',
    last_error     TEXT NOT NULL DEFAULT '',
    created        TEXT NOT NULL,
    updated        TEXT NOT NULL
);
CREATE INDEX idx_wake_events_pending ON wake_events(status,next_attempt,created);
CREATE INDEX idx_wake_events_agent ON wake_events(agent,status);
INSERT OR IGNORE INTO state(key,value) VALUES('operational_enforcement_since',strftime('%Y-%m-%dT%H:%M:%SZ','now'));

CREATE TRIGGER wake_item_created AFTER INSERT ON items
WHEN NEW.status='open'
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'item:create:'||NEW.id,NEW.to_agent,'router_item',NEW.id,'inbox item created',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_item_unblocked AFTER UPDATE OF status ON items
WHEN NEW.status='open' AND OLD.status<>'open'
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'item:open:'||NEW.id||':'||NEW.attempts,NEW.to_agent,'router_item',NEW.id,'inbox item unblocked or lease expired',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_item_blocker_cleared AFTER UPDATE OF blocked_by ON items
WHEN NEW.status='open' AND NEW.blocked_by='' AND OLD.blocked_by<>''
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'item:blocker-cleared:'||NEW.id,NEW.to_agent,'router_item',NEW.id,'inbox item unblocked',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_item_dependency_terminal AFTER UPDATE OF status ON items
WHEN NEW.status IN ('closed','completed')
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  SELECT lower(hex(randomblob(16))),'item:dependency-terminal:'||d.id||':'||NEW.id,d.to_agent,'router_item',d.id,'inbox dependency reached terminal disposition',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM items d WHERE d.status='open' AND d.blocked_by=NEW.id;
END;
CREATE TRIGGER wake_task_created AFTER INSERT ON tasks
WHEN NEW.status IN ('pending','in-progress') AND NEW.blocked_by=''
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'task:create:'||NEW.agent||':'||NEW.task_id,NEW.agent,'ledger_task',NEW.task_id,'ledger task created or assigned',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_task_unblocked AFTER UPDATE OF status,blocked_by ON tasks
WHEN NEW.status IN ('pending','in-progress') AND NEW.blocked_by='' AND (OLD.status NOT IN ('pending','in-progress') OR OLD.blocked_by<>'')
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'task:actionable:'||NEW.agent||':'||NEW.task_id||':'||NEW.updated,NEW.agent,'ledger_task',NEW.task_id,'ledger task assigned or unblocked',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_requirement_created AFTER INSERT ON requirements
WHEN NEW.status NOT IN ('satisfied','waived')
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'requirement:create:'||NEW.req_id,NEW.owner,'requirement',NEW.req_id,'requirement audit created an implementation gap',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_continue_after_item AFTER UPDATE OF status ON items
WHEN NEW.status IN ('closed','completed','dead_letter') AND EXISTS (
  SELECT 1 FROM items i WHERE i.to_agent=NEW.to_agent AND i.status='open'
)
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'continue:item:'||NEW.id,NEW.to_agent,'lane',NEW.to_agent,'worker completed item while more work exists',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_continue_after_task AFTER UPDATE OF status ON tasks
WHEN NEW.status='done' AND EXISTS (
  SELECT 1 FROM tasks t WHERE t.agent=NEW.agent AND t.status IN ('pending','in-progress') AND t.blocked_by=''
)
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'continue:task:'||NEW.agent||':'||NEW.task_id,NEW.agent,'lane',NEW.agent,'worker completed task while more work exists',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER ack_wake_on_item_claim AFTER UPDATE OF lease_token ON items
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
  UPDATE wake_events SET status='acked',ack_ref='router-lease:'||NEW.id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
  WHERE agent=NEW.to_agent AND status='leased' AND ((source_kind='router_item' AND source_id=NEW.id) OR source_kind='lane');
END;
CREATE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
  UPDATE wake_events SET status='acked',ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
  WHERE agent=NEW.agent AND status='leased' AND (
    (source_kind='ledger_task' AND source_id=NEW.task_id) OR
    (source_kind='requirement' AND NEW.task_id='requirement/'||source_id) OR source_kind='lane'
  );
END;
`},

	// v11 — wake acknowledgments are source-correlated. Databases that already
	// applied v10 carried agent-wide ACK triggers, which allowed claiming work B
	// to acknowledge a leased wake for work A. Replace them in-place; fresh
	// databases receive the same definitions in v10 and this idempotent cutover.
	{11, `
DROP TRIGGER IF EXISTS ack_wake_on_item_claim;
DROP TRIGGER IF EXISTS ack_wake_on_task_claim;
CREATE TRIGGER ack_wake_on_item_claim AFTER UPDATE OF lease_token ON items
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
  UPDATE wake_events SET status='acked',ack_ref='router-lease:'||NEW.id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
  WHERE agent=NEW.to_agent AND status='leased' AND ((source_kind='router_item' AND source_id=NEW.id) OR source_kind='lane');
END;
CREATE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
  UPDATE wake_events SET status='acked',ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
  WHERE agent=NEW.agent AND status='leased' AND (
    (source_kind='ledger_task' AND source_id=NEW.task_id) OR
    (source_kind='requirement' AND NEW.task_id='requirement/'||source_id) OR source_kind='lane'
  );
END;
`},

	// v12 — a failed prerequisite cannot release dependent execution. Only a
	// successful close/completion wakes the dependent; dead letters remain a
	// visible blocker until an explicit failure policy resolves them.
	{12, `
DROP TRIGGER IF EXISTS wake_item_dependency_terminal;
CREATE TRIGGER wake_item_dependency_terminal AFTER UPDATE OF status ON items
WHEN NEW.status IN ('closed','completed')
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  SELECT lower(hex(randomblob(16))),'item:dependency-terminal:'||d.id||':'||NEW.id,d.to_agent,'router_item',d.id,'inbox dependency completed successfully',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM items d WHERE d.status='open' AND d.blocked_by=NEW.id;
END;
`},

	// v13 — item execution mutation time. A live/long lease proves assignment,
	// not continuing work; Horus needs an independent timestamp to distinguish
	// WORKING from ASSIGNED without consulting session heartbeats.
	{13, `
ALTER TABLE items ADD COLUMN lease_updated TEXT NOT NULL DEFAULT '';
UPDATE items SET lease_updated=opened WHERE lease_token<>'' AND lease_updated='';
CREATE INDEX idx_items_lease_updated ON items(to_agent,status,lease_updated);
`},
	{14, `
ALTER TABLE requirements ADD COLUMN waiver_ref TEXT NOT NULL DEFAULT '';
DROP TRIGGER IF EXISTS wake_continue_after_item;
DROP TRIGGER IF EXISTS wake_continue_after_task;
DROP TRIGGER IF EXISTS ack_wake_on_item_claim;
DROP TRIGGER IF EXISTS ack_wake_on_task_claim;
CREATE TRIGGER wake_continue_after_item AFTER UPDATE OF status ON items
WHEN NEW.status IN ('closed','completed','dead_letter') AND EXISTS (SELECT 1 FROM items i WHERE i.to_agent=NEW.to_agent AND i.status='open')
BEGIN
 INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
 VALUES(lower(hex(randomblob(16))),'continue:item:'||NEW.id,NEW.to_agent,'lane',NEW.to_agent,'worker completed item while more work exists',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER wake_continue_after_task AFTER UPDATE OF status ON tasks
WHEN NEW.status='done' AND EXISTS (SELECT 1 FROM tasks t WHERE t.agent=NEW.agent AND t.status IN ('pending','in-progress') AND t.blocked_by='')
BEGIN
 INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
 VALUES(lower(hex(randomblob(16))),'continue:task:'||NEW.agent||':'||NEW.task_id,NEW.agent,'lane',NEW.agent,'worker completed task while more work exists',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER ack_wake_on_item_claim AFTER UPDATE OF lease_token ON items
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
 UPDATE wake_events SET status='acked',ack_ref='router-lease:'||NEW.id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
 WHERE agent=NEW.to_agent AND status='leased' AND ((source_kind='router_item' AND source_id=NEW.id) OR source_kind='lane');
END;
CREATE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
 UPDATE wake_events SET status='acked',ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
 WHERE agent=NEW.agent AND status='leased' AND ((source_kind='ledger_task' AND source_id=NEW.task_id) OR (source_kind='requirement' AND NEW.task_id='requirement/'||source_id) OR source_kind='lane');
END;
`},
	// v15 — a ledger task completing UNBLOCKS its dependents, and that must emit
	// a wake in the SAME transaction as the status change. A dependent whose
	// blocker just closed is runnable RIGHT THEN; leaving the wake to a later
	// sweep is how a lane sits idle holding work that is no longer blocked.
	//
	// Recovered from the live store: this trigger was applied to production by a
	// build that never pushed its source, so the schema existed while no commit
	// defined it and every peer binary fail-closed at v15. Extracted verbatim
	// from sqlite_master and committed here so the schema has a definition again.
	// ADR-061 also restores the continuation trigger from the same canonical
	// runnable predicate so newly released work is dispatched transactionally.
	{15, `
DROP TRIGGER IF EXISTS wake_task_dependency_done;
DROP TRIGGER IF EXISTS wake_continue_after_task;
CREATE TRIGGER wake_task_dependency_done AFTER UPDATE OF status ON tasks
WHEN NEW.status='done'
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  SELECT lower(hex(randomblob(16))),'task:dependency-done:'||d.agent||':'||d.task_id||':'||NEW.task_id,d.agent,'ledger_task',d.task_id,'ledger task dependency completed successfully',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM tasks d WHERE d.agent=NEW.agent AND d.status IN ('pending','in-progress') AND d.blocked_by=NEW.task_id;
END;
CREATE TRIGGER wake_continue_after_task AFTER UPDATE OF status ON tasks
WHEN NEW.status='done' AND EXISTS (
  SELECT 1 FROM tasks t WHERE t.agent=NEW.agent AND t.status IN ('pending','in-progress')
  AND (t.blocked_by='' OR EXISTS (SELECT 1 FROM tasks d WHERE d.agent=t.agent AND d.task_id=t.blocked_by AND d.status='done'))
)
BEGIN
  INSERT OR IGNORE INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES(lower(hex(randomblob(16))),'continue:task:'||NEW.agent||':'||NEW.task_id,NEW.agent,'lane',NEW.agent,'worker completed task while more work exists',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
`},
	// v16 — ADR-057 thread lifecycle authority. The complete thread payload is
	// retained as JSON so model growth does not require a migration per field.
	{16, `
CREATE TABLE IF NOT EXISTS threads (
    thread_id    TEXT PRIMARY KEY,
    agent        TEXT NOT NULL,
    status       TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    payload      BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_threads_agent_status ON threads(agent,status);
CREATE INDEX IF NOT EXISTS idx_threads_last_seen ON threads(last_seen_at);
`},
	// v17 — ADR-062 §3 identity: service-minted sessions, and the session that
	// holds each item/task lease. The binding lives in lease_sessions, NOT as
	// columns on items/tasks: items mirror internal/work.Item field-for-field
	// (TestFieldFidelityWithWorkItem forbids invented columns), and identity is
	// service-side truth that must never round-trip through a markdown file.
	{17, `
CREATE TABLE IF NOT EXISTS sessions (
    session_id   TEXT PRIMARY KEY,
    secret       TEXT NOT NULL,
    host         TEXT NOT NULL,
    agent        TEXT NOT NULL,
    runtime_hash TEXT NOT NULL,
    created      TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    revoked      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sessions_host_agent ON sessions(host, agent);
CREATE TABLE IF NOT EXISTS lease_sessions (
    kind    TEXT NOT NULL,   -- 'item' | 'task'
    key     TEXT NOT NULL,   -- item id, or agent||'/'||task_id
    session TEXT NOT NULL,
    PRIMARY KEY (kind, key)
);
ALTER TABLE threads ADD COLUMN host TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN session TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN runtime_hash TEXT NOT NULL DEFAULT '';
`},
	// v18 — ADR-062 §3/§4 per-host bearer tokens (rs-11). Only a SHA-256 of
	// the token is stored; revocation is a timestamp so the record is kept.
	{18, `
CREATE TABLE IF NOT EXISTS host_tokens (
    token_id   TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    host       TEXT NOT NULL,
    label      TEXT NOT NULL DEFAULT '',
    created    TEXT NOT NULL,
    revoked    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_host_tokens_host ON host_tokens(host, revoked);
`},
	// v19 — the Rule of Ra (ADR-062 step 20b.1, owner 2026-09-10): a session
	// carries the registered thread it was minted for, so the service can
	// refuse mutations from a session that is not bound to its own active
	// thread (agent + host + fresh heartbeat).
	// Rebuild-by-copy rather than ALTER: SQLite has no ADD COLUMN IF NOT
	// EXISTS, and the migration must be re-runnable on a table that already
	// carries the column (the ceiling test rewinds user_version).
	{19, `
CREATE TABLE sessions_v19 (
    session_id   TEXT PRIMARY KEY,
    secret       TEXT NOT NULL,
    host         TEXT NOT NULL,
    agent        TEXT NOT NULL,
    runtime_hash TEXT NOT NULL,
    thread_id    TEXT NOT NULL DEFAULT '',
    created      TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    revoked      TEXT NOT NULL DEFAULT ''
);
INSERT INTO sessions_v19(session_id,secret,host,agent,runtime_hash,created,last_seen,revoked)
    SELECT session_id,secret,host,agent,runtime_hash,created,last_seen,revoked FROM sessions;
DROP TABLE sessions;
ALTER TABLE sessions_v19 RENAME TO sessions;
CREATE INDEX IF NOT EXISTS idx_sessions_host_agent ON sessions(host, agent);
`},
	// v20 — the audience log (ADR-062 20b.3): one row per gated call with the
	// gate's verdict, so "registration at mutation time" is a query, not a
	// guess, and the switch from log to enforce is evidence-backed.
	{20, `
CREATE TABLE IF NOT EXISTS audience_log (
    ts         TEXT NOT NULL,
    method     TEXT NOT NULL,
    session_id TEXT NOT NULL,
    agent      TEXT NOT NULL,
    host       TEXT NOT NULL,
    thread_id  TEXT NOT NULL DEFAULT '',
    verdict    TEXT NOT NULL,   -- 'allowed' | 'would_refuse' | 'refused'
    reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audience_log_ts ON audience_log(ts);
`},
	// v21 — Stack Lab wing scope (rs-32): every durable row carries its
	// originating admitted wing's project_id + router_namespace. Columns land
	// EMPTY (explicitly incomplete groundwork); values are derived from the
	// admitted wing binding at write time (rs-32b), never backfilled here.
	{21, `
ALTER TABLE items ADD COLUMN project_id       TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN router_namespace TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN project_id       TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN router_namespace TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_items_scope ON items(project_id, router_namespace);
CREATE INDEX IF NOT EXISTS idx_tasks_scope ON tasks(project_id, router_namespace);
`},
	// v22 — recipient read-acknowledgement (sirsi-hardware-admin 20260913-071315;
	// A2A property 6). One column, first-ack-wins, never touches status. Every
	// test that rewinds user_version below 22 on a forward schema must DROP
	// this column first, or replaying this step duplicates it (rs-32a lesson).
	{22, `
ALTER TABLE items ADD COLUMN acked_at TEXT NOT NULL DEFAULT '';
`},
	// v23 — ADR-067 (rs-42/rs-43): credentialed machine-id adoption. A host token
	// may adopt the caller's stable machine id ONCE (proof = the token itself,
	// which MintSession already verifies), so identity survives hostname drift.
	// The partial UNIQUE index is the ADR-067 §3.2 exclusivity invariant: at most
	// one NON-REVOKED token may hold a given machine id — this is what caps the
	// worst case at a reversible DoS instead of silent impersonation. Revoking a
	// token frees its machine id (the revoked!='' rows drop out of the index).
	// Every test that rewinds user_version below 23 on a forward schema must DROP
	// this column + index first, or replaying duplicates them (rs-32a lesson).
	{23, `
ALTER TABLE host_tokens ADD COLUMN machine_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_host_tokens_machine_id
    ON host_tokens(machine_id) WHERE machine_id != '' AND revoked = '';
`},
	// v24 — task-lease audit log: one row per checkTaskOwner verdict and per
	// BindTaskSession outcome, keyed by (agent, task_id), so "who held this
	// lease and what did the service decide" is a query instead of a gap
	// (router-task-lease-diagnostic-missing: audience_log covers the
	// registration gate, nothing covered task claim/bind ownership).
	{24, `
CREATE TABLE IF NOT EXISTS task_lease_log (
    ts         TEXT NOT NULL,
    task_id    TEXT NOT NULL,
    agent      TEXT NOT NULL,
    op         TEXT NOT NULL,   -- 'claim_check' | 'bind'
    session_id TEXT NOT NULL,
    thread_id  TEXT NOT NULL DEFAULT '',
    host       TEXT NOT NULL DEFAULT '',
    verdict    TEXT NOT NULL,   -- 'allowed' | 'refused' | 'error'
    reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_task_lease_log_task ON task_lease_log(agent, task_id, ts);
CREATE INDEX IF NOT EXISTS idx_task_lease_log_ts ON task_lease_log(ts);
`},
	// v25 — lane-scoped host tokens: a token with rows here may mint sessions for, and act as, ONLY
	// the listed agents (deny-by-default lane API, serve.go laneScope). No rows = an unscoped host
	// token, the pre-v25 behavior every Mac token keeps. CREATE IF NOT EXISTS, so a re-run is safe.
	{25, `
CREATE TABLE IF NOT EXISTS host_token_scopes (
    token_id TEXT NOT NULL,
    agent    TEXT NOT NULL,
    PRIMARY KEY (token_id, agent)
);
`},
	// v26 — Ma'at decision ledger on the router service (SSA gate
	// 20261009-184021, ACCEPT_BOUNDED_DESIGN). id is the full sha256 hex of
	// raw_bytes, computed server-side, NOT the 8-hex display id
	// internal/maat/decision.Read uses locally — a short id is a display
	// convenience, never a dedup key (binding requirement #3). producer_host
	// and producer_session are stamped from the authenticated call context,
	// never taken from the payload (binding requirement #1). Append-only: no
	// UPDATE or DELETE path is provided on this table.
	{26, `
CREATE TABLE IF NOT EXISTS maat_decisions (
    id               TEXT PRIMARY KEY,
    producer_host    TEXT NOT NULL,
    producer_session TEXT NOT NULL,
    receipt_time     TEXT NOT NULL,
    source_time      TEXT NOT NULL DEFAULT '',
    payload_version  TEXT NOT NULL DEFAULT 'v1',
    raw_bytes        BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_maat_decisions_host_time ON maat_decisions(producer_host, receipt_time);
`},
	// v27 — first-claim timestamp (Ra charter M0 T4, wake latency). Set ONCE by
	// the two claim UPDATEs (ClaimNext/ClaimItem) and never overwritten, unlike
	// lease_updated which RenewLease/StartWork rewrite. No backfill: rows claimed
	// before this column existed keep '' and are excluded from the report.
	{27, `
ALTER TABLE items ADD COLUMN first_claimed_at TEXT NOT NULL DEFAULT '';
`},
	// v28 — durable "was started" witness on tasks. Set ONCE by the two task
	// claim UPDATEs (ClaimTask, resume-claim) and never rewritten or cleared:
	// ResetTaskAttempts zeroes attempts, so attempts alone cannot say a task was
	// ever started. '' = no recorded first claim. No backfill: rows claimed
	// before v28 stay '' and keep counting through attempts>0 / in-progress.
	{28, `
ALTER TABLE tasks ADD COLUMN first_claimed_at TEXT NOT NULL DEFAULT '';
`},
	// v29 — the host token that issued each session. Set by the SERVER at mint from the
	// authenticated bearer (never from client input), so DiscardMintedToken can revoke
	// exactly the sessions one token issued instead of every session on the host.
	// '' = bootstrap/legacy/in-process mint: unattributed, never matched by a discard.
	// No backfill: pre-v29 sessions stay ''.
	{29, `
ALTER TABLE sessions ADD COLUMN token_id TEXT NOT NULL DEFAULT '';
`},
	// v30 — the router's own record of which Mac each lane belongs to (owner decision 2026-11-25). Set and
	// retired ONLY by the router operator (never served, never relayed); never derived from a thread's
	// self-asserted host. A lane may hold several active pins (it can run on more than one Mac). History is
	// kept: a pin is retired (retired = timestamp), never deleted. REPORT-ONLY today: serve.go counts the
	// verdict at Wait and changes no outcome. The partial unique index forbids two ACTIVE rows for one
	// (agent, machine_id); a retired row does not block re-pinning.
	{30, `
CREATE TABLE IF NOT EXISTS lane_machine_pins (
    agent      TEXT NOT NULL,
    machine_id TEXT NOT NULL,
    set_by     TEXT NOT NULL DEFAULT '',
    reason     TEXT NOT NULL DEFAULT '',
    created    TEXT NOT NULL,
    retired    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (agent, machine_id, created)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_lane_machine_pins_active ON lane_machine_pins(agent, machine_id) WHERE retired = '';
`},
	// v31 gives each task row an identity independent of its editable contents
	// and mutable (agent, task_id) address. Existing rows get one at migration.
	{31, `
ALTER TABLE tasks ADD COLUMN row_identity TEXT NOT NULL DEFAULT '';
UPDATE tasks SET row_identity=lower(hex(randomblob(16))) WHERE row_identity='';
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_row_identity ON tasks(row_identity) WHERE row_identity<>'';
CREATE TRIGGER IF NOT EXISTS tasks_reject_supplied_identity BEFORE INSERT ON tasks
WHEN NEW.row_identity<>''
BEGIN
    SELECT RAISE(ABORT, 'task row identity is assigned by the store');
END;
CREATE TRIGGER IF NOT EXISTS tasks_assign_row_identity AFTER INSERT ON tasks
WHEN NEW.row_identity=''
BEGIN
    UPDATE tasks SET row_identity=lower(hex(randomblob(16))) WHERE agent=NEW.agent AND task_id=NEW.task_id;
END;
CREATE TRIGGER IF NOT EXISTS tasks_keep_row_identity BEFORE UPDATE OF row_identity ON tasks
WHEN OLD.row_identity<>'' AND NEW.row_identity<>OLD.row_identity
BEGIN
    SELECT RAISE(ABORT, 'task row identity is immutable');
END;
-- Receipt generations survive deletion as tombstones. Existing receipts are
-- intentionally unbound: migration cannot prove their historic task identity.
CREATE TABLE IF NOT EXISTS receipt_check_generation (
    key TEXT PRIMARY KEY,
    generation TEXT NOT NULL,
    bound_identity TEXT NOT NULL DEFAULT ''
);
-- Local cutover epoch is deliberately not copied from another store.
CREATE TABLE IF NOT EXISTS receipt_check_epoch (
    singleton INTEGER PRIMARY KEY CHECK(singleton=1),
    epoch TEXT NOT NULL
);
INSERT OR IGNORE INTO receipt_check_epoch(singleton,epoch) VALUES(1,lower(hex(randomblob(16))));
INSERT OR IGNORE INTO receipt_check_generation(key,generation,bound_identity)
 SELECT key,lower(hex(randomblob(16))),'' FROM state WHERE substr(key,1,13)='task-receipt:';
CREATE TRIGGER IF NOT EXISTS receipt_generation_insert AFTER INSERT ON state
WHEN substr(NEW.key,1,13)='task-receipt:'
BEGIN
 INSERT INTO receipt_check_generation(key,generation,bound_identity) VALUES(NEW.key,lower(hex(randomblob(16))),'')
 ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
END;
CREATE TRIGGER IF NOT EXISTS receipt_generation_update AFTER UPDATE ON state
BEGIN
 INSERT INTO receipt_check_generation(key,generation,bound_identity)
 SELECT OLD.key,lower(hex(randomblob(16))),'' WHERE substr(OLD.key,1,13)='task-receipt:'
 ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
 INSERT INTO receipt_check_generation(key,generation,bound_identity)
 SELECT NEW.key,lower(hex(randomblob(16))),'' WHERE NEW.key<>OLD.key AND substr(NEW.key,1,13)='task-receipt:'
 ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
END;
CREATE TRIGGER IF NOT EXISTS receipt_generation_delete AFTER DELETE ON state
WHEN substr(OLD.key,1,13)='task-receipt:'
BEGIN
 INSERT INTO receipt_check_generation(key,generation,bound_identity) VALUES(OLD.key,lower(hex(randomblob(16))),'')
 ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
END;
CREATE TRIGGER IF NOT EXISTS receipt_generation_task_change AFTER UPDATE OF status,result_ref,agent,task_id ON tasks
WHEN OLD.status<>NEW.status OR OLD.result_ref<>NEW.result_ref OR OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id
BEGIN
 UPDATE receipt_check_generation SET generation=lower(hex(randomblob(16))),bound_identity=''
 WHERE key IN ('task-receipt:'||OLD.agent||'/'||OLD.task_id, 'task-receipt:'||NEW.agent||'/'||NEW.task_id);
END;
CREATE TABLE IF NOT EXISTS task_transfer_custody (
    transfer_id TEXT PRIMARY KEY,
    row_identity TEXT NOT NULL,
    from_agent TEXT NOT NULL,
    from_task_id TEXT NOT NULL,
    to_agent TEXT NOT NULL,
    to_task_id TEXT NOT NULL,
    responsible_party TEXT NOT NULL,
    collision INTEGER NOT NULL,
    active INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_transfer_custody_pair ON task_transfer_custody(from_agent,to_agent,active);
CREATE INDEX IF NOT EXISTS idx_transfer_custody_from ON task_transfer_custody(from_agent,from_task_id,active);
CREATE INDEX IF NOT EXISTS idx_transfer_custody_to ON task_transfer_custody(to_agent,to_task_id,active);
-- A validated component move installs an exact per-row plan only inside its transaction.
CREATE TABLE IF NOT EXISTS task_transfer_scope (
 row_identity TEXT PRIMARY KEY, from_agent TEXT NOT NULL, from_task_id TEXT NOT NULL,
 to_agent TEXT NOT NULL, to_task_id TEXT NOT NULL, blocked_by TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS tasks_guard_direct_dependency_move BEFORE UPDATE OF agent,task_id ON tasks
WHEN (OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id)
 AND NOT EXISTS (SELECT 1 FROM task_transfer_scope p WHERE p.row_identity=OLD.row_identity
  AND p.from_agent=OLD.agent AND p.from_task_id=OLD.task_id
  AND p.to_agent=NEW.agent AND p.to_task_id=NEW.task_id AND p.blocked_by=NEW.blocked_by)
 AND (OLD.blocked_by<>'' OR EXISTS (SELECT 1 FROM tasks c WHERE c.agent=OLD.agent AND c.blocked_by=OLD.task_id)
  OR EXISTS (SELECT 1 FROM tasks c WHERE c.agent=NEW.agent AND c.blocked_by=NEW.task_id))
BEGIN SELECT RAISE(ABORT,'dependency move requires component transfer'); END;
CREATE TRIGGER IF NOT EXISTS tasks_reject_moved_blocker_delete BEFORE DELETE ON tasks
WHEN EXISTS (SELECT 1 FROM task_transfer_custody c WHERE c.row_identity=OLD.row_identity
 AND ((c.active=1 AND c.to_agent=OLD.agent AND c.to_task_id=OLD.task_id)
   OR (c.active=0 AND c.from_agent=OLD.agent AND c.from_task_id=OLD.task_id)))
 AND EXISTS (SELECT 1 FROM tasks child WHERE child.agent=OLD.agent AND child.blocked_by=OLD.task_id)
BEGIN SELECT RAISE(ABORT,'cannot delete transferred task with dependents'); END;
CREATE TRIGGER IF NOT EXISTS tasks_reject_leased_move BEFORE UPDATE OF agent,task_id ON tasks
WHEN (OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id) AND (
 (OLD.lease_token<>'' AND (datetime(OLD.lease_expires) IS NULL OR datetime(OLD.lease_expires)>datetime('now')))
 OR EXISTS (SELECT 1 FROM wake_events w WHERE w.agent=OLD.agent AND w.source_kind='ledger_task' AND w.source_id=OLD.task_id AND w.status='leased'
   AND (datetime(w.lease_expires) IS NULL OR datetime(w.lease_expires)>datetime('now'))))
BEGIN SELECT RAISE(ABORT,'cannot move actively leased task'); END;
CREATE TRIGGER IF NOT EXISTS tasks_capture_move AFTER UPDATE OF agent,task_id ON tasks
WHEN OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id
BEGIN
  UPDATE task_transfer_custody SET active=0 WHERE active=1 AND row_identity=OLD.row_identity
    AND to_agent=OLD.agent AND to_task_id=OLD.task_id AND from_agent=NEW.agent AND from_task_id=NEW.task_id;
  INSERT INTO task_transfer_custody(transfer_id,row_identity,from_agent,from_task_id,to_agent,to_task_id,responsible_party,collision,active)
    SELECT lower(hex(randomblob(16))),OLD.row_identity,OLD.agent,OLD.task_id,NEW.agent,NEW.task_id,OLD.responsible_party,CASE WHEN OLD.task_id<>NEW.task_id THEN 1 ELSE 0 END,1 WHERE changes()=0;
END;
CREATE TABLE IF NOT EXISTS task_transfer_legacy_audit (
    audit_id TEXT PRIMARY KEY, ts TEXT NOT NULL, task_id TEXT NOT NULL,
    agent TEXT NOT NULL, op TEXT NOT NULL, session_id TEXT NOT NULL,
    thread_id TEXT NOT NULL, host TEXT NOT NULL, verdict TEXT NOT NULL,
    reason TEXT NOT NULL
);
INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason)
SELECT lower(hex(randomblob(16))),ts,task_id,agent,op,session_id,thread_id,host,verdict,reason
FROM task_lease_log WHERE op IN ('alias-transfer','alias-transfer-reverse');
CREATE INDEX IF NOT EXISTS idx_transfer_legacy_from ON task_transfer_legacy_audit(
  json_extract(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_agent'),
  json_extract(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_task_id'))
WHERE op IN ('alias-transfer','alias-transfer-reverse')
  AND json_type(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_agent')='text'
  AND json_type(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_task_id')='text';
CREATE VIEW IF NOT EXISTS task_retired_addresses AS
SELECT from_agent AS agent, from_task_id AS task_id, row_identity
FROM task_transfer_custody c WHERE active=1
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.row_identity=c.row_identity AND t.agent=c.from_agent AND t.task_id=c.from_task_id)
UNION ALL
SELECT to_agent AS agent, to_task_id AS task_id, row_identity
FROM task_transfer_custody c WHERE active=0
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.row_identity=c.row_identity AND t.agent=c.to_agent AND t.task_id=c.to_task_id)
UNION ALL
SELECT to_agent AS agent, to_task_id AS task_id, row_identity
FROM task_transfer_custody c WHERE active=1
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.row_identity=c.row_identity AND t.agent=c.to_agent AND t.task_id=c.to_task_id)
UNION ALL
SELECT from_agent AS agent, from_task_id AS task_id, row_identity
FROM task_transfer_custody c WHERE active=0
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.row_identity=c.row_identity AND t.agent=c.from_agent AND t.task_id=c.from_task_id)
UNION ALL
SELECT json_extract(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_agent') AS agent,
       json_extract(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_task_id') AS task_id,
       '' AS row_identity
FROM task_transfer_legacy_audit
WHERE op IN ('alias-transfer','alias-transfer-reverse')
  AND json_type(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_agent')='text'
  AND json_type(CASE WHEN json_valid(reason) THEN reason ELSE '{}' END,'$.from_task_id')='text';
-- A legacy wake at a retired address has no immutable source identity. A
-- claim of today's occupant cannot establish that it fulfilled that wake.
DROP TRIGGER IF EXISTS ack_wake_on_task_claim;
CREATE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
 UPDATE wake_events SET status='acked',ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
 WHERE agent=NEW.agent AND status='leased'
   AND ((source_kind='ledger_task' AND source_id=NEW.task_id) OR (source_kind='requirement' AND NEW.task_id='requirement/'||source_id) OR source_kind='lane')
   AND NOT (source_kind='ledger_task' AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=wake_events.agent AND r.task_id=wake_events.source_id));
END;
CREATE TRIGGER IF NOT EXISTS tasks_fence_retired_insert BEFORE INSERT ON tasks
WHEN EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id IN (NEW.task_id, NEW.blocked_by))
BEGIN
    SELECT RAISE(ABORT, 'retired task address');
END;
CREATE TRIGGER IF NOT EXISTS tasks_fence_retired_identity BEFORE UPDATE OF agent,task_id ON tasks
WHEN (OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id)
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.task_id)
 AND NOT EXISTS (SELECT 1 FROM task_transfer_custody c WHERE c.active=1 AND c.row_identity=OLD.row_identity
     AND c.to_agent=OLD.agent AND c.to_task_id=OLD.task_id AND c.from_agent=NEW.agent AND c.from_task_id=NEW.task_id)
 AND NOT EXISTS (SELECT 1 FROM task_transfer_custody c WHERE c.active=0 AND c.row_identity=OLD.row_identity
     AND c.from_agent=OLD.agent AND c.from_task_id=OLD.task_id AND c.to_agent=NEW.agent AND c.to_task_id=NEW.task_id)
BEGIN
    SELECT RAISE(ABORT, 'retired task address');
END;
CREATE TRIGGER IF NOT EXISTS tasks_fence_retired_dependency BEFORE UPDATE OF agent,blocked_by ON tasks
WHEN (OLD.agent<>NEW.agent OR OLD.blocked_by<>NEW.blocked_by)
 AND NEW.blocked_by<>''
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.blocked_by)
 AND NOT EXISTS (
     SELECT 1 FROM task_transfer_custody child JOIN task_transfer_custody blocker
       ON blocker.from_agent=child.from_agent AND blocker.to_agent=child.to_agent
     WHERE child.active=1 AND child.row_identity=OLD.row_identity
       AND child.to_agent=OLD.agent AND child.to_task_id=OLD.task_id
       AND child.from_agent=NEW.agent AND child.from_task_id=NEW.task_id
       AND blocker.to_task_id=OLD.blocked_by AND blocker.from_task_id=NEW.blocked_by)
 AND NOT EXISTS (
     SELECT 1 FROM task_transfer_custody child JOIN task_transfer_custody blocker
       ON blocker.from_agent=child.from_agent AND blocker.to_agent=child.to_agent
     WHERE child.active=0 AND child.row_identity=OLD.row_identity
       AND child.from_agent=OLD.agent AND child.from_task_id=OLD.task_id
       AND child.to_agent=NEW.agent AND child.to_task_id=NEW.task_id
       AND blocker.from_task_id=OLD.blocked_by AND blocker.to_task_id=NEW.blocked_by)
BEGIN
    SELECT RAISE(ABORT, 'retired task dependency');
END;
CREATE TRIGGER IF NOT EXISTS wakes_fence_retired_insert BEFORE INSERT ON wake_events
WHEN NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased','acked')
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.source_id)
BEGIN
    SELECT RAISE(ABORT, 'retired task wake');
END;
CREATE TRIGGER IF NOT EXISTS wakes_fence_retired_update BEFORE UPDATE OF agent,source_kind,source_id,status ON wake_events
WHEN NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased','acked')
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.source_id)
 AND NOT (OLD.status='leased' AND NEW.status='pending'
   AND OLD.agent=NEW.agent AND OLD.source_kind=NEW.source_kind AND OLD.source_id=NEW.source_id
   AND OLD.event_id=NEW.event_id AND OLD.event_key=NEW.event_key
   AND NEW.lease_token='' AND NEW.lease_expires='')
BEGIN
    SELECT RAISE(ABORT, 'retired task wake');
END;
`},
	{32, `
-- Identity-bound wake recovery and custody fencing.
CREATE TABLE IF NOT EXISTS wake_task_binding (event_id TEXT PRIMARY KEY, row_identity TEXT NOT NULL);
DROP TRIGGER IF EXISTS ack_wake_on_task_claim;
CREATE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
WHEN NEW.lease_token<>'' AND OLD.lease_token=''
BEGIN
 UPDATE wake_events SET status='acked',ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,lease_token='',lease_expires='',updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
 WHERE agent=NEW.agent AND status='leased'
   AND NOT EXISTS (SELECT 1 FROM wake_task_binding b WHERE b.event_id=wake_events.event_id AND b.row_identity<>NEW.row_identity)
   AND ((source_kind='ledger_task' AND source_id=NEW.task_id) OR (source_kind='requirement' AND NEW.task_id='requirement/'||source_id) OR source_kind='lane')
   AND NOT (source_kind='ledger_task' AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=wake_events.agent AND r.task_id=wake_events.source_id) AND NOT EXISTS (SELECT 1 FROM wake_task_binding b WHERE b.event_id=wake_events.event_id AND b.row_identity=NEW.row_identity));
END;
-- Trusted service role can write this scope and may forge it; it is not an
-- authorization boundary against arbitrary SQL by compromised service credentials.
CREATE TABLE IF NOT EXISTS wake_legacy_failure_scope (event_id TEXT PRIMARY KEY, lease_token TEXT NOT NULL);
DROP TRIGGER IF EXISTS wakes_guard_ambiguous_active;
CREATE TRIGGER IF NOT EXISTS wakes_guard_ambiguous_active BEFORE UPDATE ON wake_events
WHEN OLD.source_kind='ledger_task' AND OLD.status='leased'
 AND (EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=OLD.agent AND r.task_id=OLD.source_id) OR EXISTS (SELECT 1 FROM wake_task_binding b WHERE b.event_id=OLD.event_id))
 AND NOT EXISTS (SELECT 1 FROM wake_task_binding b JOIN tasks t ON t.row_identity=b.row_identity WHERE b.event_id=OLD.event_id AND t.agent=OLD.agent AND t.task_id=OLD.source_id)
 AND NOT EXISTS (SELECT 1 FROM wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token)

 AND NOT (NEW.status='superseded' AND NEW.lease_token='' AND NEW.lease_expires=''
  AND NEW.agent=OLD.agent AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id
  AND NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.reason=OLD.reason
  AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created AND NEW.last_error=OLD.last_error
  AND julianday(OLD.lease_expires) IS NOT NULL AND julianday(OLD.lease_expires)<=julianday('now','-0.001 seconds')
  AND EXISTS (SELECT 1 FROM task_transfer_scope p JOIN tasks t ON t.row_identity=p.row_identity
    WHERE p.from_agent=OLD.agent AND p.from_task_id=OLD.source_id AND t.agent=p.to_agent AND t.task_id=p.to_task_id
    AND NEW.ack_ref='superseded:alias-transferred:'||p.to_agent||'/'||OLD.source_id)) AND NOT (NEW.status IN ('pending','terminal_failed') AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error='wake lease expired without a store acknowledgment' AND NEW.agent=OLD.agent AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id AND NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.reason=OLD.reason AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created AND NEW.ack_ref=OLD.ack_ref AND julianday(OLD.lease_expires) IS NOT NULL AND julianday(OLD.lease_expires)<=julianday('now','-0.001 seconds'))
BEGIN SELECT RAISE(ABORT,'active ambiguous wake custody'); END;
DROP TRIGGER IF EXISTS wakes_fence_retired_insert;
-- Every leased task wake keeps its address, lease and evidence until a
-- fenced settlement, validated task claim, expiry or scoped transfer.
DROP TRIGGER IF EXISTS wakes_guard_active_task_update;
CREATE TRIGGER wakes_guard_active_task_update BEFORE UPDATE ON wake_events
WHEN OLD.status='leased'
 AND NOT (
  NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.agent=OLD.agent
  AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id
  AND NEW.reason=OLD.reason AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created
  AND (
   (NEW.status=OLD.status AND NEW.lease_token=OLD.lease_token AND NEW.lease_expires=OLD.lease_expires AND NEW.ack_ref=OLD.ack_ref AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt AND NEW.updated=OLD.updated)
   OR (NEW.status='acked' AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt
      AND ((EXISTS (SELECT 1 FROM tasks t WHERE t.agent=OLD.agent AND t.status='in-progress' AND t.lease_token<>'' AND julianday(t.lease_expires)>julianday('now','+0.001 seconds') AND ((OLD.source_kind='ledger_task' AND t.task_id=OLD.source_id) OR (OLD.source_kind='requirement' AND t.task_id='requirement/'||OLD.source_id) OR (OLD.source_kind='lane' AND OLD.source_id=OLD.agent)) AND NEW.ack_ref='task-lease:'||t.agent||':'||t.task_id||':'||t.lease_token)) OR EXISTS (SELECT 1 FROM items i WHERE i.to_agent=OLD.agent AND i.status IN ('claimed','working') AND i.lease_token<>'' AND julianday(i.lease_expires)>julianday('now','+0.001 seconds') AND ((OLD.source_kind='router_item' AND i.id=OLD.source_id) OR (OLD.source_kind='lane' AND OLD.source_id=OLD.agent)) AND NEW.ack_ref='router-lease:'||i.id||':'||i.lease_token)))
   OR (EXISTS (SELECT 1 FROM wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token)
      AND NEW.lease_token='' AND NEW.lease_expires=''
      AND ((NEW.status IN ('pending','terminal_failed') AND NEW.ack_ref=OLD.ack_ref) OR (NEW.status='acked' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt)))
   OR (NEW.status IN ('pending','terminal_failed') AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error='wake lease expired without a store acknowledgment' AND NEW.ack_ref=OLD.ack_ref AND julianday(OLD.lease_expires) IS NOT NULL AND julianday(OLD.lease_expires)<=julianday('now','-0.001 seconds'))
   OR (NEW.status='superseded' AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt AND julianday(OLD.lease_expires) IS NOT NULL AND julianday(OLD.lease_expires)<=julianday('now','-0.001 seconds') AND EXISTS (SELECT 1 FROM task_transfer_scope p JOIN tasks t ON t.row_identity=p.row_identity WHERE p.from_agent=OLD.agent AND p.from_task_id=OLD.source_id AND t.agent=p.to_agent AND t.task_id=p.to_task_id AND NEW.ack_ref='superseded:alias-transferred:'||p.to_agent||'/'||OLD.source_id))
  )
 )
BEGIN SELECT RAISE(ABORT,'active task wake custody'); END;
DROP TRIGGER IF EXISTS wakes_guard_ambiguous_delete;
CREATE TRIGGER wakes_guard_ambiguous_delete BEFORE DELETE ON wake_events
WHEN OLD.status='leased'

BEGIN SELECT RAISE(ABORT,'active ambiguous wake custody'); END;
CREATE TRIGGER IF NOT EXISTS wakes_fence_retired_insert BEFORE INSERT ON wake_events
WHEN NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased','acked')
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.source_id)
 AND NOT EXISTS (SELECT 1 FROM wake_task_binding b JOIN tasks t ON t.row_identity=b.row_identity WHERE b.event_id=NEW.event_id AND t.agent=NEW.agent AND t.task_id=NEW.source_id)
BEGIN
    SELECT RAISE(ABORT, 'retired task wake');
END;
DROP TRIGGER IF EXISTS wakes_fence_retired_update;
CREATE TRIGGER IF NOT EXISTS wakes_fence_retired_update BEFORE UPDATE OF agent,source_kind,source_id,status ON wake_events
WHEN NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased','acked','terminal_failed')
 AND EXISTS (SELECT 1 FROM task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.source_id)
 AND NOT EXISTS (SELECT 1 FROM wake_task_binding b JOIN tasks t ON t.row_identity=b.row_identity WHERE b.event_id=NEW.event_id AND t.agent=NEW.agent AND t.task_id=NEW.source_id)
 AND NOT (OLD.status='leased' AND NEW.status IN ('pending','terminal_failed')
   AND OLD.agent=NEW.agent AND OLD.source_kind=NEW.source_kind AND OLD.source_id=NEW.source_id
   AND OLD.event_id=NEW.event_id AND OLD.event_key=NEW.event_key
   AND NEW.lease_token='' AND NEW.lease_expires=''
   AND ((julianday(OLD.lease_expires) IS NOT NULL AND julianday(OLD.lease_expires)<=julianday('now','-0.001 seconds'))
     OR EXISTS (SELECT 1 FROM wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token)))
BEGIN
    SELECT RAISE(ABORT, 'retired task wake');
END;
`},
}

// migrate applies any pending numbered migrations, tracked via the SQLite
// user_version pragma. Idempotent — safe to call on every Open: a database
// already at the current version applies nothing.
// migrate is safe under CROSS-PROCESS concurrency on a fresh database. Two
// `sirsi` processes opening the same new store both start at user_version 0;
// because WAL lets a reader see a snapshot, a naive read-then-migrate lets the
// slower process re-run an already-applied step (e.g. `ALTER … ADD lease_token`
// → "duplicate column name"). The cutover makes this common — every agent opens
// the store. So each step runs under an explicit `BEGIN IMMEDIATE` (which grabs
// the write lock up front, contending via busy_timeout) and RE-READS
// user_version inside that lock: if a peer already advanced it, this process
// rolls back and re-loops instead of double-applying. All statements run on one
// pinned connection so the manual BEGIN/COMMIT is not spread across the pool.
func (s *SQLiteStore) migrate() error {
	if !s.dialect().hasPragmas {
		// Postgres: schema is owned by router_migrator (pg/schema.sql); OpenPostgres
		// already verified router.schema_version. Nothing to do here.
		return nil
	}
	ctx := context.Background()
	// Pinning the connection establishes it — which on a FRESH database runs the
	// DSN pragmas, and setting journal_mode=WAL needs a brief exclusive lock. Two
	// processes opening the same new store race there and one sees SQLITE_BUSY at
	// connection-establishment, before any migration statement. Retry the pin on
	// busy so a concurrent first-open never fails the whole Open.
	conn, err := pinConnWithRetry(ctx, s.db.db)
	if err != nil {
		return fmt.Errorf("routerstore: migrate: pin connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	// Re-assert busy_timeout on this pinned connection for the BEGIN IMMEDIATE loop.
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 5000;`); err != nil {
		return fmt.Errorf("routerstore: migrate: set busy_timeout: %w", err)
	}

	initialVersion := -1
	for {
		var version int
		if err := conn.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&version); err != nil {
			return fmt.Errorf("routerstore: migrate: read user_version: %w", err)
		}
		if initialVersion < 0 {
			initialVersion = version
		}
		maxVersion := migrations[len(migrations)-1].version
		if version > maxVersion {
			return tooNewError(version, maxVersion, readMigrationProvenance(ctx, conn))
		}
		if version == maxVersion {
			return nil // up to date
		}
		// Version zero is first creation, not advancement of a deployed schema.
		// A clean host must be installable without a hidden migration override.
		if initialVersion > 0 && isSharedProductionStore(s.path) && os.Getenv("SIRSI_ALLOW_SCHEMA_MIGRATE") != "1" {
			return fmt.Errorf("routerstore: live schema advancement v%d→v%d is a deployment event; set SIRSI_ALLOW_SCHEMA_MIGRATE=1 only during an atomic reviewed binary rollout", version, maxVersion)
		}
		var next schemaMigration
		for _, candidate := range migrations {
			if candidate.version > version {
				next = candidate
				break
			}
		}

		// BEGIN IMMEDIATE acquires the write lock now (waiting up to busy_timeout
		// for a peer mid-migration) so the version re-check below is authoritative.
		// A fresh-init race can still surface SQLITE_BUSY before the lock is
		// grantable; retry with a bounded backoff rather than failing the Open.
		if err := beginImmediateWithRetry(ctx, conn); err != nil {
			return fmt.Errorf("routerstore: migrate to v%d: begin immediate: %w", next.version, err)
		}
		var locked int
		if err := conn.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&locked); err != nil {
			_, _ = conn.ExecContext(ctx, `ROLLBACK;`)
			return fmt.Errorf("routerstore: migrate to v%d: re-read user_version: %w", next.version, err)
		}
		if locked != version {
			// A concurrent opener already advanced past i under the lock. Bail out
			// of this attempt and re-evaluate from the top — no double-apply.
			if _, err := conn.ExecContext(ctx, `ROLLBACK;`); err != nil {
				return fmt.Errorf("routerstore: migrate to v%d: rollback stale: %w", next.version, err)
			}
			continue
		}
		// The gate: refuse a one-way write to shared state from source nobody
		// else can rebuild. Checked under the write lock so the version pair
		// reported is the one actually about to be applied.
		if gateErr := checkMigrationAllowed(version, next.version, s.path); gateErr != nil {
			_, _ = conn.ExecContext(ctx, `ROLLBACK;`)
			return gateErr
		}
		if _, err := conn.ExecContext(ctx, next.sql); err != nil {
			// Always roll back on any Exec failure, including "duplicate column
			// name". A migration's SQL runs as one multi-statement Exec; SQLite
			// executes each statement in order and stops at the first failure, but
			// the statements that already ran are NOT automatically undone — only
			// the surrounding ROLLBACK undoes them. A prior version of this code
			// treated "duplicate column name" as proof the WHOLE step already
			// applied and skipped straight to recording the new version without
			// rolling back; SSA's independent reproduction (PR #745 review) showed
			// that when only PART of a multi-column migration's columns already
			// exist, that path committed a partially-applied schema — exactly the
			// silent-drift failure this gate exists to prevent (rs-32a). There is
			// no way to tell "duplicate column, safe to skip" apart from "duplicate
			// column, mid-migration partial state" from the error string alone, so
			// treat every Exec failure the same: roll back, fail closed, return the
			// error. Idempotent re-application of a column-add migration (needed by
			// the backward-version tests that replay an old user_version) must be
			// achieved by giving those tests a schema that is GENUINELY at that
			// older version — see TestThreadMigrationIsCeilingAndUpgradesV15 and
			// TestMigration11ReplacesAgentWideWakeAckTriggers, which now roll back
			// the v21 scope columns/indexes before faking the older user_version —
			// never by having production code guess that an error is harmless.
			_, _ = conn.ExecContext(ctx, `ROLLBACK;`)
			return fmt.Errorf("routerstore: migrate to v%d: %w", next.version, err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", next.version)); err != nil {
			_, _ = conn.ExecContext(ctx, `ROLLBACK;`)
			return fmt.Errorf("routerstore: migrate to v%d: set user_version: %w", next.version, err)
		}
		recordMigrationProvenance(ctx, conn, next.version)
		if _, err := conn.ExecContext(ctx, `COMMIT;`); err != nil {
			return fmt.Errorf("routerstore: migrate to v%d: commit: %w", next.version, err)
		}
	}
}

func checkSchemaCompatibility(current, maxSupported int) error {
	if current > maxSupported {
		return fmt.Errorf("routerstore: migrate: database is at schema version %d, newer than this binary understands (max %d) — refusing to touch it", current, maxSupported)
	}
	return nil
}

func isSharedProductionStore(path string) bool {
	if path == "" || path == ":memory:" {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return true // unknown identity fails closed
	}
	live := filepath.Join(home, ".sirsi", "router.db")
	if liveInfo, liveErr := os.Stat(live); liveErr == nil {
		if pathInfo, pathErr := os.Stat(path); pathErr == nil {
			return os.SameFile(liveInfo, pathInfo)
		}
	}
	// Pre-creation fallback: resolve cwd, symlinked parent directories, and
	// case-folding without requiring the database file itself to exist.
	canonical := func(p string) (string, error) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		if resolved, resolveErr := filepath.EvalSymlinks(abs); resolveErr == nil {
			return resolved, nil
		}
		parent, base := filepath.Dir(abs), filepath.Base(abs)
		resolvedParent, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return filepath.Clean(abs), nil
		}
		return filepath.Join(resolvedParent, base), nil
	}
	p, pErr := canonical(path)
	l, lErr := canonical(live)
	if pErr != nil || lErr != nil {
		return true
	}
	return strings.EqualFold(filepath.Clean(p), filepath.Clean(l))
}

// pinConnWithRetry acquires a pinned connection, retrying on a transient
// SQLITE_BUSY at connection-establishment — the fresh-DB WAL-init window where
// two processes contend to set journal_mode. Bounded ~5s (25 × 200ms).
func pinConnWithRetry(ctx context.Context, db *sql.DB) (*sql.Conn, error) {
	const attempts = 25
	var err error
	for a := 0; a < attempts; a++ {
		var conn *sql.Conn
		conn, err = db.Conn(ctx)
		if err == nil {
			// Force the connection to actually establish (run DSN pragmas) now, so
			// a WAL-init busy surfaces here where we can retry it, not later.
			if _, perr := conn.ExecContext(ctx, `PRAGMA user_version;`); perr == nil {
				return conn, nil
			} else {
				_ = conn.Close()
				err = perr
			}
		}
		// isReadonlyContention, not just isBusy: writeretry.go's whole finding
		// was that WAL-recovery contention surfaces as SQLITE_READONLY(8), not
		// SQLITE_BUSY(5), so busy_timeout never engages. That fix only covered
		// s.exec's write path — every plain connection-establish (every CLI
		// invocation's first touch of the store, e.g. `thread register`) ran
		// through THIS function unprotected, so a fleet busy enough to trigger
		// the contention failed registration outright with no retry (owner
		// report 2026-08-07: codex-nexus repeatedly could not register).
		if !isBusy(err) && !isReadonlyContention(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, err
}

// beginImmediateWithRetry runs BEGIN IMMEDIATE, retrying on a transient
// SQLITE_BUSY / "database is locked" — the fresh-init WAL window where two
// processes race to create -wal/-shm and grab the first write lock. busy_timeout
// covers most contention; this bounded backoff covers the residual init race so
// a concurrent first-open never fails the whole Open. ~5s ceiling (25 × 200ms),
// well beyond any real fresh-DB migration (a few ALTERs).
func beginImmediateWithRetry(ctx context.Context, conn *sql.Conn) error {
	const attempts = 25
	var err error
	for a := 0; a < attempts; a++ {
		if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE;`); err == nil {
			return nil
		}
		if !isBusy(err) && !isReadonlyContention(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return err
}

// isBusy reports whether err is a SQLite busy/locked condition (driver-agnostic
// string match — modernc surfaces these as text, e.g. "database is locked (5)").
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "(5)")
}
