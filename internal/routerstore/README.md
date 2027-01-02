# internal/routerstore — the router ledger (developer README)

`routerstore` is the durable store behind every `sirsi router` verb: items
(inbox messages), the task ledger, leases, wake events, threads, breakers,
quotas, identifiers, requirements — and since ADR-062, sessions and host
tokens. One package, one `Store` interface, three ways to reach it.

## Shape (ADR-062)

```
cmd/sirsi verbs ──► dispatch.Facade ──► routerstore.Store (interface)
                                          ├── *SQLiteStore + sqlite dialect   (Anubis: ~/.sirsi/router.db)
                                          ├── *SQLiteStore + postgres dialect (Ra: OpenPostgres, pg/schema.sql)
                                          └── *RemoteStore                    (a node on the service, SIRSI_ROUTER_URL)
                                                    │ HTTPS, signed
                                                    ▼
                                          sirsi router serve ──► Handler(Store) ──► one of the two above
```

- **`Store` interface** (`store_iface.go`): the contract. Generated from the
  exported methods of `SQLiteStore`; `var _ Store = (*SQLiteStore)(nil)` and
  `var _ Store = (*RemoteStore)(nil)` fail the build on drift.
- **`Resolve()`** (`resolve.go`): the ONLY production constructor.
  `SIRSI_ROUTER_URL` (+ `SIRSI_ROUTER_TOKEN`) → `RemoteStore`; `SIRSI_ROUTER_DB`
  → that SQLite path; else `~/.sirsi/router.db`. `OpenPath`, `OpenPostgres`,
  `OpenReadOnly` exist for tests and the service entry point; the direct-open
  gate (`scripts/check-router-store-open.sh`, CI + pre-push) fails the build on
  any other caller. `LocalPath()` is read-only diagnostics and refuses under a
  service URL.
- **Dialect seam** (`dialect.go`): `dbHandle`/`txHandle` wrap `*sql.DB`/
  `*sql.Tx` so every statement passes through one `rewrite`. SQLite = identity.
  Postgres = `?`→`$n` (string literals skipped), `INSERT OR IGNORE`→
  `ON CONFLICT DO NOTHING`, `strftime(...)`→`router.now_rfc3339()`,
  `lower(hex(randomblob(16)))`→`router.rand_hex32()`; engine-classified retry;
  `FOR UPDATE SKIP LOCKED` appended to the claim SELECT. Keep it in lockstep
  with `pg/schema.sql` (table in `pg/README.md`).
- **Service** (`serve.go`): reflective handler at `POST /v1/call/{Method}`.
  Auth chain, in order: host bearer (bootstrap or per-host token) → session →
  nonce (±60 s, single use) → HMAC signature → runtime hash bound at mint
  (mismatch revokes) → ownership on lease-bearing mutations. Store failures in
  the chain are 503, never 401. `notServed` lists server-only methods.
- **Client** (`remote.go`, generated `remote_gen.go`): `RemoteStore`. Mints and
  caches a session (`~/.sirsi/sessions/<agent>.json`, 0600), signs every
  request, long-polls `Wait`, treats 503 as `ErrServiceUnavailable`.
- **Identity** (`sessions.go`, `hosttokens.go`): `sessions`, `lease_sessions`
  (side table — items stay field-for-field `work.Item`), `host_tokens`
  (SHA-256 only).
- **Migration** (`migratestore.go`): `CanonicalDump` (all 14 tables, PK order,
  hashed) and `MigrateStore` (DO NOTHING copy, source re-dump guard,
  destination hash must equal source, trigger-minted extras removed, NUL
  scrub on request). CLI: `sirsi router migrate-store`.

## Adding or changing a `Store` method

1. Implement it on `*SQLiteStore` (one file per concern).
2. Regenerate `store_iface.go` and `remote_gen.go` — the generator is the
   small script in the rs-09/rs-10 commit messages' lineage; until it is
   checked in as `go generate`, run the same transformation: every exported
   `func (s *SQLiteStore) X(...)` becomes an interface line and a
   `RemoteStore` stub calling `rs.call("X", []any{args...}, &out...)`.
   `Wait`, `ListenNotify`, `NotifyAgent`, `NotifyPath`, `Close` are
   hand-written.
3. If the method must never be callable from a node, add it to `notServed`.
4. If it takes a lease and mutates, add it to `itemOwnership`/`taskOwnership`.
5. If it returns a new sentinel error, add it to `sentinelErrors` and the
   pinned list in `TestSentinelsRoundTrip`.

## Injected waker thread writes

Injected wakers require the selected thread's envelope and payload to agree
with their lane and thread ID. V3 compares the observed agent, status, time,
host and a SHA-256 payload digest against the canonical row under a database
lock, before applying the update in the same transaction. The digest is a
concurrency comparison, not an authorization credential; existing lifecycle,
host and token-scope gates still apply. Older services reject the v3 marker.
Injected mutations require matching PID and start signature, and matching
machine ID when the binding has one. Missing PID/start fails closed; a missing
binding machine ID remains unverified. A trusted runtime registration must
supply the binding; stored strings do not independently prove OS identity.

