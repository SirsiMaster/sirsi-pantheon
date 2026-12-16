-- Router ledger — Postgres schema (ADR-062 §1/§3, Migration step rs-05).
--
-- This is the SQLite schema at user_version 18 (internal/routerstore/store.go
-- migrations 1..18) translated once, plus the ADR-062 §3 identity tables
-- (sessions, lease_sessions) and identity columns on threads. A Postgres ledger is
-- always created fresh by `sirsi router migrate` from a quiesced SQLite dump
-- (rs-12). There is no migration chain: this file IS the upgrade — every
-- statement is re-runnable (IF NOT EXISTS / OR REPLACE / ADD COLUMN IF NOT
-- EXISTS), the job applies it in one transaction, and the version row is
-- written last. Proof: scripts/router-service/test-apply-schema-upgrade.sh.
--
-- Translation rules (keep in sync with the dialect layer, rs-06):
--   TEXT timestamps stay TEXT (RFC3339, UTC) — the store code compares them as
--     strings, and the migration diff (rs-12) must be byte-for-byte.
--   INSERT OR IGNORE                  → INSERT ... ON CONFLICT DO NOTHING
--   lower(hex(randomblob(16)))        → router.rand_hex32()
--   strftime('%Y-%m-%dT%H:%M:%SZ','now') → router.now_rfc3339()
--   BLOB                              → BYTEA
--   trigger WHEN with EXISTS(...)     → EXISTS moved into the function body
--     (Postgres trigger WHEN clauses cannot contain subqueries)
--
-- Roles (see roles.sql): DDL runs as router_migrator (owner); the service
-- runs as router_service with DML only. Nothing here is executed by a Mac.

CREATE SCHEMA IF NOT EXISTS router;
SET search_path = router;

-- ── helpers ────────────────────────────────────────────────────────────────

