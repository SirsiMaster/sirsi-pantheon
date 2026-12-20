# The router service — one ledger for every machine

*ADR-062. Status: implemented for a single host or a self-hosted service; the
hosted Ra deployment (Cloud Run + Cloud SQL) is Phase D and needs its own owner
gate. Nothing in this guide changes how a single Mac works by default.*

## What it is

Today every `sirsi router` verb opens `~/.sirsi/router.db` on the machine it
runs on. That is fine for one Mac (the **Anubis** shape). It cannot be shared:
two machines cannot safely write one SQLite file, and copying the file between
them loses claims.

The router service turns the ledger into something every machine talks to over
HTTPS. One process, `sirsi router serve`, owns the database; every other node
points at it with one environment variable and one token. Agents on every host,
Claude or Codex, then claim, work and close items on the **same** ledger at the
same time. That is the **Ra** shape.

## Running the service

```bash
# a SQLite-backed service on one always-on Mac
export SIRSI_ROUTER_SERVE_TOKEN='<a long random secret>'
sirsi router serve --store ~/.sirsi/router.db --listen 0.0.0.0:8080

# a Postgres-backed service (the Ra ledger); schema applied first as router_migrator
export SIRSI_ROUTER_SERVE_TOKEN='<secret>'
sirsi router serve --store 'postgres://router_service@db-host:5432/router' --listen :8080
```

| Flag | Meaning |
|---|---|
| `--store` | `postgres://…` DSN, or a SQLite path. Required. |
| `--listen` | address to bind (default `:8080`); `$PORT` overrides it on Cloud Run |
| `--token-env` | which env var holds the bearer token (default `SIRSI_ROUTER_SERVE_TOKEN`) |
| `--tls-cert` / `--tls-key` | serve TLS yourself; leave unset behind Cloud Run |
| `--max-wait` | ceiling for a `router wait` long-poll (default 60s) |

The service refuses to start without a token. `GET /v1/healthz` answers `ok` (`/healthz` is swallowed by the Cloud Run front end).

## Pointing a node at it

```bash
export SIRSI_ROUTER_URL='https://router.example.net'
export SIRSI_ROUTER_TOKEN='<the same secret>'
sirsi router status        # now reads the shared ledger
sirsi router pull ra       # claims come from the shared ledger
```

Every existing verb works unchanged — `send`, `pull`, `wait`, `claim`, `close`,
`respond`, `ledger`, `task`, `board`. Under the hood `routerstore.Resolve()`
returns an HTTP client that implements the same `Store` interface the local
file did, so nothing above it can tell the difference.

To take a node back to its local file, unset `SIRSI_ROUTER_URL`. That is the
whole rollback.

### Machine-readable inbox pulls

`sirsi router pull <agent> --json` returns one JSON array of the canonical inbox
items, or `[]` when empty. Item fields match the `items` array from
`router wait --ensure --json`; pull performs the same facade inbox read and no
additional body/detail lookup, acknowledgement, claim or mutation.

`sirsi router show <id> --json` returns the canonical item as one JSON object
using the same `work.Item` fields as inbox results. Without `--json`, show keeps
the full Markdown rendering. `sirsi router reassign <id> --to <agent> --json`
returns one compact success object (`id`, `to`, `status`) after the existing
authorized reassignment; `status` is `open`. The normal human confirmation is
unchanged. Both commands return a nonzero error without a success document when
their read or reassignment operation fails. A failed JSON write after a
successful reassignment includes the item id for reconciliation; do not retry
the mutation blindly. Reassignment authorization and history rules remain
those in ADR-072 C5.

`--build-filter` keeps its existing build-shaped-item predicate and ordering.
With `--json`, deferred-item guidance goes to stderr so stdout remains one JSON
document, including when every item is deferred. Without `--json`, the existing
human list, empty message and deferred-item guidance remain on stdout. Read and
output-write failures return nonzero rather than claiming an empty/successful pull.

## What changes on a node once the URL is set

- **It has no local ledger of record.** `sirsi schema-check` and the self-update
  backup refuse rather than touch a file that is no longer the truth. A set URL
  with no token is an error, never a silent fallback to the local file.
- **`router wait` is a long-poll.** The node holds an HTTPS request open up to
  `--max-wait` and returns when work lands; it does not poll every second.
- **Every call is bounded** (5 s by default, longer only for `wait`) and retried
  with backoff on engine contention, so a slow service backpressures the wake
  loop instead of piling up claims.

## Security model

Every call a node makes carries five proofs, checked in this order:

1. **Host** — the bearer token (`SIRSI_ROUTER_TOKEN`). Wrong or missing → 401.
2. **Session** — a session id the service minted for this host + agent +
   binary. The node mints one automatically on first use and caches it at
   `~/.sirsi/sessions/<agent>.json` (mode 0600).
3. **Freshness** — a nonce with a millisecond timestamp, accepted only inside
   ±60 s and only once. Keep node clocks within a minute of the service.
4. **Signature** — HMAC of the method, nonce and body with the session secret.
5. **Runtime** — the SHA-256 of the `sirsi` binary, bound when the session was
   minted. A different binary presenting the same session is refused and the
   session is revoked; the node then mints a new one for the new binary.

Then **ownership**: a lease can only be completed, failed, blocked, started or
renewed by the session that claimed it. A copied lease token from another
process is refused with `ErrNotOwner`.

## Per-host tokens

The `--token-env` secret is the **bootstrap** token: it can mint sessions for
any host. Give each machine its own token instead, and hand the bootstrap
secret to nobody:

```bash
# on the service host, against the service's own backend
sirsi router token mint m1-backup --label "M1 backup Mac" --store ~/.sirsi/router.db
#   token id: 9335d398…  host: m1-backup
#   SIRSI_ROUTER_TOKEN=<printed once — copy it to that machine>

sirsi router token list   --store ~/.sirsi/router.db
sirsi router token revoke 9335d398328a9152 --store ~/.sirsi/router.db
```

A per-host token can only mint sessions for the host it was minted for, so a
machine cannot claim to be another. Revoking a token also revokes every session
minted under that host; the machine is refused on its very next request, and no
other machine notices. The host name a node presents is its `hostname`.

Adding a machine is therefore: mint a token, set `SIRSI_ROUTER_URL` and
`SIRSI_ROUTER_TOKEN` on it, and `sirsi thread register`.

### Lane-to-Mac pin enforcement (off by default in the binary, on in `deploy.sh`)

An operator can pin a lane to a Mac (`sirsi router lane-pin set|retire|list`). By default the service only counts
whether a `Wait` comes from the pinned Mac. Setting `SIRSI_ROUTER_LANE_PIN_ENFORCE=true` on the service (read once at
start; restart to change) makes it refuse a `Wait` for a pinned lane when the calling token's machine id differs from
the pin: HTTP 403, code `ErrLanePinMismatch`. Unpinned lanes, tokens with no machine id and evaluation errors are
never refused. `RemoteStore.ListenNotify` waits through `Wait`, so listeners are covered.

A successful `Wait` also carries the service's own statement of this check, `lane_pin: {enforced, verdict}`, computed from
the calling token. The experimental `sirsi router informer` (opt-in per lane, default off) uses it: over the service it
dispatches for a lane only while the last answer is fresh (under 60 s) and says `enforced: true`, `verdict: "match"`. An
older service that does not send it, enforcement off, an unpinned lane, a token with no machine id, a mismatch or an error
all leave the informer idle for that lane (the reason is in `~/.sirsi/router-informer-status.json` and `sirsi router doctor`).

Turning it on is an owner decision. Before that, pins must be set for the lanes and each Mac token must have adopted
its machine id; otherwise nothing is protected (or, for a wrong pin, the real Mac is locked out). A pin change is
seen within 60 s.

Still to come: a release-manifest check of the runtime hash (Phase D). Keep the
service on Tailscale or a VPC until the hosted deployment lands.

## Migrating an existing ledger

`sirsi router migrate` imports legacy item files, which is separate from the
ledger transfer below. Local file import refuses when the process observes
store cutover: an old file can otherwise overwrite a newer store closure.
Before cutover, local file-authoritative migration retains its existing refresh
behavior. Remote migration uses its retained batch and conflict receipt instead.
This check is process-local: an explicit cutover override or a cutover racing
an import still requires coordination; it is not a cross-process authority fence.

`sirsi router migrate-store` copies a SQLite ledger into the service backend
and proves it. Run it on the service host, with the fabric quiet:

```bash
# 1. dry run: what would be written, nothing written
sirsi router migrate-store --from ~/.sirsi/router.db --to 'postgres://router_migrator@db:5432/router' --dry-run

# 2. the import
sirsi router migrate-store --from ~/.sirsi/router.db --to 'postgres://…' [--scrub-nul]

# 3. run it again: every table must report wrote=0 and the same hashes
```

What it does, in order: sets the fabric-quarantine marker (nothing dispatches
while it runs) and releases it only when it exits, success or failure; dumps
every table in primary-key order and hashes it; copies rows without ever
overwriting; re-dumps the source and refuses if anything changed underneath it;
dumps the destination and requires the hashes to be identical; prints both.