The store imposes no dedicated thread-payload size limit. Direct service calls
have a 64 MiB request-body ceiling; spool request bodies have a 4 MiB ceiling,
and remote response reading is capped at 64 MiB. These are envelope limits,
not payload limits. V4 carries the changed payload in a JSON-safe compact
encoding plus a fixed-size digest. An actual legacy request at 4,194,304 bytes
and its v4 successor both pass through the spool and service; the v4 request
in that control is 3,932,339 bytes. This control does not establish parity for
every possible combination of unconstrained row metadata or the direct 64 MiB
boundary. Older services refuse v4; mixed-version rollout needs coordination.

This fence protects the injected waker from overwriting a row that changed
before its own update. A legacy whole-row writer can still read earlier and
write later, replacing the waker's fields. A causal SQLite control documents
that existing mixed-writer limitation; this is not a guarantee that all
concurrent writers preserve one another's fields.

Unknown top-level fields are preserved. If replacing a field would discard
unknown nested data, the injected waker refuses without mutation; this check
can also conservatively refuse values it cannot faithfully represent.

## Tests

### Task eligibility diagnostics are row-only

`TaskEligibility(agent, taskID)` has no caller/session argument. Its `claimable`
and `dispatchable` booleans retain their existing task-row predicates; neither
means that a particular caller can claim or execute. New responses explicitly
carry `scope: "task-row"` and `caller_evaluation: "not-evaluated"`. The default
reason no longer promises that a lane's claim would succeed.

`sirsi router task why` prints this boundary before its row verdict. Missing,
partial or unrecognized metadata from an older service is unknown-scope; the CLI
warns that caller/session eligibility is not confirmed rather than inferring
authorization. JSON retains the received flags/metadata, including empty metadata
for legacy responses, without a plain-text warning contaminating the JSON.

This is an additive read-model/presentation change. No new RPC/signature/schema,
authorization preview, claim attempt, session mutation, grant, reset or guard
relaxation is involved. Service auth and actual claim/session fences remain
separate and unchanged. This diagnostic change is not the M5 caller-binding
repair: that operational recovery is documented separately. Current-main source
verification must name the exact composed tree; old-base focused passes do not
qualify a successor composition. No installed fix is claimed.

### Fenced task withdrawal

`WithdrawTaskLease` binds a withdrawal to the live task token and authenticated
claim session. It preserves the existing unleased `WithdrawTask` API, which
continues to refuse live leases. The operation locks the source and successor
in stable order before checking either, samples the host clock after the locks,
and also checks the database wall clock at the write. SQLite first reserves its
writer; PostgreSQL locks the task rows. Withdrawal records the authenticated
actor and successor but never creates a completion receipt. These locks protect
the decision point; subsequent successor changes are separate transitions.

### Authenticated task claims

Authenticated ClaimTask/ClaimNextTask require the requested agent/thread to
match this caller's nonempty authenticated session thread, including when the
general audience policy is in log/off mode. A body `--thread` is not a caller
binding. The internal `claimTaskSession` transaction commits the exact session
owner together with task lease, attempt and wake acknowledgment; a binding
failure rolls all of them back. No new RPC, schema or credentials are added.
Existing release/renew/complete checks and same-host/agent/thread remint rules
are unchanged. Pre-existing threadless leases are not transferred or repaired
by registering a different session. The negative regressions are in
`taskclaim_session_binding_test.go`; `remote_test.go` preserves legacy cache
and existing-lease ownership behavior without authorizing new threadless claims.

### Authenticated item claims (DC01)

`serve.go` routes authenticated ClaimNext/ClaimItem to the unexported backend
`claimItemSession` capability. `lease.go` shares existing selection/budget/fence
transactions with local callers, inserting durable owner binding before commit.
No new Store/RPC method or schema is added. Wrappers used as server backends must
explicitly retain this internal capability or authenticated claims fail closed
before mutation; they must not emulate it with ClaimItem plus BindItemSession.
Tests in `claim_session_atomic_test.go` use the real authenticated handler and
registered threads with SQL-fault injection, not a mocked successful bind.


- `go test ./internal/routerstore/` — SQLite (161 tests).
- `SIRSI_TEST_PG_DSN=postgres://sirsi@127.0.0.1:54329/routerstore_test go test ./internal/routerstore/`
  — the same suite on Postgres with a per-test schema reset from the
  embedded `pg/schema.sql` (two tests skip: they introspect the SQLite
  catalog; `scripts/check-pg-schema.sh` covers the Postgres side).
- `bash scripts/ci-postgres.sh` — what CI runs: scratch cluster, schema
  script (with negative controls), full suite.
- `sirsi router bench` — the two-host evidence run; see
  `docs/evidence/ADR-062-RS13-TWO-MAC-EVIDENCE-20260902.md`.

## Known limitations

- `SQLiteStore` is a stale name for a dialect-carrying store; renaming is
  cosmetic and deferred.
- Runtime identity is the executable's self-reported SHA-256, bound at mint;
  release-manifest attestation is Phase D (rs-16).
