# Ma'at — Quality Gate

Ma'at is the sole authority on code quality across the Pantheon. She runs governance audits, enforces policies, measures coverage, and provides quality scores.

## Commands

### Full governance audit
```bash
sirsi maat audit              # Full assessment with streaming progress
sirsi maat audit --skip-test  # Skip test execution (faster)
```

Checks: code coverage, formatting (gofmt), static analysis (go vet), canon compliance, and dependency health. Streams per-package progress so you see what's happening.

### Policy enforcement
```bash
sirsi maat scales             # Detect infrastructure policy drifts
sirsi maat scales --fix       # Auto-fix detected drifts
```

Enforces YAML-defined policies for code standards, dependency versions, and project structure.

### Autonomous healing
```bash
sirsi maat heal               # Auto-remediate governance failures
sirsi maat heal --fix --full  # Full remediation pass
```

Delegates to Isis for actual fixes: formatting, linting, vetting, and coverage gaps.

### Dynamic measurement
```bash
sirsi maat pulse              # Real-time metrics snapshot
sirsi maat pulse --json       # JSON output to .pantheon/metrics.json
```

Captures current quality metrics for dashboards and CI integration.

### Decision ledger — live and drillable
```bash
sirsi maat decisions                        # recent decisions, newest first
sirsi maat decisions --kind "reservation grant" --since 24h
sirsi maat decisions show <id>               # full record: what, who, why, evidence
```

Every grant/refuse, conflict check, guard verdict, window-gate block, and CI
pause/resume Ma'at makes is recorded to `~/.sirsi/maat/decisions.jsonl` (one
host's file — see `internal/maat/decision/README.md` for the cross-host
follow-up). `sirsi maat reserve|release|conflict-check` write here natively.

### Reservation conflict check

`sirsi maat conflict-check <resource> [--json]` keeps its existing admission
policy: `clean` means no observed actor triggered invalidation. Successful
checks now include a `measurement_observation` in JSON and the decision
explanation. It identifies a completed point sample, observed admitted floor
shares, and other admitted foreign activity. A point sample never qualifies a
quiet interval; no-holder and build-regime early returns remain unverified.
Floor-share activity remains policy clean and keeps its reservation active
only when the probe attributes the process to the floor holder; the default
probe does not, so an unattributed process from a floor lane counts as foreign
load and marks a quiet or loaded measurement contaminated. The result lists
`floor_holders` (the lanes holding a live floor share at that moment) so you
know whom to ask; this is co-presence, not a finding that they caused the load.

### Waiting for a resource

A floor-share grant is an active reservation. Its text output includes the
reservation ID, which you can use with `sirsi maat release <id>` when the work
is finished. JSON output continues to include the reservation object.

Only the holder (or the agent that reserved it) can release, heartbeat or extend a
reservation; the router service refuses anyone else. An operator with the `close:any`
capability and a registered thread can act on another lane's reservation with
`--override --reason "<why>"`; the reason is recorded in the audience log. A timed-out
`--wait --json` result names the blocking lane's reservation as
`conflict.holder_reservation_id`, never `id`, because you hold nothing then.

```bash
sirsi maat reserve m5 --holder me --work cells --regime loaded --queue --wait 1800 --json
```

`--queue --wait <seconds>` stays attached. If the resource is free you get the
grant at once; otherwise the command queues behind the holder, renews its queued
row every few seconds, and prints the grant the moment the resource frees (the
queued row becomes your grant, same id, window starting then). The grant is made
by the router in one step, so two waiters can never both get it, and if the
reply is lost the command asks again by reservation id and gets the same grant.

On timeout the queued row is cancelled and the command exits `1` (JSON carries
`reason_code: "wait-timeout"`). Ctrl-C or SIGTERM also cancels the queued row.
If the process is killed outright nothing runs, but its row stops counting as a
waiter within one lease (`--lease-ttl`, default 120 s, at most 600 s): there is no
background daemon and a dead waiter never holds its turn longer than that. The
wait length is `--wait`, not the lease, so there is no reason to raise
`--lease-ttl` to wait longer. A router service too old to support `--wait`
fails with a clear message and leaves no queued row.

### Reserving several resources at once

```bash
sirsi maat reserve m5 rail-a --holder me --work cells --lease-ttl 120 \
  --regime loaded --exempt-pid m5=4242 --exempt-pid rail-a=4243 --json
```

All resources are reserved together or not at all: one transaction, one write.
Each resource gets its own share (a floor beside a live holder on one, full on
another). A refusal on any resource refuses the whole request and reserves
nothing: for example a lane waiting on one of them goes first, and the error
names that resource, the waiter and the reason (`waiter-first` or
`waiter-bound`). It exits non-zero. `--json` prints

