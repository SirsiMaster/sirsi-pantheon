# ADR-069 — Durable, ordered store-and-forward outbox (offline messages are held and released, never dropped)

- **Status:** Proposed — owner-directed 2026-09-26 ("messages that can't reach the cloud are still stored for future release, in order"). Delivery-semantics change → SSA review before merge.
- **Date:** 2026-09-26
- **Steward:** `ra`
- **Refs:** ADR-062 (router service + spool relay), the 2026-09-26 M5 split-brain (`project_fabric_split_brain_m5_local_db`), PANTHEON_RULES A35 (scope the check), A23 (measure thrice).

## 1. Context

The fabric split-brained: M5 lanes wrote to a **local full ledger** (`~/.sirsi/router.db`, a dead-end parallel store) instead of the cloud service, stranding 44 messages to `ra`. Root of the *design* gap the owner named: when the cloud is unreachable there was **no correct place for a message to wait**. Two wrong answers existed — a parallel local ledger (split-brain) or a hard error (message lost) — and no right one.

The spool relay is the store-and-forward layer, and it already gets **ordering** right (each lane's `req/` queue drains in file/id order). But its failure handling is wrong for an outage: `handleOne` renames `req→inflight`, calls `forward`, then **`os.Remove(inflight)` unconditionally** (spool.go:680). On a failed forward it publishes `OUTCOME UNKNOWN` and the message is **consumed and dropped** — it does not survive the outage. So the relay queues in order but does not *hold through* an outage.

## 2. Decision

Make the spool relay a **durable, ordered outbox**: a message that provably never reached the cloud is **held and re-forwarded in order when the cloud returns**, never dropped.

### 2.1 Failure classification (the safety hinge)

In `forward`, distinguish two failures — this is the whole correctness argument:

- **Never reached the service** — `rl.Client.Do` returned a **connection-establishment error** (dial refused, no route, DNS failure, TLS-during-dial, dial timeout). The request was **provably not sent**, so it is **not committed** and is **safe to retry for ANY method**. Classifier `neverReachedService(err)`: `errors.As` a `*net.OpError` with `Op=="dial"`, a `*net.DNSError`, or `errors.Is(err, syscall.ECONNREFUSED)`. This is exactly the owner's "can't reach the cloud".
- **Reached the service, outcome uncertain** — request sent, response lost/timed out mid-flight. The service **may have committed**. This stays **`OUTCOME UNKNOWN`** (unchanged) — auto-retrying a maybe-committed *non-idempotent* mutation would double-act. (Idempotent sends could safely retry via `idem_key`, but we do NOT rely on that here — the never-sent gate is sufficient and method-agnostic.)

### 2.2 Race-free ownership (the mechanism)

A new **relay-owned** directory `<spool>/<agent>/outbox/` holds retryable messages. The client **never touches** it, so there is no client/relay file-ownership race (the bug that makes a naive requeue-into-`req/` dangerous — the client may clean up `req/` concurrently).

`handleOne` becomes:
```
req/<id>.json  --rename-->  inflight/<id>.json   (relay owns it now)
sr, retryable := forward(...)
if retryable:
    rename inflight/<id>.json -> outbox/<id>.json   (held, relay-owned)
    publish QUEUED response (see 2.3)                (client learns it is durably accepted)
else:
    publish(sr); remove inflight/<id>.json           (today's behavior)
```
The lane worker drains **`req/` then retries `outbox/`**, both in id (time) order, so global order is preserved (a held earlier message is re-forwarded before newer ones). On a successful retry the `outbox/` file is removed; `idem_key` dedup at the service makes a retry that races a prior partial commit a safe no-op.

### 2.3 Client contract during an outage

On a held message the relay publishes a distinct **`QUEUED_FOR_RETRY`** response (not an error, not `OUTCOME UNKNOWN`): "durably accepted; will deliver when the cloud is reachable." The client returns *queued* to its caller instead of blocking on a cloud round-trip or reporting loss. The final service id is not returned during the outage (there is none yet); `idem_key` guarantees at-most-once delivery when it drains.

### 2.4 Backoff

A wake-driven lane worker must not hot-loop while the cloud is down. When a drain leaves anything in `outbox/`, schedule a delayed re-wake (`time.AfterFunc`, exponential 5s→…→cap 5m per lane), reset on any success. `Serve`/`serveOnce` unchanged except for consulting `outbox/`.

## 3. What this does NOT change

- **No local full ledger.** The dead-end `~/.sirsi/router.db` fallback stays forbidden (M1 000-dir, M5 chmod-000, and the code keystone that refuses `SIRSI_ROUTER_DB=~/.sirsi/router.db` on a cut-over host). The outbox is a *forwarding queue that always targets the one cloud ledger*, not a second ledger.
- **`recoverInflight`** (startup, a crashed relay's in-flight): stays `OUTCOME UNKNOWN` — those were mid-send (maybe committed), not never-sent.
- **Non-idempotent maybe-committed** post-send failures: stay `OUTCOME UNKNOWN`.

## 4. Verification contract (must ship with the code)

1. **Held-and-released, in order (the load-bearing test):** a lane sends A, B, C; the service is unreachable (injected dial error). Assert all three land in `outbox/`, none dropped, client got `QUEUED_FOR_RETRY`. Then the service comes up; assert A, B, C are forwarded **in order** and `outbox/` drains empty.
2. **Never-sent classifier, both directions:** a dial-refused error → retryable (held); a post-send read timeout → NOT retryable (`OUTCOME UNKNOWN`, not held). The negative control (post-send stays unknown) is as important as the positive.
3. **No double-delivery:** a message held then delivered, where a prior attempt had already committed at the service, appears **once** (idem_key), `occurrences` bumped.
4. **No hot-loop:** cloud down for N wakes → bounded forward attempts (backoff honored), not one-per-tick.
5. `go test -race -short` under a user-owned TMPDIR (the #761 lesson).

## 5. Neith's Triad (A22)

**Data flow:** `lane → req/ (client) → inflight/ (relay) → [reached? publish+remove | never-sent? outbox/ + QUEUED] → outbox retry (backoff, in order) → service (idem_key dedup) → one cloud ledger`.

**Build order:** P1 `neverReachedService` classifier + test → P2 `outbox/` + `handleOne` requeue + `QUEUED_FOR_RETRY` → P3 lane-worker drains outbox with backoff → P4 the in-order held-and-released integration test. Minimum viable = P1–P4 (all required; this is a delivery guarantee).

**Key decisions:**

| Question | Options | Recommendation |
|---|---|---|
| What is safe to retry? | (a) any failure, (b) never-sent only, (c) idempotent methods only | **(b)** — provably-not-committed, method-agnostic; avoids the double-send trap of (a) |
| Where do held messages live? | (a) back into `req/`, (b) relay-owned `outbox/` | **(b)** — (a) races the client's own `req/` cleanup |
| Client contract during outage | (a) block, (b) error/unknown, (c) `QUEUED_FOR_RETRY` | **(c)** — honest "durably accepted", non-blocking, not loss |

## 6. Rejected alternatives

- **Requeue on *any* forward error:** double-sends maybe-committed non-idempotent mutations (claim/complete).
- **Requeue into `req/`:** client/relay file-ownership race.
- **A local ledger as the offline store:** the split-brain this whole effort exists to end.

## 7. Root relay refresh and retained unknown outcomes (source successor)

The existing root relay lifecycle uses its PID/start-bound maintenance endpoint
to pause new forwarding duties and await already-admitted request/outbox
settlement before the existing pinned one-service refresh. A bounded timeout or
local response/cleanup debt refuses acknowledgment; it does not cancel an
in-flight mutation or authorize replay. Response metadata remains until the
lane reads the complete returned body and closes it; an unknown response that
arrives after a caller's outcome-unknown return remains available for canonical
readback. An unparkable unknown outbox result remains inflight with sticky
settlement debt. First-attempt post-send unknowns are moved to the existing
non-retryable `failed/` custody before their response is published; if parking
fails or its destination is already occupied, the inflight record remains and
sticky settlement debt blocks retirement. The transfer is atomic and refuses
to replace an existing failed envelope. If the service is provably not reached
but ordered outbox staging fails, the envelope is instead retained in
non-retryable failed custody with a not-sent response; failed custody transfer
failure leaves it inflight and sticky. Failure to publish that not-sent response
also leaves sticky settlement debt, including when local failed custody was
successfully established.
Age-based sweeping does not delete `res/` or `inflight/` records: age and
consumption of error bytes do not establish remote settlement. Parking is
local custody only and does not resolve or certify the remote outcome. This
adds no retry class to ADR-069's never-reached-service classifier and creates
no local full ledger or historical outcome census.

The source integration is governed jointly by this ADR's at-most-once outcome
rule and ADR-062's existing service/lifecycle authority. It leaves the ordinary
`Relay.Serve` unbounded join unchanged and does not certify installed behavior.

### Fresh observed thread-release exception (source candidate)

A versioned observed thread-release is tied to the caller's observation, so a
late replay after the caller has re-read the row would make that read misleading.
For a fresh marked `UpsertThreadCAS` release, an updated relay does not place
the request in the ordered outbox if its initial connection attempts are all
provably pre-send failures. It publishes a non-queued 503 instead. Read/write
errors, joined causes and other ambiguous failures remain outcome-unknown and
are not automatically replayed. Ordinary outbox writes retain their existing
policy.

This exception does not dispose of previously queued releases, change older
relays, settle client timeout or cancellation, or prove that a read alone is
enough to reconcile an uncertain outcome. Existing outbox entries retain their
custody and may still be forwarded. Publication or cleanup failures retain
inflight custody and settlement debt; restart recovery can report unknown.
Rollout requires coordinated compatibility review and the existing independent
review and release gates. Source tests alone do not establish fleet adoption.

## 8. Known gap (2026-12-17): held requests are refused by the service after 60 s

A held request carries the signature and nonce its lane made when it created the request, and the service accepts a nonce for only 60 s (`nonceWindow`, `serve.go`). So an outbox item re-sent more than about a minute after it was written is refused with 401. Until 2026-12-17 the relay treated any answer as "delivered" and deleted the envelope. Measured from the relay logs since October: about 128,600 held requests were answered 401 and logged "held request delivered on retry". About 99.8% were reads and heartbeats; 45 `SendGuarded` (M5) and 77 `MaatMutate` were deleted after the client had been told it was "held durably and will deliver".

What the 2026-12-17 change does:
- Only a 2xx answer counts as delivered. Any other answer (except the existing never-reached and 502 cases) keeps the envelope in `failed/`, logs an ERROR, and lets the drain continue with later items. A parked item is never re-sent.
- Pure reads are no longer queued (immediate 503, not reached, safe to retry); reads already held are discarded on drain.
- The `QUEUED_FOR_RETRY` text says delivery happens only if the service returns within about a minute.

What it does NOT do: deliver a held mutation after a longer outage. The lane's signature has expired, and the relay must not re-sign for a lane. That needs its own design and is not decided here. Until then, a mutation held through an outage longer than a minute ends in `failed/` on that host and must be re-issued by its owner.

2026-12-17 follow-up: the relay now keeps an in-memory notice (newest 20 per lane, 24 h) for each held write it parks as rejected and attaches the lane's own notices to its responses; the lane CLI prints them once per process to stderr (SIRSI_UNDELIVERED_NOTICE=0 silences it for machine callers). Notification only. Persistence (2026-12-17, later): a restart no longer forgets them, see the next paragraph.

2026-12-17 notice persistence: the relay saves each lane's live notices to `<spool>/<lane>/failed/.undelivered-notices` (JSON of the `UndeliveredNotice` fields only: id, method, time, status, recipient, title; never a body, header, signature, session or token). It lives in the relay's own custody directory `failed/` (0700, owned by the relay uid), the file is 0600, written to a temp file, fsynced and renamed, so lanes (which cannot enter `failed/`) get no new access and a lane's file holds only that lane's notices. The name has no `.json` suffix and starts with a dot, so the drain, `recoverInflight`, `sweep` (globs `req`, `res`, `slots` only), the outbox health and observation readers (read only `outbox/`), the lane-namespace quiescence checks of relay refresh (which list only the six queue directories and compare `failed/` as a directory) and the maintenance custody counter (reads only `failed/.maintenance-<id>`) never see it as a request or a custody record. `Relay.serve` loads the files before `recoverInflight`, so the first response already carries them. Load treats the file as untrusted: the lane directory and `failed/` must be real directories (no symlink, opened through `os.Root`) and `failed/` owned by the relay uid with no group/other access; the file must be a regular file of the relay uid, mode 0600 or stricter, at most 256 KiB, unchanged between lstat and open. Entries that are malformed, older than 24 h, future-dated or beyond the newest 20 are dropped and text is cleaned with `cleanNoticeText`. Anything else (missing, unsafe, corrupt, oversized, unwritable) is logged at WARN and ignored: it never stops the relay, changes a response or blocks the drain, and an unsafe file is not repaired. Crash order: the envelope is parked in `failed/` first, the notice is saved after. A crash between the two loses the notice (the lane may then see no report, as before); it can never create a 401 notice for a request that was not refused with 401, and a notice is never inferred from a file in `failed/`, which also holds unknown outcomes.

2026-12-17 late delivery (`SendGuarded` only): the lane, not the relay, re-sends its own message with a fresh signature. When a `SendGuarded` gets `QUEUED_FOR_RETRY`, the client saves its own copy of the request arguments (never a signature, session, secret or token) to `~/.sirsi/held-sends/<agent>/<spool id>.json` (directory 0700, file 0600, atomic write; if saving fails the call behaves as before plus a stderr warning). When a later notice for that id reports `SendGuarded` with status 401 (the service provably did not accept it) and the copy belongs to the same agent, the lane CLI (`pull`, `send`, `task list`) re-sends it once through the normal path and prints one stderr line (recipient, title, original time, new item id) instead of the NOT delivered warning. Any other status keeps the warning, now with the status, and nothing is re-sent. `MaatMutate` and every other method are never saved or re-sent. The relay, `nonceWindow` and all server auth are unchanged.
- States of a copy (the extension of its file): `.json` held, the only state ever sent; `.claimed` taken by exactly one process (hard link, no replace), left behind by a crash or an unknown outcome and never auto-sent; `.done` delivered late or re-queued under a new id (its notice stops warning); `.refused` the service said no, not retried; `.expired` older than 24 h when its notice arrived, not sent.
- A re-send that is queued again is saved under the relay's new id and stays recoverable. An unknown outcome (timeout, transport error) is never retried: the lane is told to check before sending again.
- No manual double send: when a copy was really saved, the client (only) appends to the queued error that a copy is kept and will be re-sent automatically on a later `pull`, `send` or `task list` if the relay reports it expired, so the lane should not send it again right away. It also says there may be no report at all, and what to do then: a report can still be missing (for example a crash between parking the envelope and saving its notice, an unwritable notice file, or a notice older than 24 h), and an ordinary late delivery prints nothing, so a lane that matters and has seen no "delivered late" line must check whether the recipient has the message before sending again. With `SIRSI_UNDELIVERED_NOTICE=0` in the sending process the text adds that automatic re-send does not run in that process (a later command without it does). When no copy was saved the text is unchanged, and `QUEUED_FOR_RETRY` and the spool id stay intact.
- Claim: the `.json` is removed after the hard link; if that removal fails nothing is sent and the `.claimed` is kept with a warning.
- Cleanup: a held copy older than 24 h (its request was delivered by the relay's ordinary retry, which produces no notice, and is never sent) is deleted on the next save or re-send; `.done` after 24 h; `.refused`/`.expired`/`.claimed` after 7 days (a `.claimed` only if its `.json` is gone). Over 20 files per agent the cap evicts in this order, oldest first within each: held `.json`, then `.refused`/`.expired`, then `.done`, then `.claimed`; a `.claimed` is never evicted while its `.json` exists. A request over 1 MiB is not saved.
- `SIRSI_UNDELIVERED_NOTICE=0` also disables the re-send: those callers (wake paths parsing output) cannot see its report. A command re-sends at most 5 copies and adds at most 20 s.
- Duplicate protection: the idempotency key uses the service's hour bucket, so a re-send is swallowed (returned as `already present as item`) only if an identical message from the same sender was accepted in that same hour. The 401 means the first attempt was not accepted, so a re-send cannot double-deliver.

## Conservative classification of a new forward attempt (source candidate)

For both fresh mutations and a new attempt of a held mutation, the relay uses a
conservative pre-send classification before either re-dialing or retaining the
request for retry. A DNS or dial cause nested inside a read/write operation, a
joined error, or another ambiguous error is not proof that the complete attempt
was unsent. It follows the existing outcome-unknown path, retains the envelope
in non-retryable custody, and is not automatically replayed. Genuine pre-send
failures for ordinary writes retain the existing ordered hold behavior; fresh
pure reads and marked observed releases have the non-queued exceptions above.
The separate pooled pure-read path can still retry certain non-timeout ambiguous
read failures.

This change cannot establish whether a held request was already delivered by an
older relay before the current attempt, and it does not introduce a durable
per-lane frontier after an unknown item is parked. Older relay versions retain
their existing classification. Rollout, historical custody and ordering require
separate qualification; an isolated synthetic test is not deployed proof.