- `ListenNotify` over HTTP is a polling goroutine, not a FIFO.
- The migration tool is designed for SQLite → Postgres; other directions use
  the same code but are untested at scale.

## Exact thread retirement (ADR-057 N2)

`DeleteThreadCAS` and its scoped variant keep their API names and boolean CAS
result, but retire the exact observed row to reserved `pruned` rather than
physically deleting its primary key. Agent, host and observed timestamp remain;
the user payload becomes `{}`. Ordinary list/get hide the fence, while the
authority binding retains its non-live identity. New unrelated IDs still work;
normal registration, resume and imports cannot create or revive a pruned ID.
There is no fence garbage collection or new store/schema/RPC.

Both backends use the same production retirement statement. The two-handle
fixtures call the real scoped/unscoped methods; PostgreSQL contention holds that
statement uncommitted while actual peer mutations wait. A separate raw physical
delete demonstrates the legacy resurrection defect, not a production path.

Before deploying a G2 writer to canonical storage, Ra/SSA must establish the
compatible G1 server/direct-writer and rollback floor, including in-flight and
rejoining writers. A new app or a successful disposable-store test does not
prove that deployment condition. Do not prune live sessions to qualify this fix.

## Source candidate: current thread snapshot writers

Current registry-based writers must compare the exact row they observed before
replacing an existing row and use insert-only for a row absent from that read.
The comparison includes owner, status, timestamp, host and a payload digest.
The caller reports a lost fence and only a mutation explicitly designed to
reload and re-derive its intent may retry. A later heartbeat timestamp is not
proof that the writer observed an intervening update. Payload fields unknown to
the writer are retained; an attempted replacement of a known nested object that
contains unknown data is refused. Cloud-orphan quarantine/release uses the same
observed-row fence and the existing server-side owner-Ra exception.

This does not prevent an older client from issuing its legacy unversioned
whole-row write after a fenced write. The new client also deliberately fails
closed against a server that does not understand the versioned restriction;
there is no silent fallback. Legacy file-backed registry saves, unversioned
bulk/RPC writers, `ResumeThreadCAS` and `DeleteThreadCAS` retain their existing
separate contracts and are not made full-row comparisons by this change. A
store row whose envelope owner disagrees with its payload/intent, or has no
usable owner, is refused for review. Compatibility of any claimed ownership
transfer requires its own explicit authority and test, not a blind row rewrite.
A coordinated rollout must account for the older writer population and the
service version before claiming mixed-version overwrite protection.

### Retired thread receipt recovery

Receipt-aware retirement retains the original observed payload atomically with
closing the row. Publication writes a deterministic private local file and
syncs it before a snapshot-fenced acknowledgment. The acknowledgment witnesses
that local operation, not downstream consumption or replicated custody; both
acknowledged and unacknowledged receipt rows remain in the store and are refused
by the ordinary prune API. There is no automatic receipt deletion or retention
ceiling. See `docs/user-guides/ROUTER_THREAD_RECEIPT_RECOVERY.md`.

Discovery uses one lane-scoped, context-cancelable keyset page, returning at
most 64 closed IDs. It decodes top-level JSON keys, including case and escape
variants, instead of relying on a literal byte spelling. Malformed, non-object,
invalid UTF-8 and over-4-MiB payloads are retained and returned for inspection;
they can stop recovery until an operator resolves them. At most 4 MiB per row
is transferred from the database to the service for classification (up to
256 MiB for a 64-row page); database and driver buffering are not bounded by
that figure. Pruning checks the inspected payload again in the update predicate
so a concurrent change cannot clear a newly added receipt. On SQLite the
fence compares both storage class and exact bytes, including legacy TEXT.
It requires the separately prepared `(agent,status,thread_id)` index and
refuses an absent or invalid index. SQLite forces that index; PostgreSQL has its
own planner and MVCC, so the page bound is not a hard bound on all engine work.
A later full pass must restart at the empty cursor to find concurrent earlier
insertions. Acknowledged IDs are skipped, not revalidated against local files.
Publication preserves unrecognized receipt fields, including nested extensions.
It retains the earlier encoding when the typed receipt represents every field,
so existing deterministic files remain replayable. A conflicting existing file
or ambiguous JSON causes refusal, not acknowledgment.

The service-only opt-in `--require-fenced-thread-writes` rejects legacy served
whole-row writes, old resumes and imports after migration. It leaves default
legacy RPC compatibility intact and cannot govern direct-store or file writers.
Current suspended-to-active updates use a separately versioned payload snapshot
fence; older services refuse that wire version before writing. Do not cut over
until the writer inventory and any one-time import are complete.
The resume fence prevents a stale row replacement; it does not add durable
resume-result delivery after a lost response. That separate pre-existing outcome
limit must not be described as solved by retirement-receipt recovery.

A `legacy-file` receipt declares a file observation; its digest binds the exact
row bytes retained in the receipt, not a server-attested or transactionally
fenced observation. Legacy file writes and migration preserve unknown JSON
fields semantically, while the receipt retains exact source-row bytes. They do
not preserve whitespace or object key order in the rewritten registry. An old
malformed receipt without an observation is refused rather than assigned a
fabricated snapshot.