```json
{"granted": true,
 "reservations": [{"resource": "m5", "id": "...", "share": "full", "regime": "loaded"},
                  {"resource": "rail-a", "id": "...", "share": "floor", "regime": "loaded",
                   "conflict": {"holder": "other", "...": "..."}, "reason": "...", "cores": 4}]}
```

or, on refusal, `{"granted": false, "reservations": [], "reason_code": "...", "error": "..."}`.
`--exempt-pid` takes `PID` (all resources) or `resource=PID` (one). Several
resources do not combine with `--queue`/`--wait`. A router service too old to
support it answers with a "not supported" error (`reason_code: "not-supported"`);
reserve each resource separately then, and release the ones you got if a later
one fails. One resource behaves exactly as before.

### GitHub submission attribution (Phase 1)
```bash
sirsi maat submit --kind release --repo OWNER/REPO --ref v1.2.3
sirsi maat submit --kind merge --repo OWNER/REPO --ref <sha> --json
```

Every Sirsi agent pushes to GitHub as the one SirsiMaster account, so GitHub
itself can't tell which lane tagged, released, or merged something. `maat
submit` records who actually did it: the requester is derived from your
registered session marker (`sirsi thread register`) and checked against the
declared agent registry — never a flag or a self-declared name. Phase 1
enforces a hardcoded per-repo allowlist (currently: only `mercury` may submit
for `sirsi-mercury`/`sirsi-photon`); repos with no policy defined are admitted
with attribution. Every grant or refusal is written to the decision ledger
above. Exits `97` on refusal (same convention as `reserve`/`conflict-check`).

This is registry-declaration eligibility (the same boundary
`dispatch.ValidateAgent` enforces elsewhere), not live-session cryptographic
authentication — a compromised local account can still forge its own marker
file. Phase 1 is attribution, not a security perimeter. It does not watch
GitHub and does not mutate any tag, release, or PR; that's an explicitly
separate, independently-reviewed later phase.

## Pre-Push Gate

Ma'at runs automatically on every `git push` via the pre-push hook:

```
𓆄 Ma'at pre-push gate... [Pantheon | depth: fast]
```

Three depth tiers:
- **fast** (default): gofmt + go vet + build + tests on changed packages (~10-30s)
- **standard**: fast + Ma'at coverage + canon check (`MAAT_DEPTH=standard git push`)
- **deep**: full test suite + full Ma'at assessment (`MAAT_DEPTH=deep git push`)

The hook qualifies one content ref per push, using the checked-out commit. Push
multiple branches separately and check out each commit before pushing it. Tag
and deletion-only pushes keep their fast pass. A shallow clone can push when the
pushed range stops short of its shallow boundary; otherwise run
`git fetch --unshallow` and retry.
A VERSION change in the pushed history requires deep checks, even if a
shallower `MAAT_DEPTH` was requested.

## Feather Weight Score

Ma'at scores projects on a 0-100 scale. A module scoring below 85 is considered "not yet canon" and cannot be included in a stable release.

## Output
```bash
sirsi maat audit --json       # JSON audit report
sirsi maat pulse --json       # JSON metrics snapshot
```


## Reservation concurrency and upgrades

Reservation changes use an atomic comparison at the shared router database.
Concurrent changes are reread and rechecked before a grant is returned. Status
and holder reads calculate expired leases without writing an old snapshot back.
Recent and older records remain available; admission no longer prunes history.
Generated reservation IDs include a random suffix, so simultaneous work by the
same holder receives distinct tickets. Explicit duplicate IDs are rejected.

A conflicting database snapshot may be retried up to 32 times. A transport
failure is returned immediately: the write may already have committed. Inspect
that ticket in the canonical ledger before retrying; never interpret an error
or missing ticket as permission to launch work.

The release must deploy the server first, then clients. All serving instances
must run the CAS implementation and reject legacy writes to `maat:reservations`
before upgraded clients resume admission. Route traffic fully to the new
revision and drain old revisions; mixed server revisions do not provide the
fence. Old clients receive an upgrade error for mutations. New clients pointed
at an old server fail because the method is absent. Neither case falls back to
unfenced writes or a second ledger. Old clients must be upgraded before normal
admitted work resumes; existing work keeps its normal TTL and may lose its lease
if its old heartbeat client cannot update it, so schedule a controlled window
and drain active work before cutover. No grace period extends leases.

Keep a canonical snapshot before cutover. Independently prove interleaved
reserve, heartbeat, release and expiry reads from enrolled clients on two hosts,
retaining exact server/client hashes and every reservation ID through cleanup.
A source test pass alone does not establish deployed acceptance. Rollback must
keep the server fence; restoring an unfenced server reintroduces lost updates.