Two things it may tell you:

- **`NUL cells in source … REFUSED`** — a text cell contains a 0x00 byte, which
  Postgres cannot store. The line names the table, key and column. Either fix
  that row, or re-run with `--scrub-nul`, which strips the byte on both the
  source dump and the import so the proof still holds; the report lists every
  cell it touched.
- **`trigger-minted wake events removed: N`** — the destination's own triggers
  created wake events for old rows that never had one; they were removed so the
  destination is exactly the source.

Migrate a **copy** of the live file if the running fleet is still on an older
binary: opening the source advances its schema version.

## Evidence run

The two-host concurrency proof (goal G3) is reproducible with the hidden
`bench` verb. On the service host, with the service up and a per-host token
on each node:

```bash
sirsi router bench seed  --agent bench --count 1000            # one host
sirsi router bench claim --agent bench --trials 2000 --ttl 120s --out a.jsonl   # host A
sirsi router bench claim --agent bench --trials 2000 --ttl 120s --out b.jsonl   # host B, concurrently
sirsi router bench report a.jsonl b.jsonl
```

`report` fails if any item was claimed by two hosts while the first claim was
live, and prints p50/p95/p99 per verb per host. To inject latency, start the
service with `SIRSI_ROUTER_SERVE_TEST_DELAY=50ms`; to inject an outage, stop
and restart the database mid-run. The 2026-09-02 run and its findings are in
`docs/evidence/ADR-062-RS13-TWO-MAC-EVIDENCE-20260902.md`.

## Troubleshooting

| Symptom | Cause |
|---|---|
| `SIRSI_ROUTER_URL … is set but SIRSI_ROUTER_TOKEN is empty` | export the token on the node |
| `HTTP 401` | token differs from the service's `--token-env` value, or the nonce is outside ±60 s (check the clock), or the session was revoked |
| `postgres ledger has no router.schema_version` | apply `internal/routerstore/pg/schema.sql` as `router_migrator` first |
| `this host has no local ledger of record` | expected: a node on the service refuses local-file diagnostics |

### Recovering a remote file import

`sirsi router migrate` imports legacy router items into the configured remote
service without replacing existing items. Before sending, it retains a new
batch ID, logical ledger identity and the ordered source snapshot in a private file under `~/.sirsi/router-import-batches/` and prints
the ID and marker path. The service requires an operator credential for this
administrative operation; ordinary host and lane credentials cannot import.
The source scan refuses to start an import if an item cannot be read or parsed.
It is not an atomic snapshot of concurrently changing files: coordinate source
writers or perform a subsequent reconciliation for items created or changed
during the scan.
An item with a dependency is imported only if that dependency is present in
the retained batch and already matches the destination item. Otherwise it is
reported as a conflict, so a different completed destination item cannot
unblock it. After reconciling the blocker, make a new batch containing the
remaining items and their reconciled blockers and dependency chains; resuming
the original batch preserves its recorded conflict. Matching compares the
recorded fields and cannot distinguish independently created identical rows.

If the command loses its connection or stops, keep the marker and inspect the
batch with `sirsi router import-receipt BATCH_ID`. The JSON includes a bounded
page of item decisions and a cursor. Use `--from` and `--limit` to page through
the recorded decisions. `incomplete` means the batch may still be running or
may have been interrupted; it does not prove the original request stopped. An
absent receipt also does not prove an in-flight request cannot arrive later.

To resume, run `sirsi router migrate --batch-id BATCH_ID` using the retained snapshot rather than rereading changed source files. The service checks the input hash, retains prior decisions and
continues from the recorded cursor. A different input under the same ID is
refused. Conflicting existing items remain unchanged and are reported for
review. A separate private checksum detects accidental snapshot changes. Keep both files until the outcome is reconciled; the snapshot contains the original message bodies. A resume is refused if the configured service has a different logical ledger identity. Independently diverged clones that retain the same ledger identity are not distinguished.

Local legacy migration retains its historical update behavior and requires an
offline or otherwise exclusive authority boundary. An old client talking to an
old service does not have the receipt protections; upgrade both sides before
using this recovery path.

### Worker liveness

A `worker` thread can run under a supervisor instead of the model CLI named in
its agent ID. The local reaper checks the recorded PID and process start time for
workers; a missing or unreadable worker start time is treated as unknown and
cannot prove a superseding watcher. The supervisor command does not need to
contain the agent name.
Interactive `codex` and `claude` surfaces retain their command checks. A PID and
start time alone do not identify a program that replaces itself with `exec`, or
rule out PID reuse within the timestamp resolution. Worker liveness is process
evidence, not proof that a particular workload ran.