CREATE OR REPLACE FUNCTION router.now_rfc3339() RETURNS TEXT
LANGUAGE sql STABLE AS $$
  SELECT to_char((now() AT TIME ZONE 'UTC'), 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
$$;

-- 32 lowercase hex chars, same shape as SQLite's lower(hex(randomblob(16))).
CREATE OR REPLACE FUNCTION router.rand_hex32() RETURNS TEXT
LANGUAGE sql VOLATILE AS $$
  SELECT md5(random()::text || clock_timestamp()::text || txid_current()::text)
$$;

-- ── schema version (pairs with SQLite PRAGMA user_version) ─────────────────
-- The version row is written at the END of this file (and the job applies the
-- bundle in one transaction): a version is published only after every
-- statement before it succeeded (SSA 2026-09-10, PR #724 P1).

CREATE TABLE IF NOT EXISTS schema_version (
    singleton  BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    version    INTEGER NOT NULL,
    applied_at TEXT    NOT NULL
);

-- The schema job is one transaction. Take its version-row lock before any
-- table DDL so active bridge transactions holding FOR SHARE can finish their
-- task reads instead of deadlocking with the upgrade's later version update.
SELECT version FROM schema_version WHERE singleton FOR UPDATE;

-- ── v1 ─────────────────────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS items (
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
    wake_error        TEXT NOT NULL DEFAULT '',
    -- v2
    lease_token       TEXT    NOT NULL DEFAULT '',
    lease_expires     TEXT    NOT NULL DEFAULT '',
    claimed_by        TEXT    NOT NULL DEFAULT '',
    attempts          INTEGER NOT NULL DEFAULT 0,
    idem_key          TEXT    NOT NULL DEFAULT '',
    source_item       TEXT    NOT NULL DEFAULT '',
    failure_class     TEXT    NOT NULL DEFAULT '',
    occurrences       INTEGER NOT NULL DEFAULT 1,
    first_seen        TEXT    NOT NULL DEFAULT '',
    last_seen         TEXT    NOT NULL DEFAULT '',
    -- v3
    blocked_by        TEXT    NOT NULL DEFAULT '',
    -- v13
    lease_updated     TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_items_to_status      ON items(to_agent, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_items_idem    ON items(idem_key) WHERE idem_key <> '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_items_singleton ON items(source_item, failure_class)
    WHERE source_item <> '' AND failure_class <> '';
CREATE INDEX IF NOT EXISTS idx_items_lease          ON items(status, lease_expires);
CREATE INDEX IF NOT EXISTS idx_items_blocked_by     ON items(blocked_by) WHERE blocked_by <> '';
CREATE INDEX IF NOT EXISTS idx_items_lease_updated  ON items(to_agent, status, lease_updated);

CREATE TABLE IF NOT EXISTS agents (
    id            TEXT PRIMARY KEY,
    registered_at TEXT NOT NULL DEFAULT '',
    last_seen     TEXT NOT NULL DEFAULT '',
    pid           INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

-- ── v2 ─────────────────────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS breakers (
    domain        TEXT PRIMARY KEY,
    failures      INTEGER NOT NULL DEFAULT 0,
    tripped_at    TEXT    NOT NULL DEFAULT '',
    operator_item TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS send_quota (
    sender TEXT NOT NULL,
    bucket TEXT NOT NULL,
    count  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (sender, bucket)
);

CREATE TABLE IF NOT EXISTS counters (
    name  TEXT PRIMARY KEY,
    value INTEGER NOT NULL DEFAULT 0
);

-- ── v3 / v4 / v7 / v9 ──────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS tasks (
    agent             TEXT NOT NULL,
    task_id           TEXT NOT NULL,
    subject           TEXT NOT NULL,
    status            TEXT NOT NULL,
    responsible_party TEXT NOT NULL,
    blocked_by        TEXT NOT NULL DEFAULT '',
    created           TEXT NOT NULL,
    updated           TEXT NOT NULL,
    -- v4
    phase             TEXT NOT NULL DEFAULT '',
    -- v7
    charter           TEXT,
    commissioned_at   TEXT NOT NULL DEFAULT '',
    commissioned_by   TEXT NOT NULL DEFAULT '',
    outline           TEXT,
    timeline          TEXT NOT NULL DEFAULT '[]',
    links             TEXT NOT NULL DEFAULT '[]',
    test_state        TEXT NOT NULL DEFAULT 'untested',
    stage             TEXT NOT NULL DEFAULT 'spec',
    tokens_consumed   INTEGER NOT NULL DEFAULT 0,
    duration_seconds  INTEGER NOT NULL DEFAULT 0,
    -- v9
    lease_token       TEXT NOT NULL DEFAULT '',
    lease_expires     TEXT NOT NULL DEFAULT '',
    claimed_by        TEXT NOT NULL DEFAULT '',
    thread_id         TEXT NOT NULL DEFAULT '',
    attempts          INTEGER NOT NULL DEFAULT 0,
    idempotency_key   TEXT NOT NULL DEFAULT '',
    result_ref        TEXT NOT NULL DEFAULT '',
    failure_reason    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (agent, task_id)
);
CREATE INDEX IF NOT EXISTS idx_tasks_agent_status ON tasks(agent, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_idempotency ON tasks(idempotency_key) WHERE idempotency_key <> '';
CREATE INDEX IF NOT EXISTS idx_tasks_lease ON tasks(status, lease_expires);

-- Stable row identity survives task address and timeline changes. Assignment
-- is controlled by the database so a replacement cannot copy an old identity.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS row_identity TEXT NOT NULL DEFAULT '';
UPDATE tasks SET row_identity=gen_random_uuid()::text WHERE row_identity='';
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_row_identity ON tasks(row_identity) WHERE row_identity<>'';
CREATE OR REPLACE FUNCTION router.tasks_identity_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP='INSERT' THEN
    IF NEW.row_identity<>'' THEN RAISE EXCEPTION 'task row identity is assigned by the store'; END IF;
    NEW.row_identity := gen_random_uuid()::text;
  ELSIF OLD.row_identity<>NEW.row_identity THEN
    RAISE EXCEPTION 'task row identity is immutable';
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS tasks_identity_guard ON tasks;
CREATE TRIGGER tasks_identity_guard BEFORE INSERT OR UPDATE OF row_identity ON tasks
FOR EACH ROW EXECUTE FUNCTION router.tasks_identity_guard();
-- Existing receipts are unbound because migration cannot establish historical
-- ownership. Every later state mutation gets a fresh opaque generation.
CREATE TABLE IF NOT EXISTS receipt_check_generation (
    key TEXT PRIMARY KEY,
    generation TEXT NOT NULL,
    bound_identity TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS receipt_check_epoch (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(singleton),
    epoch TEXT NOT NULL
);
INSERT INTO receipt_check_epoch(singleton,epoch) VALUES(TRUE,gen_random_uuid()::text)
 ON CONFLICT(singleton) DO NOTHING;
-- The legacy writer does not honor schema_version locks. Exclude state
-- writers until both the backfill and trigger installation have committed.
LOCK TABLE state IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO receipt_check_generation(key,generation,bound_identity)
 SELECT key,gen_random_uuid()::text,'' FROM state WHERE left(key,13)='task-receipt:'
 ON CONFLICT(key) DO NOTHING;
CREATE OR REPLACE FUNCTION router.record_receipt_generation() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$
BEGIN
  IF TG_OP IN ('UPDATE','DELETE') AND left(OLD.key,13)='task-receipt:' THEN
    INSERT INTO router.receipt_check_generation(key,generation,bound_identity)
      VALUES(OLD.key,gen_random_uuid()::text,'')
      ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
  END IF;
  IF TG_OP='INSERT' OR (TG_OP='UPDATE' AND NEW.key<>OLD.key) THEN
    IF left(NEW.key,13)='task-receipt:' THEN
      INSERT INTO router.receipt_check_generation(key,generation,bound_identity)
        VALUES(NEW.key,gen_random_uuid()::text,'')
        ON CONFLICT(key) DO UPDATE SET generation=excluded.generation,bound_identity='';
    END IF;
  END IF;
  IF TG_OP='DELETE' THEN RETURN OLD; END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS receipt_generation ON state;
CREATE TRIGGER receipt_generation AFTER INSERT OR UPDATE OR DELETE ON state
FOR EACH ROW EXECUTE FUNCTION router.record_receipt_generation();
CREATE OR REPLACE FUNCTION router.invalidate_receipt_generation_on_task_change() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$
BEGIN
  IF OLD.status<>NEW.status OR OLD.result_ref<>NEW.result_ref OR OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id THEN
    UPDATE router.receipt_check_generation SET generation=gen_random_uuid()::text,bound_identity=''
      WHERE key IN ('task-receipt:'||OLD.agent||'/'||OLD.task_id, 'task-receipt:'||NEW.agent||'/'||NEW.task_id);
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS receipt_generation_task_change ON tasks;
CREATE TRIGGER receipt_generation_task_change AFTER UPDATE OF status,result_ref,agent,task_id ON tasks
FOR EACH ROW EXECUTE FUNCTION router.invalidate_receipt_generation_on_task_change();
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
-- Scoped rows exist only in the validated transfer transaction.
CREATE TABLE IF NOT EXISTS task_transfer_scope (
 row_identity TEXT PRIMARY KEY, from_agent TEXT NOT NULL, from_task_id TEXT NOT NULL,
 to_agent TEXT NOT NULL, to_task_id TEXT NOT NULL, blocked_by TEXT NOT NULL
);
CREATE OR REPLACE FUNCTION router.guard_direct_dependency_move() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
BEGIN
 IF (OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id)
 AND NOT EXISTS (SELECT 1 FROM router.task_transfer_scope p WHERE p.row_identity=OLD.row_identity
  AND p.from_agent=OLD.agent AND p.from_task_id=OLD.task_id
  AND p.to_agent=NEW.agent AND p.to_task_id=NEW.task_id AND p.blocked_by=NEW.blocked_by)
 AND (OLD.blocked_by<>'' OR EXISTS (SELECT 1 FROM router.tasks c WHERE c.agent=OLD.agent AND c.blocked_by=OLD.task_id)
  OR EXISTS (SELECT 1 FROM router.tasks c WHERE c.agent=NEW.agent AND c.blocked_by=NEW.task_id))
 THEN RAISE EXCEPTION 'dependency move requires component transfer'; END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS tasks_guard_direct_dependency_move ON tasks;
CREATE TRIGGER tasks_guard_direct_dependency_move BEFORE UPDATE OF agent,task_id ON tasks
FOR EACH ROW EXECUTE FUNCTION router.guard_direct_dependency_move();
CREATE OR REPLACE FUNCTION router.reject_moved_blocker_delete() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM router.task_transfer_custody c WHERE c.row_identity=OLD.row_identity
      AND ((c.active=1 AND c.to_agent=OLD.agent AND c.to_task_id=OLD.task_id)
        OR (c.active=0 AND c.from_agent=OLD.agent AND c.from_task_id=OLD.task_id)))
     AND EXISTS (SELECT 1 FROM router.tasks child WHERE child.agent=OLD.agent AND child.blocked_by=OLD.task_id)
  THEN RAISE EXCEPTION 'cannot delete transferred task with dependents'; END IF;
  RETURN OLD;
END $$;
DROP TRIGGER IF EXISTS tasks_reject_moved_blocker_delete ON tasks;
CREATE TRIGGER tasks_reject_moved_blocker_delete BEFORE DELETE ON tasks
FOR EACH ROW EXECUTE FUNCTION router.reject_moved_blocker_delete();

-- ── v8 ─────────────────────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS identifiers (
    namespace  TEXT NOT NULL,
    number     INTEGER NOT NULL,
    slug       TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL,
    owner      TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'claimed',
    claimed_at TEXT NOT NULL,
    PRIMARY KEY (namespace, number)
);
CREATE INDEX IF NOT EXISTS idx_identifiers_owner ON identifiers(namespace, owner);

CREATE TABLE IF NOT EXISTS requirements (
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
    updated        TEXT NOT NULL,
    -- v14
    waiver_ref     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_requirements_status ON requirements(status);
CREATE INDEX IF NOT EXISTS idx_requirements_owner  ON requirements(owner, status);

-- ── v10 ────────────────────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS wake_events (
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
CREATE INDEX IF NOT EXISTS idx_wake_events_pending ON wake_events(status, next_attempt, created);
CREATE INDEX IF NOT EXISTS idx_wake_events_agent   ON wake_events(agent, status);
INSERT INTO state(key, value) VALUES ('operational_enforcement_since', router.now_rfc3339())
  ON CONFLICT (key) DO NOTHING;

-- ── v16 ────────────────────────────────────────────────────────────────────

CREATE TABLE IF NOT EXISTS threads (
    thread_id    TEXT PRIMARY KEY,
    agent        TEXT NOT NULL,
    status       TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    payload      BYTEA NOT NULL,
    -- ADR-062 §3: the service mints session at register time and binds it to
    -- (host, runtime, agent). runtime_hash is the binary's code-signature hash.
    host         TEXT NOT NULL DEFAULT '',
    user_id      TEXT NOT NULL DEFAULT '',
    session      TEXT NOT NULL DEFAULT '',
    runtime_hash TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_threads_agent_status ON threads(agent, status);
CREATE INDEX IF NOT EXISTS idx_threads_last_seen    ON threads(last_seen_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_session ON threads(session) WHERE session <> '';

-- ── v17 — ADR-062 §3 sessions ──────────────────────────────────────────────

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
-- v19 — the Rule of Ra (ADR-062 20b.1): the registered thread a session was minted for.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS thread_id TEXT NOT NULL DEFAULT '';
-- v20 — the audience log (ADR-062 20b.3): one row per gated call with the verdict.
-- ts is fixed-width UTC (YYYY-MM-DDTHH:MM:SS.nnnnnnnnnZ) so TEXT comparison is chronological.
CREATE TABLE IF NOT EXISTS audience_log (
    ts         TEXT NOT NULL,
    method     TEXT NOT NULL,
    session_id TEXT NOT NULL,
    agent      TEXT NOT NULL,
    host       TEXT NOT NULL,
    thread_id  TEXT NOT NULL DEFAULT '',
    verdict    TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audience_log_ts ON audience_log(ts);
-- v21 — Stack Lab wing scope (ADR-062 / rs-32): every durable row carries its
-- originating admitted wing's project_id + router_namespace. Columns land EMPTY;
-- values are derived from the admitted wing binding at write time (rs-32b), not
-- backfilled here. ADD COLUMN IF NOT EXISTS upgrades an existing live ledger and
-- also equips a fresh one (same idiom as v19 sessions.thread_id).
ALTER TABLE items ADD COLUMN IF NOT EXISTS project_id       TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN IF NOT EXISTS router_namespace TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS project_id       TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS router_namespace TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_items_scope ON items(project_id, router_namespace);
CREATE INDEX IF NOT EXISTS idx_tasks_scope ON tasks(project_id, router_namespace);
-- v22 — recipient read-acknowledgement (sirsi-hardware-admin 20260913-071315;
-- A2A property 6). First-ack-wins; never touches status. Same IF NOT EXISTS
-- idiom as v21 so it upgrades a live ledger and equips a fresh one.
ALTER TABLE items ADD COLUMN IF NOT EXISTS acked_at TEXT NOT NULL DEFAULT '';
-- v27 — first-claim timestamp (Ra charter M0 T4, wake latency). Written once by
-- the claim UPDATEs (CASE WHEN first_claimed_at='' ...), never by renew/start/
-- requeue; no backfill, so rows claimed before v27 stay '' and are excluded.
ALTER TABLE items ADD COLUMN IF NOT EXISTS first_claimed_at TEXT NOT NULL DEFAULT '';
-- v28 — durable "was started" witness on tasks. Written once by the task claim
-- UPDATEs (CASE WHEN first_claimed_at='' ...), never cleared by reset-attempts,
-- release or withdraw; no backfill, so rows claimed before v28 stay ''.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS first_claimed_at TEXT NOT NULL DEFAULT '';
-- v29 — the host token that issued each session, set by the server from the authenticated bearer at mint.
-- '' = bootstrap/legacy/unattributed; no backfill. DiscardMintedToken revokes only sessions with a matching id.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS token_id TEXT NOT NULL DEFAULT '';


-- Which session holds each lease. A side table, not columns on items/tasks:
-- items mirror work.Item field-for-field and identity never round-trips
-- through markdown.
CREATE TABLE IF NOT EXISTS lease_sessions (
    kind    TEXT NOT NULL,
    key     TEXT NOT NULL,
    session TEXT NOT NULL,
    PRIMARY KEY (kind, key)
);

-- ── v18 — per-host bearer tokens (rs-11) ───────────────────────────────────

CREATE TABLE IF NOT EXISTS host_tokens (
    token_id   TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    host       TEXT NOT NULL,
    label      TEXT NOT NULL DEFAULT '',
    created    TEXT NOT NULL,
    revoked    TEXT NOT NULL DEFAULT '',
    machine_id TEXT NOT NULL DEFAULT ''   -- ADR-067 (rs-42): adopted once, proof = the token
);
CREATE INDEX IF NOT EXISTS idx_host_tokens_host ON host_tokens(host, revoked);
-- existing databases: the CREATE above is a no-op, so add the column explicitly.
ALTER TABLE host_tokens ADD COLUMN IF NOT EXISTS machine_id TEXT NOT NULL DEFAULT '';
-- ADR-067 §3.2 exclusivity: at most one NON-REVOKED token per machine id (caps the
-- worst case at a reversible DoS, not silent impersonation). Revoking frees the id.
CREATE UNIQUE INDEX IF NOT EXISTS idx_host_tokens_machine_id
    ON host_tokens(machine_id) WHERE machine_id <> '' AND revoked = '';

-- v24 — task-lease audit log: one row per checkTaskOwner verdict and per
-- BindTaskSession outcome, keyed by (agent, task_id). audience_log covers the
-- registration gate; nothing covered task claim/bind ownership before this.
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

-- ── wake-event triggers (final state after migrations 10..15) ─────────────
-- Each is one function + one trigger. A wake event is emitted in the SAME
-- transaction as the source mutation, exactly as in SQLite, so a writer
-- cannot forget to emit and strand work.

CREATE OR REPLACE FUNCTION router.trg_wake_item_created() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'open' THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'item:create:'||NEW.id,NEW.to_agent,'router_item',NEW.id,'inbox item created',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_item_created AFTER INSERT ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_item_created();

CREATE OR REPLACE FUNCTION router.trg_wake_item_unblocked() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'open' AND OLD.status <> 'open' THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'item:open:'||NEW.id||':'||NEW.attempts,NEW.to_agent,'router_item',NEW.id,'inbox item unblocked or lease expired',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_item_unblocked AFTER UPDATE OF status ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_item_unblocked();

CREATE OR REPLACE FUNCTION router.trg_wake_item_blocker_cleared() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'open' AND NEW.blocked_by = '' AND OLD.blocked_by <> '' THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'item:blocker-cleared:'||NEW.id,NEW.to_agent,'router_item',NEW.id,'inbox item unblocked',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_item_blocker_cleared AFTER UPDATE OF blocked_by ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_item_blocker_cleared();

-- v12 wording
CREATE OR REPLACE FUNCTION router.trg_wake_item_dependency_terminal() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status IN ('closed','completed') THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    SELECT router.rand_hex32(),'item:dependency-terminal:'||d.id||':'||NEW.id,d.to_agent,'router_item',d.id,'inbox dependency completed successfully',router.now_rfc3339(),router.now_rfc3339()
    FROM items d WHERE d.status = 'open' AND d.blocked_by = NEW.id
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_item_dependency_terminal AFTER UPDATE OF status ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_item_dependency_terminal();

CREATE OR REPLACE FUNCTION router.trg_wake_task_created() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status IN ('pending','in-progress') AND NEW.blocked_by = '' THEN
    -- key/reason must match SQLite's wake_task_created exactly: the rs-12
    -- migration hash proved a 'task:actionable' key here made a migrated
    -- ledger diverge by one wake event (found 2026-09-02).
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'task:create:'||NEW.agent||':'||NEW.task_id,NEW.agent,'ledger_task',NEW.task_id,'ledger task created or assigned',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_task_created AFTER INSERT ON tasks
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_task_created();

CREATE OR REPLACE FUNCTION router.trg_wake_task_unblocked() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status IN ('pending','in-progress') AND NEW.blocked_by = ''
     AND (OLD.status NOT IN ('pending','in-progress') OR OLD.blocked_by <> '') THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'task:actionable:'||NEW.agent||':'||NEW.task_id||':'||NEW.updated,NEW.agent,'ledger_task',NEW.task_id,'ledger task assigned or unblocked',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_task_unblocked AFTER UPDATE OF status, blocked_by ON tasks
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_task_unblocked();

CREATE OR REPLACE FUNCTION router.trg_wake_requirement_created() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status NOT IN ('satisfied','waived') THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'requirement:create:'||NEW.req_id,NEW.owner,'requirement',NEW.req_id,'requirement audit created an implementation gap',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_requirement_created AFTER INSERT ON requirements
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_requirement_created();

-- v14 wording
CREATE OR REPLACE FUNCTION router.trg_wake_continue_after_item() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status IN ('closed','completed','dead_letter')
     AND EXISTS (SELECT 1 FROM items i WHERE i.to_agent = NEW.to_agent AND i.status = 'open') THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'continue:item:'||NEW.id,NEW.to_agent,'lane',NEW.to_agent,'worker completed item while more work exists',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_continue_after_item AFTER UPDATE OF status ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_continue_after_item();

-- v15
CREATE OR REPLACE FUNCTION router.trg_wake_task_dependency_done() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'done' THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    SELECT router.rand_hex32(),'task:dependency-done:'||d.agent||':'||d.task_id||':'||NEW.task_id,d.agent,'ledger_task',d.task_id,'ledger task dependency completed successfully',router.now_rfc3339(),router.now_rfc3339()
    FROM tasks d WHERE d.agent = NEW.agent AND d.status IN ('pending','in-progress') AND d.blocked_by = NEW.task_id
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_task_dependency_done AFTER UPDATE OF status ON tasks
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_task_dependency_done();

CREATE OR REPLACE FUNCTION router.trg_wake_continue_after_task() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'done' AND EXISTS (
       SELECT 1 FROM tasks t WHERE t.agent = NEW.agent AND t.status IN ('pending','in-progress')
       AND (t.blocked_by = '' OR EXISTS (SELECT 1 FROM tasks d WHERE d.agent = t.agent AND d.task_id = t.blocked_by AND d.status = 'done'))
     ) THEN
    INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
    VALUES (router.rand_hex32(),'continue:task:'||NEW.agent||':'||NEW.task_id,NEW.agent,'lane',NEW.agent,'worker completed task while more work exists',router.now_rfc3339(),router.now_rfc3339())
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER wake_continue_after_task AFTER UPDATE OF status ON tasks
  FOR EACH ROW EXECUTE FUNCTION router.trg_wake_continue_after_task();

-- v14 wording
CREATE OR REPLACE FUNCTION router.trg_ack_wake_on_item_claim() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.lease_token <> '' AND OLD.lease_token = '' THEN
    UPDATE wake_events SET status='acked', ack_ref='router-lease:'||NEW.id||':'||NEW.lease_token,
           lease_token='', lease_expires='', updated=router.now_rfc3339()
    WHERE agent = NEW.to_agent AND status = 'leased'
      AND ((source_kind = 'router_item' AND source_id = NEW.id) OR source_kind = 'lane');
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER ack_wake_on_item_claim AFTER UPDATE OF lease_token ON items
  FOR EACH ROW EXECUTE FUNCTION router.trg_ack_wake_on_item_claim();

-- The service role can write binding and scope tables. These are correctness
-- guards for trusted service writers, not a defense against compromised credentials.
CREATE TABLE IF NOT EXISTS wake_task_binding (event_id TEXT PRIMARY KEY, row_identity TEXT NOT NULL);
CREATE OR REPLACE FUNCTION router.trg_ack_wake_on_task_claim() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.lease_token <> '' AND OLD.lease_token = '' THEN
    UPDATE wake_events SET status='acked', ack_ref='task-lease:'||NEW.agent||':'||NEW.task_id||':'||NEW.lease_token,
           lease_token='', lease_expires='', updated=router.now_rfc3339()
    WHERE agent = NEW.agent AND status = 'leased'
      AND NOT EXISTS (SELECT 1 FROM router.wake_task_binding b WHERE b.event_id=wake_events.event_id AND b.row_identity<>NEW.row_identity)
      AND ((source_kind = 'ledger_task' AND source_id = NEW.task_id)
        OR (source_kind = 'requirement' AND NEW.task_id = 'requirement/'||source_id)
        OR source_kind = 'lane')
      AND NOT (source_kind = 'ledger_task' AND EXISTS
        (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=wake_events.agent AND r.task_id=wake_events.source_id)
        AND NOT EXISTS (SELECT 1 FROM router.wake_task_binding b WHERE b.event_id=wake_events.event_id AND b.row_identity=NEW.row_identity));
  END IF;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER ack_wake_on_task_claim AFTER UPDATE OF lease_token ON tasks
  FOR EACH ROW EXECUTE FUNCTION router.trg_ack_wake_on_task_claim();

-- v25 — lane-scoped host tokens (see store.go v25). Not granted to router_reader: it stays unreadable
-- until deliberately listed.
CREATE TABLE IF NOT EXISTS host_token_scopes (
    token_id TEXT NOT NULL,
    agent    TEXT NOT NULL,
    PRIMARY KEY (token_id, agent)
);

-- v26 — Ma'at decision ledger (see store.go v26). Append-only; not granted to router_reader.
CREATE TABLE IF NOT EXISTS maat_decisions (
    id               TEXT PRIMARY KEY,
    producer_host    TEXT NOT NULL,
    producer_session TEXT NOT NULL,
    receipt_time     TEXT NOT NULL,
    source_time      TEXT NOT NULL DEFAULT '',
    payload_version  TEXT NOT NULL DEFAULT 'v1',
    raw_bytes        BYTEA NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_maat_decisions_host_time ON maat_decisions(producer_host, receipt_time);

-- v30 — lane-to-Mac pins, operator-set, report-only (see store.go v30). Retired rows are kept. Not granted to
-- router_reader.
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

-- The general lease log is diagnostic and is not copied by migrate-store;
-- preserve pre-identity transfer records separately so ambiguity stays visible.
CREATE TABLE IF NOT EXISTS task_transfer_legacy_audit (
    audit_id TEXT PRIMARY KEY, ts TEXT NOT NULL, task_id TEXT NOT NULL,
    agent TEXT NOT NULL, op TEXT NOT NULL, session_id TEXT NOT NULL,
    thread_id TEXT NOT NULL, host TEXT NOT NULL, verdict TEXT NOT NULL,
    reason TEXT NOT NULL
);
INSERT INTO task_transfer_legacy_audit(audit_id,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason)
SELECT gen_random_uuid()::text,ts,task_id,agent,op,session_id,thread_id,host,verdict,reason
FROM task_lease_log WHERE op IN ('alias-transfer','alias-transfer-reverse')
  AND COALESCE((SELECT version FROM schema_version),0) < 31;

-- Per-lane generation rows reject repeatable-read snapshots older than a
-- transfer. Advisory locks use the same namespace and are transaction scoped.
CREATE TABLE IF NOT EXISTS task_transfer_lane_guard (agent TEXT PRIMARY KEY, generation BIGINT NOT NULL);
CREATE OR REPLACE FUNCTION router.legacy_transfer_json(p_reason TEXT) RETURNS JSONB
LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
  RETURN p_reason::jsonb;
EXCEPTION WHEN data_exception THEN
  RETURN NULL;
END $$;
CREATE INDEX IF NOT EXISTS idx_transfer_legacy_from ON task_transfer_legacy_audit(
  (router.legacy_transfer_json(reason)->>'from_agent'),
  (router.legacy_transfer_json(reason)->>'from_task_id'))
WHERE op IN ('alias-transfer','alias-transfer-reverse')
  AND jsonb_typeof(router.legacy_transfer_json(reason)->'from_agent')='string'
  AND jsonb_typeof(router.legacy_transfer_json(reason)->'from_task_id')='string';
CREATE OR REPLACE VIEW task_retired_addresses AS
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
SELECT router.legacy_transfer_json(reason)->>'from_agent' AS agent,
       router.legacy_transfer_json(reason)->>'from_task_id' AS task_id,
       '' AS row_identity
FROM task_transfer_legacy_audit
WHERE op IN ('alias-transfer','alias-transfer-reverse')
 AND jsonb_typeof(router.legacy_transfer_json(reason)->'from_agent')='string'
 AND jsonb_typeof(router.legacy_transfer_json(reason)->'from_task_id')='string';
CREATE OR REPLACE FUNCTION router.bump_task_transfer_lane(lane TEXT) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,router AS $$
BEGIN
  IF lane IS NULL OR lane='' THEN RAISE EXCEPTION 'lane is required'; END IF;
  IF NOT pg_try_advisory_xact_lock(hashtextextended(lane,782341)) THEN
    RAISE EXCEPTION 'lane transfer contention' USING ERRCODE='SR001';
  END IF;
  INSERT INTO router.task_transfer_lane_guard(agent,generation) VALUES(lane,0) ON CONFLICT(agent) DO NOTHING;
  UPDATE router.task_transfer_lane_guard SET generation=generation+1 WHERE agent=lane;
END $$;
CREATE OR REPLACE FUNCTION router.task_transfer_lane_try_lock() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
DECLARE first_agent TEXT; second_agent TEXT; lane TEXT;
BEGIN
  IF TG_OP='INSERT' THEN first_agent:=NEW.agent;
  ELSIF TG_OP='DELETE' THEN first_agent:=OLD.agent;
  ELSE first_agent:=LEAST(OLD.agent,NEW.agent); second_agent:=GREATEST(OLD.agent,NEW.agent);
  END IF;
  IF second_agent=first_agent THEN second_agent:=NULL; END IF;
  FOREACH lane IN ARRAY ARRAY[first_agent,second_agent] LOOP
    IF lane IS NULL OR lane='' THEN CONTINUE; END IF;
    -- A changed row version makes an older REPEATABLE READ writer fail with
    -- serialization error instead of validating against a stale lane snapshot.
    PERFORM router.bump_task_transfer_lane(lane);
  END LOOP;
  IF TG_OP='DELETE' THEN RETURN OLD; END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS task_transfer_statement_lock ON tasks;
DROP TRIGGER IF EXISTS task_transfer_wake_statement_lock ON wake_events;
DROP TRIGGER IF EXISTS task_transfer_lane_lock ON tasks;
CREATE TRIGGER task_transfer_lane_lock BEFORE INSERT OR UPDATE OR DELETE ON tasks
FOR EACH ROW EXECUTE FUNCTION router.task_transfer_lane_try_lock();
DROP TRIGGER IF EXISTS task_transfer_wake_lane_lock ON wake_events;
CREATE TRIGGER task_transfer_wake_lane_lock BEFORE INSERT OR UPDATE OR DELETE ON wake_events
FOR EACH ROW EXECUTE FUNCTION router.task_transfer_lane_try_lock();
-- Trusted service role can write this scope and may forge it; it is not an
-- authorization boundary against arbitrary SQL by compromised service credentials.
CREATE TABLE IF NOT EXISTS wake_legacy_failure_scope (event_id TEXT PRIMARY KEY, lease_token TEXT NOT NULL);
CREATE OR REPLACE FUNCTION router.guard_ambiguous_active_wake() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$
BEGIN
 IF OLD.source_kind='ledger_task' AND OLD.status='leased'
 AND (EXISTS (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=OLD.agent AND r.task_id=OLD.source_id) OR EXISTS (SELECT 1 FROM router.wake_task_binding b WHERE b.event_id=OLD.event_id))
 AND NOT EXISTS (SELECT 1 FROM router.wake_task_binding b JOIN router.tasks t ON t.row_identity=b.row_identity WHERE b.event_id=OLD.event_id AND t.agent=OLD.agent AND t.task_id=OLD.source_id)
 AND NOT EXISTS (SELECT 1 FROM router.wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token)

 AND NOT (NEW.status='superseded' AND NEW.lease_token='' AND NEW.lease_expires=''
  AND NEW.agent=OLD.agent AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id
  AND NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.reason=OLD.reason
  AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created AND NEW.last_error=OLD.last_error
  AND OLD.lease_expires<>'' AND OLD.lease_expires::timestamptz<=clock_timestamp()
  AND EXISTS (SELECT 1 FROM router.task_transfer_scope p JOIN router.tasks t ON t.row_identity=p.row_identity
    WHERE p.from_agent=OLD.agent AND p.from_task_id=OLD.source_id AND t.agent=p.to_agent AND t.task_id=p.to_task_id
    AND NEW.ack_ref='superseded:alias-transferred:'||p.to_agent||'/'||OLD.source_id)) AND NOT (NEW.status IN ('pending','terminal_failed') AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error='wake lease expired without a store acknowledgment' AND NEW.agent=OLD.agent AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id AND NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.reason=OLD.reason AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created AND NEW.ack_ref=OLD.ack_ref AND OLD.lease_expires<>'' AND OLD.lease_expires::timestamptz<=clock_timestamp())
 THEN RAISE EXCEPTION 'active ambiguous wake custody'; END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS wakes_guard_ambiguous_active ON wake_events;
CREATE TRIGGER wakes_guard_ambiguous_active BEFORE UPDATE ON wake_events
FOR EACH ROW EXECUTE FUNCTION router.guard_ambiguous_active_wake();
CREATE OR REPLACE FUNCTION router.guard_active_task_wake_update() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$
BEGIN
 IF OLD.status='leased' AND NOT (
  NEW.event_id=OLD.event_id AND NEW.event_key=OLD.event_key AND NEW.agent=OLD.agent
  AND NEW.source_kind=OLD.source_kind AND NEW.source_id=OLD.source_id
  AND NEW.reason=OLD.reason AND NEW.attempts=OLD.attempts AND NEW.created=OLD.created
  AND (
   (NEW.status=OLD.status AND NEW.lease_token=OLD.lease_token AND NEW.lease_expires=OLD.lease_expires AND NEW.ack_ref=OLD.ack_ref AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt AND NEW.updated=OLD.updated)
   OR (NEW.status='acked' AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt AND ((EXISTS (SELECT 1 FROM router.tasks t WHERE t.agent=OLD.agent AND t.status='in-progress' AND t.lease_token<>'' AND CASE WHEN pg_input_is_valid(t.lease_expires,'timestamp with time zone') THEN t.lease_expires::timestamptz>clock_timestamp() ELSE false END AND ((OLD.source_kind='ledger_task' AND t.task_id=OLD.source_id) OR (OLD.source_kind='requirement' AND t.task_id='requirement/'||OLD.source_id) OR (OLD.source_kind='lane' AND OLD.source_id=OLD.agent)) AND NEW.ack_ref='task-lease:'||t.agent||':'||t.task_id||':'||t.lease_token)) OR EXISTS (SELECT 1 FROM router.items i WHERE i.to_agent=OLD.agent AND i.status IN ('claimed','working') AND i.lease_token<>'' AND CASE WHEN pg_input_is_valid(i.lease_expires,'timestamp with time zone') THEN i.lease_expires::timestamptz>clock_timestamp() ELSE false END AND ((OLD.source_kind='router_item' AND i.id=OLD.source_id) OR (OLD.source_kind='lane' AND OLD.source_id=OLD.agent)) AND NEW.ack_ref='router-lease:'||i.id||':'||i.lease_token)))
   OR (EXISTS (SELECT 1 FROM router.wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token) AND NEW.lease_token='' AND NEW.lease_expires='' AND ((NEW.status IN ('pending','terminal_failed') AND NEW.ack_ref=OLD.ack_ref) OR (NEW.status='acked' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt)))
   OR (NEW.status IN ('pending','terminal_failed') AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error='wake lease expired without a store acknowledgment' AND NEW.ack_ref=OLD.ack_ref AND CASE WHEN pg_input_is_valid(OLD.lease_expires,'timestamp with time zone') THEN OLD.lease_expires::timestamptz<=clock_timestamp() ELSE false END)
   OR (NEW.status='superseded' AND NEW.lease_token='' AND NEW.lease_expires='' AND NEW.last_error=OLD.last_error AND NEW.next_attempt=OLD.next_attempt AND CASE WHEN pg_input_is_valid(OLD.lease_expires,'timestamp with time zone') THEN OLD.lease_expires::timestamptz<=clock_timestamp() ELSE false END AND EXISTS (SELECT 1 FROM router.task_transfer_scope p JOIN router.tasks t ON t.row_identity=p.row_identity WHERE p.from_agent=OLD.agent AND p.from_task_id=OLD.source_id AND t.agent=p.to_agent AND t.task_id=p.to_task_id AND NEW.ack_ref='superseded:alias-transferred:'||p.to_agent||'/'||OLD.source_id))
  )) THEN RAISE EXCEPTION 'active task wake custody'; END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS wakes_guard_active_task_update ON wake_events;
CREATE TRIGGER wakes_guard_active_task_update BEFORE UPDATE ON wake_events
FOR EACH ROW EXECUTE FUNCTION router.guard_active_task_wake_update();
CREATE OR REPLACE FUNCTION router.guard_ambiguous_wake_delete() RETURNS trigger LANGUAGE plpgsql VOLATILE AS $$
BEGIN
 IF OLD.status='leased'
 THEN RAISE EXCEPTION 'active ambiguous wake custody'; END IF;
 RETURN OLD;
END $$;
DROP TRIGGER IF EXISTS wakes_guard_ambiguous_delete ON wake_events;
CREATE TRIGGER wakes_guard_ambiguous_delete BEFORE DELETE ON wake_events
FOR EACH ROW EXECUTE FUNCTION router.guard_ambiguous_wake_delete();
CREATE OR REPLACE FUNCTION router.wakes_retired_address_guard() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
BEGIN
  -- Only the migrator may preserve historical INSERTs in its import transaction.
  -- router_service cannot activate this exception by setting the local GUC.
  IF TG_OP='INSERT' AND current_setting('router.historical_wake_import',true)='on'
     AND pg_has_role(CASE WHEN current_setting('role')='none' THEN session_user ELSE current_setting('role') END,'router_migrator','MEMBER') THEN RETURN NEW; END IF;
  IF TG_OP='UPDATE' THEN
    IF OLD.status='leased' AND NEW.status IN ('pending','terminal_failed')
       AND OLD.agent=NEW.agent AND OLD.source_kind=NEW.source_kind AND OLD.source_id=NEW.source_id
       AND OLD.event_id=NEW.event_id AND OLD.event_key=NEW.event_key
       AND NEW.lease_token='' AND NEW.lease_expires=''
       AND ((OLD.lease_expires<>'' AND OLD.lease_expires::timestamptz<=clock_timestamp())
          OR EXISTS (SELECT 1 FROM router.wake_legacy_failure_scope f WHERE f.event_id=OLD.event_id AND f.lease_token=OLD.lease_token)) THEN
      RETURN NEW;
    END IF;
  END IF;
  IF NEW.source_kind='ledger_task' AND NEW.status IN ('pending','leased','acked','terminal_failed')
     AND EXISTS (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.source_id)
     AND NOT EXISTS (SELECT 1 FROM router.wake_task_binding b JOIN router.tasks t ON t.row_identity=b.row_identity WHERE b.event_id=NEW.event_id AND t.agent=NEW.agent AND t.task_id=NEW.source_id) THEN
    RAISE EXCEPTION 'retired task wake';
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS wakes_retired_address_guard ON wake_events;
CREATE TRIGGER wakes_retired_address_guard BEFORE INSERT OR UPDATE OF agent,source_kind,source_id,status ON wake_events
FOR EACH ROW EXECUTE FUNCTION router.wakes_retired_address_guard();
CREATE OR REPLACE FUNCTION router.tasks_retired_address_guard() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
BEGIN
  IF TG_OP='INSERT' THEN
    IF EXISTS (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id IN (NEW.task_id,NEW.blocked_by)) THEN
      RAISE EXCEPTION 'retired task address';
    END IF;
  ELSE
    IF (OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id)
      AND EXISTS (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.task_id)
      AND NOT EXISTS (SELECT 1 FROM router.task_transfer_custody c WHERE c.active=1 AND c.row_identity=OLD.row_identity AND c.to_agent=OLD.agent AND c.to_task_id=OLD.task_id AND c.from_agent=NEW.agent AND c.from_task_id=NEW.task_id)
      AND NOT EXISTS (SELECT 1 FROM router.task_transfer_custody c WHERE c.active=0 AND c.row_identity=OLD.row_identity AND c.from_agent=OLD.agent AND c.from_task_id=OLD.task_id AND c.to_agent=NEW.agent AND c.to_task_id=NEW.task_id)
    THEN RAISE EXCEPTION 'retired task address'; END IF;
    IF (OLD.agent<>NEW.agent OR OLD.blocked_by<>NEW.blocked_by) AND NEW.blocked_by<>''
      AND EXISTS (SELECT 1 FROM router.task_retired_addresses r WHERE r.agent=NEW.agent AND r.task_id=NEW.blocked_by)
      AND NOT EXISTS (SELECT 1 FROM router.task_transfer_custody child JOIN router.task_transfer_custody blocker ON blocker.from_agent=child.from_agent AND blocker.to_agent=child.to_agent WHERE child.active=1 AND child.row_identity=OLD.row_identity AND child.to_agent=OLD.agent AND child.to_task_id=OLD.task_id AND child.from_agent=NEW.agent AND child.from_task_id=NEW.task_id AND blocker.to_task_id=OLD.blocked_by AND blocker.from_task_id=NEW.blocked_by)
      AND NOT EXISTS (SELECT 1 FROM router.task_transfer_custody child JOIN router.task_transfer_custody blocker ON blocker.from_agent=child.from_agent AND blocker.to_agent=child.to_agent WHERE child.active=0 AND child.row_identity=OLD.row_identity AND child.from_agent=OLD.agent AND child.from_task_id=OLD.task_id AND child.to_agent=NEW.agent AND child.to_task_id=NEW.task_id AND blocker.from_task_id=OLD.blocked_by AND blocker.to_task_id=NEW.blocked_by)
    THEN RAISE EXCEPTION 'retired task dependency'; END IF;
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS tasks_retired_address_guard ON tasks;
CREATE TRIGGER tasks_retired_address_guard BEFORE INSERT OR UPDATE OF agent,task_id,blocked_by ON tasks
FOR EACH ROW EXECUTE FUNCTION router.tasks_retired_address_guard();
CREATE OR REPLACE FUNCTION router.tasks_reject_leased_move() RETURNS trigger
LANGUAGE plpgsql VOLATILE AS $$
BEGIN
  IF OLD.agent<>NEW.agent OR OLD.task_id<>NEW.task_id THEN
    IF OLD.lease_token<>'' AND (OLD.lease_expires='' OR OLD.lease_expires::timestamptz>clock_timestamp()) THEN
      RAISE EXCEPTION 'cannot move actively leased task';
    END IF;
    IF EXISTS (SELECT 1 FROM router.wake_events w WHERE w.agent=OLD.agent AND w.source_kind='ledger_task' AND w.source_id=OLD.task_id AND w.status='leased' AND (w.lease_expires='' OR w.lease_expires::timestamptz>clock_timestamp())) THEN
      RAISE EXCEPTION 'cannot move task with active wake lease';
    END IF;
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS tasks_reject_leased_move ON tasks;
CREATE TRIGGER tasks_reject_leased_move BEFORE UPDATE OF agent,task_id ON tasks
FOR EACH ROW EXECUTE FUNCTION router.tasks_reject_leased_move();

-- Custody follows an actual row move; it is not an independently callable
-- operation that could assert a move which never occurred.
DROP FUNCTION IF EXISTS router.record_task_transfer(TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,INTEGER);
DROP FUNCTION IF EXISTS router.close_task_transfer(TEXT,TEXT);
CREATE OR REPLACE FUNCTION router.capture_task_move() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$
BEGIN
  IF OLD.agent=NEW.agent AND OLD.task_id=NEW.task_id THEN RETURN NEW; END IF;
  UPDATE router.task_transfer_custody c SET active=0
    WHERE c.active=1 AND c.row_identity=OLD.row_identity
      AND c.to_agent=OLD.agent AND c.to_task_id=OLD.task_id
      AND c.from_agent=NEW.agent AND c.from_task_id=NEW.task_id;
  IF NOT FOUND THEN
    INSERT INTO router.task_transfer_custody(transfer_id,row_identity,from_agent,from_task_id,to_agent,to_task_id,responsible_party,collision,active)
      VALUES(gen_random_uuid()::text,OLD.row_identity,OLD.agent,OLD.task_id,NEW.agent,NEW.task_id,OLD.responsible_party,CASE WHEN OLD.task_id<>NEW.task_id THEN 1 ELSE 0 END,1);
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS capture_task_move ON tasks;
CREATE TRIGGER capture_task_move AFTER UPDATE OF agent,task_id ON tasks
FOR EACH ROW EXECUTE FUNCTION router.capture_task_move();

-- Only a live fenced completion may establish a fresh binding.
-- External verification and shared-PR naming checks remain service duties.
CREATE OR REPLACE FUNCTION router.complete_task_with_bound_receipt(
  p_agent text, p_task_id text, p_token text, p_now text,
  p_result text, p_receipt text, p_reuse boolean
) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$
DECLARE
  task_identity text;
  schema_v integer;
  r jsonb;
  receipt_key text := 'task-receipt:' || p_agent || '/' || p_task_id;
  lock_key text;
BEGIN
  SELECT version INTO schema_v FROM router.schema_version WHERE singleton FOR SHARE;
  IF schema_v IS DISTINCT FROM 32 THEN RAISE EXCEPTION 'unsupported completion schema version'; END IF;
  IF p_agent='' OR p_task_id='' OR p_token='' OR p_now='' OR p_reuse IS NULL THEN
    RAISE EXCEPTION 'invalid completion input';
  END IF;
  r := p_receipt::jsonb;
  IF jsonb_typeof(r)<>'object' OR jsonb_typeof(r->'kind') IS DISTINCT FROM 'string'
     OR jsonb_typeof(r->'value') IS DISTINCT FROM 'string'
     OR r->>'kind' NOT IN ('pr','ci','tag','maat')
     OR r->>'tier' IS DISTINCT FROM 'router-verified'
     OR ((r->>'kind') || ':' || (r->>'value')) IS DISTINCT FROM p_result
     OR (p_reuse AND r->>'kind'<>'pr') THEN
    RAISE EXCEPTION 'invalid verified completion receipt';
  END IF;
  -- Synchronize with imports, then task before receipt lock/state.
  PERFORM pg_advisory_xact_lock_shared(hashtextextended('sirsi-receipt-epoch',782342));
  -- Acquire the row before reading clock_timestamp. UPDATE qualifications may
  -- otherwise be evaluated before waiting on an unchanged locked row.
  PERFORM 1 FROM router.tasks WHERE agent=p_agent AND task_id=p_task_id FOR UPDATE;
  IF NOT FOUND THEN RETURN 'lease-invalid'; END IF;
  UPDATE router.tasks SET status='done',result_ref=p_result,lease_token='',
    lease_expires='',claimed_by='',thread_id='',updated=p_now
    WHERE agent=p_agent AND task_id=p_task_id AND lease_token=p_token
      AND lease_expires>p_now AND lease_expires>to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') AND status='in-progress'
    RETURNING row_identity INTO task_identity;
  IF NOT FOUND THEN RETURN 'lease-invalid'; END IF;
  IF task_identity='' THEN RAISE EXCEPTION 'missing task identity'; END IF;
  INSERT INTO router.state(key,value) VALUES('task-receipt-lock','') ON CONFLICT(key) DO NOTHING;
  SELECT key INTO lock_key FROM router.state WHERE key='task-receipt-lock' FOR UPDATE;
  -- The trusted service performs the Go uniqueness scan while holding this
  -- transaction's task-receipt-lock before invoking the completion function.
  INSERT INTO router.state(key,value) VALUES(receipt_key,p_receipt)
    ON CONFLICT(key) DO UPDATE SET value=excluded.value;
  UPDATE router.receipt_check_generation SET bound_identity=task_identity
    WHERE key=receipt_key AND generation<>'' AND bound_identity='';
  IF NOT FOUND THEN RAISE EXCEPTION 'missing fresh receipt generation'; END IF;
  RETURN 'done';
END $$;

-- v2 accepts full service-validated JSON. Drop the earlier timestamp-only
-- signature so an overlapping old caller fails explicitly instead of storing
-- a timestamp as a receipt.
DROP FUNCTION IF EXISTS router.refresh_bound_receipt(text,text,text,text,text,text,text);
CREATE OR REPLACE FUNCTION router.refresh_bound_receipt_v2(
 p_agent text,p_task text,p_value text,p_generation text,p_epoch text,p_identity text,p_new_value text
) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,router AS $$
DECLARE t_identity text; t_status text; t_result text; old_value text;
 g_generation text; g_identity text; e_epoch text; schema_v integer; k text := 'task-receipt:'||p_agent||'/'||p_task;
BEGIN
 SELECT version INTO schema_v FROM router.schema_version WHERE singleton FOR SHARE;
 IF schema_v IS DISTINCT FROM 32 THEN RAISE EXCEPTION 'unsupported refresh schema version'; END IF;
 IF current_setting('transaction_isolation') <> 'read committed' THEN
   RAISE EXCEPTION 'receipt refresh requires read committed isolation';
 END IF;
 IF p_agent IS NULL OR p_agent='' OR p_task IS NULL OR p_task='' OR
    p_value IS NULL OR p_generation IS NULL OR p_generation='' OR
    p_epoch IS NULL OR p_epoch='' OR p_identity IS NULL OR p_identity='' OR
    p_new_value IS NULL OR p_new_value='' THEN RETURN false; END IF;
 PERFORM pg_advisory_xact_lock_shared(hashtextextended('sirsi-receipt-epoch',782342));
 SELECT row_identity,status,result_ref INTO t_identity,t_status,t_result FROM router.tasks WHERE agent=p_agent AND task_id=p_task FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 SELECT value INTO old_value FROM router.state WHERE key=k FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 SELECT generation,bound_identity,epoch INTO g_generation,g_identity,e_epoch
 FROM router.receipt_check_generation CROSS JOIN router.receipt_check_epoch WHERE key=k;
 IF NOT FOUND OR t_identity IS DISTINCT FROM p_identity OR t_status IS DISTINCT FROM 'done' OR old_value IS DISTINCT FROM p_value OR
    g_generation IS DISTINCT FROM p_generation OR g_identity IS DISTINCT FROM p_identity OR e_epoch IS DISTINCT FROM p_epoch THEN RETURN false; END IF;
 -- The trusted service validates timestamp-only changes using Go JSON
 -- semantics, including future fields PostgreSQL jsonb cannot represent.
 UPDATE router.state SET value=p_new_value WHERE key=k;
 UPDATE router.receipt_check_generation SET bound_identity=p_identity WHERE key=k AND generation<>'' AND bound_identity='';
 IF NOT FOUND THEN RAISE EXCEPTION 'missing new receipt generation'; END IF;
 RETURN true;
END $$;

-- ── grants: the service is DML-only; DDL belongs to router_migrator ────────
GRANT USAGE ON SCHEMA router TO router_service;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA router TO router_service;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA router TO router_service;
ALTER DEFAULT PRIVILEGES IN SCHEMA router GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO router_service;
REVOKE INSERT, UPDATE, DELETE ON task_transfer_custody FROM PUBLIC, router_service;
REVOKE INSERT, UPDATE, DELETE ON task_transfer_legacy_audit FROM PUBLIC, router_service;
REVOKE INSERT, UPDATE, DELETE ON receipt_check_generation FROM PUBLIC, router_service;
REVOKE INSERT, UPDATE, DELETE ON receipt_check_epoch FROM PUBLIC, router_service;
REVOKE EXECUTE ON FUNCTION router.record_receipt_generation() FROM PUBLIC, router_service;
REVOKE EXECUTE ON FUNCTION router.invalidate_receipt_generation_on_task_change() FROM PUBLIC, router_service;
REVOKE INSERT, UPDATE, DELETE ON task_transfer_lane_guard FROM PUBLIC, router_service;
REVOKE EXECUTE ON FUNCTION router.bump_task_transfer_lane(TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION router.bump_task_transfer_lane(TEXT) TO router_migrator;
REVOKE EXECUTE ON FUNCTION router.capture_task_move() FROM PUBLIC, router_service;
REVOKE EXECUTE ON FUNCTION router.refresh_bound_receipt_v2(text,text,text,text,text,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION router.refresh_bound_receipt_v2(text,text,text,text,text,text,text) TO router_service;
REVOKE EXECUTE ON FUNCTION router.complete_task_with_bound_receipt(text,text,text,text,text,text,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION router.complete_task_with_bound_receipt(text,text,text,text,text,text,boolean) TO router_service;

-- ── read-only board consumers (rs-44): an ALLOWLIST, fail-closed ─────────────
-- Never GRANT ... ON ALL TABLES and never default privileges here: sessions
-- holds plaintext secrets, host_tokens holds token hashes, lease_sessions holds
-- lease session ids, and a future table must stay unreadable until listed.
-- Residual: items/tasks/wake_events carry lease_token fencing values; they are
-- only usable through the service with an authenticated session, which this
-- role cannot read or mint.
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'router_reader') THEN
    GRANT USAGE ON SCHEMA router TO router_reader;
    REVOKE ALL ON ALL TABLES IN SCHEMA router FROM router_reader;
    GRANT SELECT ON agents, audience_log, breakers, counters, identifiers, items,
      requirements, schema_version, send_quota, state, task_lease_log, tasks, threads, wake_events
      TO router_reader;
  END IF;
END $$;

-- ── version — last, so a partial apply never publishes a version it does not have ──
INSERT INTO schema_version(version, applied_at) VALUES (32, router.now_rfc3339())
  ON CONFLICT (singleton) DO UPDATE SET version = 32, applied_at = router.now_rfc3339()
  WHERE schema_version.version < 32;
