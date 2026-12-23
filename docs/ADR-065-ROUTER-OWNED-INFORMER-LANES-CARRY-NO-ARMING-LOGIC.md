# ADR-065: Router-Owned Watcher/Informer — Lanes Carry No Arming Logic

## Status

**Accepted, with conditions** — 2026-11-11 (see "Acceptance 2026-11-11" below; originally **Proposed** 2026-09-13). Owner decision, given directly in-session: *"two way with a watcher and informer logic in the router... that way lanes don't have to have arming logic; the watcher code is in the router."* Authored by `ra` (router / worker-plane, ADR-062/063). Requires SHA (`sirsi-hardware-admin`, who raised the A2A question) and SSA bind before implementation. Ledger: `rs-37-adr065-router-owned-informer`. *(Historical note, corrected 2026-10-07: this ADR's original text named `rs-37` as blocked-by `rs-36`; the actual dependency ran the other way — `rs-36` (SSA sandbox sync) closes when `rs-37`'s Decision 4 delivery mechanism ships, not before. `rs-37` was never gated on `rs-36`.)*

**Hardware-seat verdict 2026-09-16 (claude-io acting as sirsi-hardware-admin, owner delegation to 2026-09-19; item `20260916-040736`): ACCEPT as written, with two conditions on the build (rs-37): (1) node identity is config-pinned before or with the informer — rs-42 lands first or as one cut-over; (2) Decision 6 supervision covers the token holder's host binding (`token host == pinned node host`), not liveness alone. Cut-over needs rs-22-style proof-before-retire per lane per host, M1/M5 first. *(Historical note: this paragraph's closing line originally said "SSA verdict and owner bind still pending" — superseded by the SSA grant immediately below; left here for the historical record, not as current status.)*

**SSA build authorization 2026-10-07 (item `20261007-144957`): GRANTED, bounded to the single-host informer + `AgentConfig.Delivery` (condition 1), with corrections to Decisions 2 and 6 (delivery attempt is distinct from read-ack; token-host validates against the ADR-067 adoption record, not hostname shape) and a requirement for a published Rule-17 sprint plan before code. That plan is `docs/sprints/SPRINT-ADR065-ROUTER-INFORMER-PHASE1.md` (rs-37). Retirement of any per-lane LaunchAgent is out of scope for Phase 1 and gated separately.

**Acceptance 2026-11-11 (Ra, router design owner): ACCEPTED, with conditions.** Basis: the owner decision recorded above (2026-09-13); the hardware-seat ACCEPT with two conditions (item `20260916-040736`); the SSA build authorization bounded to the single-host informer plus `AgentConfig.Delivery`, with its corrections to Decisions 2 and 6 (item `20261007-144957`); and the merged Phase-1 sprint plan (#1034). Conditions:

1. Phase 1 is single-host and runs alongside `RunWakeLoop`; it does not replace it.
2. No `ai.sirsi.router.wake.<agent>` LaunchAgent retirement and no Decision 4 air-gapped delivery without a separately gated Phase 2.
3. A delivery attempt is distinct from a read-ack; only the lane's own `router acknowledge` writes `read_at` (Decision 2 as corrected).
4. **Open design question, to be closed before any live informer runs on a production host:** every Mac's store is a `RemoteStore` client of the service, and `HostIdentity`/`LookupHostToken` are not served to nodes, so a node-side informer cannot enforce Negative Controls 1 and 2 (cross-host refusal; revoked credential before push). Candidate answers: (a) run the informer only service-side; (b) add a server-stamped dispatch-authorization RPC; (c) keep the informer SQLite-local. This is **open**. Any option that adds a credential-checking RPC (b) changes the credential surface and is a **security decision**, which stays an owner gate.

**Implementation state as of 2026-11-11 (acceptance is of the design, not of shipped behaviour):** on `main`, only Phase-1 task 2 (`AgentConfig.Delivery`, `dc082ef0`) exists. Task 7 and the `RemoteStore` refusal exist only on `origin/ra/rs37b-informer-host-wiring` (not merged). PR #1045 was closed unmerged. No informer runs anywhere; no wake LaunchAgent has been retired.

**Status note 2026-11-28 (Ra; rs-37 part C of 3, docs only; rs-37 stays open).**

- **Condition 4, service-side predicate: option (a') adopted by Ra on 2026-11-28.** The service gates a lane's served `Wait` (which `RemoteStore.ListenNotify` long-polls) on the Decision-6 predicate (token's adopted machine id equals the lane's pinned machine). The node-side informer runs unchanged over `RemoteStore`; no new verb and no new credential. See `docs/design/ADR065_INFORMER_AUTHORIZATION_DECISION.md` §9.
- **Part A shipped: #1463 (`f5cf280f`).** `SIRSI_ROUTER_LANE_PIN_ENFORCE`, read once at `sirsi router serve` start, **default off**: a served `Wait` is refused with 403 `ErrLanePinMismatch` only on an exact mismatch. Unpinned lanes, tokens with no machine id and evaluation errors never refuse. **Enabling it is an owner decision**, to be taken after the operator has set the pins (`sirsi router lane-pin set`) and each Mac token has adopted its machine id; until then every verdict reads `unpinned` or `no-machine-id`.
- **Part B pending, not started:** the node-side `RunInformer`, shared admission and delivery-marker re-port from `origin/ra/rs37b-informer-host-wiring` (Phase-1 tasks 3 to 6), removal of its `RemoteStore` refusal, and the informer census and load-bearing rows (task 8). No informer runs anywhere.
- **Condition 4, what remains:** (1) whether gating a served method on this predicate is the owner's reserved "credential surface" security decision (Ra's reading: no, since no credential or verb is added; the owner may disagree, and enabling enforcement is gated regardless); (2) multi-instance Postgres `Wait` wake across Cloud Run instances is unexamined; (3) the delivery-marker write on a remote store (task 6) is unverified. The condition is closed for the service-side predicate and open until (1) is answered and part B is built.

**Status note 2026-12-17 (Ra; rs-37 part B and part C; rs-37 stays open).** Supersedes the "Part B pending, not started" line above.

- **Part B merged: PRs 1, 2, 3 and 5** (#1554, #1556, #1558, #1557): the node-side informer and shared admission, the delivery marker, the shared stall policy (quarantine stays log-only toward router threads), and the informer census, pidfile and doctor check. The informer is experimental and default off (`delivery.informer`); no lane in the repo registry sets it, and the live registry was not checked.
- **Part B PR 4 is NOT built (superseded by the 2026-12-19 note below):** the `RemoteStore` refusal (`ErrInformerRemoteBackendUnsupported`) is still in place. Replacing it is an owner security gate (credential surface). Until then **no fleet lane that uses the service backend can use the informer**, and no informer runs anywhere.
- **Part C, durable quarantine visibility (this change):** when the shared gate quarantines an opted-in lane, the informer records `quarantined_since` in its own status file (`~/.sirsi/router-informer-status.json`) and `sirsi router doctor` reports it. Nothing is published to any router thread or heartbeat. It is cleared when the gate stops quarantining the lane, and on informer start (the no-progress count is in memory, so a stale record from a previous process is dropped; a still-wedged lane is re-recorded after another run of no-progress dispatches).

**Status note 2026-12-19 (Ra; rs-37 part B PR 4; rs-37 stays open).** Owner approved on 2026-12-19: "Yes, with the check on."

- **Part B PR 4 built:** `ErrInformerRemoteBackendUnsupported` is gone. `sirsi router informer` may run over a `RemoteStore` (service directly, or the per-Mac relay spool), still opt-in (`delivery.informer`) and default off, and it dispatches for a lane **only on a fresh service attestation of `enforced=true` and `verdict=match`**.
- **The attestation** is an optional `lane_pin` object (`enforced`, `verdict`) on a successful served `Wait` response, computed by the service from the bearer token it authenticated and its adopted machine id, never from anything the caller sends. No new verb or credential. A refused Wait (403 `ErrLanePinMismatch`) carries none. The relay forwards the body verbatim, so the spool path attests the same way.
- **Everything else holds new dispatch:** old service (no field), enforcement off, unpinned, no machine id, mismatch, any error, or an attestation older than 60 s (two 25 s Wait polls plus 10 s slack; the service's own pin cache adds up to 60 s to seeing a retired pin). The hold gates the dispatch itself, so the start-up pass and the backstop timer are held too. Losing the attestation stops new spawns only; a running consumer is never touched. One log line per state change, and `dispatch_held` in `~/.sirsi/router-informer-status.json`, which `sirsi router doctor` reports.
- **Still open:** the delivery marker (`SetWake`) is written to the service ledger through the same remote resolver, but a service running the Rule of Ra in `enforce` mode would refuse it, because the informer's session carries no registered thread. A marking failure is logged and shown as the lane being unreachable; it does not stop or undo the dispatch. Nothing was deployed or run against the live service; no live lane sets `delivery.informer`.

## Context

On 2026-09-13, one review cycle produced four independent failures with a single shape:

1. **Nine per-lane wake LaunchAgents on the M5** (`ai.sirsi.router.wake.<agent>`), each carrying its own `SIRSI_ROUTER_URL` — seven were wrong (direct HTTPS URL plus the plaintext host token, in a Codex sandbox with no DNS), so those lanes silently fell back to a local SQLite store. Fixed by hand (rs-34 correspondence); nothing prevents recurrence.
2. **`~/.zshenv` on the M5** sourced a fallback env file with the same wrong URL and token for any shell without `SIRSI_ROUTER_URL` already set. Fixed by hand; same recurrence exposure.
3. **`sirsi-software-admin` was 15 commits behind `main`** (frozen at `397eb638`, #732-era) because its lane has no network by design (rs-22e, PR #723) and the git-bundle handoff this fabric's canon names as *"the standing review hand-off"* had **never once been used for code** — `~/.sirsi/handoff/` held only markdown notes between other agents. Unblocked by a manually cut bundle (rs-36).
4. **A reply SHA sent was not visible in `ra`'s own `router pull`**, while the session-start health check reported *"SECOND thread registry is LIVE … two registries no code path reconciles."*

Every one of these is the same defect: **the logic that decides whether a lane is reachable — its arming loop, its store address, its transport config — lives in the lane.** Correctness is therefore the conjunction of N independently-maintained configurations, and it drifts. `internal/router/wake.go:912` `RunWakeLoop` is that arming logic: a per-lane process that polls `OpenItems` on a ticker and dispatches the lane's consumer, carrying all the hard-won safety logic (#636 progress gate, #642 PID adoption, hourly spawn ceiling, no-progress quarantine). Nine copies of it ran on the M5.

ADR-052 (accepted 2026-08-03) declares this fabric A2A-compliant and asserts *"Router SQLite store is the **sole** authority"* and an *"edge-triggered marker."* Under Rule A35 (Scope The Check To The Claim), failure 4 shows the sole-authority claim is not enforced, and the assessment in `docs/router-service/A2A_CONTRACT_ASSESSMENT.md` shows the seven-property table omits delivery/read acknowledgement entirely — the one property that would have made failures 3 and 4 visible instead of silent. The owner's verdict was blunt and, on this evidence, correct: *"you have an architecture which doesn't really work."*

Rule A29 is binding here: the wake subsystem (`WakePass`, `ProbeWakeReadiness`, `RunWakeLoop`, `wakemechanism.go`) **exists and must not be reimplemented** (Rule 0). This ADR does not rebuild it. It relocates the *subscriber* and removes the per-lane copies.

## Decision

**1. One informer per host subscribes for every registered agent; lanes run no wake loop.**
The store already provides the edge signal: `internal/routerstore/facade.go:82` fires `notifyWaiters(r.To)` on every fresh insert; `dispatch.go` exposes a cross-process per-agent FIFO (`ListenNotify` / `pokeFIFO`) and an edge-triggered `Wait` with a safety re-check. Today each lane's `RunWakeLoop` polls on a ticker instead. The informer is a **single process per host** that `ListenNotify`s on **all** registered agents and dispatches on the edge — replacing nine ticker loops with one subscriber. For networked lanes the service-side `Wait` (`remote.go:412`, already a server-side long-poll on the lane's behalf) is fanned out by a service-side informer the same way. The per-lane `ai.sirsi.router.wake.<agent>` LaunchAgents are retired; they *were* the arming logic.

**2. Two-way: the informer carries acknowledgement back.** ⚠ **SUPERSEDED FOR PHASE 1 — see `SPRINT-ADR065-ROUTER-INFORMER-PHASE1.md` "Decision 2 correction."** The paragraph below is the ADR's original 2026-09-13 text, kept for historical record; it is **not** the implemented contract. SSA's 2026-10-07 build authorization (item `20261007-144957`) corrected it: the informer's push sets a delivery-attempt marker only, and **only the lane's own `router acknowledge` call sets `read_at`** — the informer never sets `read_at` "on the lane's behalf." The fenced read-ack contract (rs-34/rs-35's `router acknowledge` verb) governs; do not implement against the text immediately below.
>
> *Original text:* The gap found in `A2A_CONTRACT_ASSESSMENT.md` §6 — no delivery/read acknowledgement distinct from close — is closed by the same mechanism: a lane's receipt of a pushed item is recorded as `read_at` on the item by the informer, on the lane's behalf, before the lane's consumer runs. "SHA answered" becomes a state `ra`'s own pull can see. This is the eighth A2A property; ADR-052's table is amended to carry it (the delivery-attempt/read-ack distinction, not pre-consumer informer-set `read_at`).

**3. The router owns lane addressing; lanes hold no store address.**
`internal/router/registry.go:16` `AgentConfig` declares each lane's `Wake` mechanism and `Consumer` but **no delivery address** — today the spool location is an unstated convention (`~/.sirsi/relay/<agent>/`) that every lane must independently get right via `SIRSI_ROUTER_URL`. This ADR adds a declared `Delivery` to the registry (spool directory | endpoint | existing session-message adapter). The informer pushes **to** that address; the lane never configures **where the router is**. The entire `SIRSI_ROUTER_URL` misconfiguration class (failures 1 and 2) is removed by construction, not by vigilance.

**3a. Arming strategy is selected by the lane's declared agent type — the environment's vagaries live in one table, in the router.**
`AgentConfig.Type` (`claude`, `codex`, `gemini`, `qwen`, …) and `Wake.SessionMode` (`headless` | `interactive`) already exist in the registry. The informer derives its delivery strategy from them via a single type→strategy table rather than each lane encoding its own environment's quirks in its own config:

| Declared type / mode | Environment fact | Informer strategy |
|---|---|---|
| `codex` (workspace-write sandbox) | no DNS, filesystem-only reach (rs-22a/e) | filesystem push into the lane's spool dir; never HTTP |
| `claude`, `interactive` | existing session, must never be blind-spawned (A29 honest boundary) | `session-message` adapter; if no live session → **needs-owner**, stated not faked |
| `claude`, `headless` | process wake permitted | `cli-spawn` on the edge, under the moved #636/#642 gates |
| `gemma` / `qwen` (resident local model) | long-lived resident process, RAM-gated (A32/ADR-031) | notify the resident; never spawn a second; never start a cold model on a wake |

A lane may narrow but not widen its type's strategy (a `codex` lane cannot opt into HTTP). Adding an agent type is a row in this table plus a census matcher (A33) — the one place the fabric learns a new environment.

**3b. Connection is the lane's contract; arming is the router's.**
The division of labour is explicit. The **router** owns every decision about *how* to reach a lane (Decisions 1, 3, 3a). The **lane** owns exactly one obligation: **be registered truthfully (type, session mode, delivery address) and stay demonstrably connected so it does not miss work.** "Connected" is not a heartbeat — it is a *proven* state: the informer's push is acknowledged (Decision 2, `read_at`). A lane whose pushes go unacknowledged past a bound is `disconnected`, surfaced by `doctor`/`ctr` as **that lane's defect to fix** — re-register, reconnect, correct its declared type — never silently re-armed by the router guessing on its behalf. This is what makes a lane's liveness and its reachability two different facts (A27/A36: a heartbeat is necessary, never sufficient).

**4. Air-gapped lanes are reached by filesystem push; code sync becomes a delivered artifact.**
For a no-network lane (SSA, rs-22e), the informer's delivery is a write into the lane's spool directory — the relay already has that filesystem access. A git bundle is delivered through the same channel as a first-class artifact with the same acknowledgement, replacing the never-operated manual handoff (failure 3). This keeps rs-22e's security decision intact: no sandbox gains network.

**5. Safety logic moves intact.**
The #636 progress gate, #642 durable PID adoption, hourly spawn ceiling, and no-progress quarantine in `RunWakeLoop` move into the informer **as-is**, with their existing tests. Rule 0: relocated, not rewritten. Their invariants become fabric-wide (one ceiling per host) rather than per-lane.

**6. The informer is load-bearing and is supervised as such.**
It is registered in the thread census (A33) and recognised by pidfile as load-bearing (A32). An informer that dies must strand *visibly* — its absence is a `doctor`/`ctr` finding, never a silent stop.

## Alternatives Considered

1. **Keep per-lane loops; just fix the configs (what was done today).** Rejected — today *is* the evidence: seven of nine were wrong on one host, a fallback file was wrong on the same host, and a canon'd handoff was never operated. Correctness that must hold across N independent lanes does not hold.
2. **Adopt the literal Agent2Agent protocol wholesale as the fix.** Rejected as the *sole* fix, adopted in *semantics*. A2A is HTTP/JSON-RPC; it cannot reach a lane with no DNS, and giving sandboxes network reverses rs-22e. What this ADR takes from A2A is exactly its push-notification and task-lifecycle model — the server informs, clients do not poll, and delivery is acknowledged — carried over the spool for isolated lanes. That makes ADR-052's compliance claim true rather than aspirational.
3. **Grant network access to sandboxed lanes.** Rejected — reverses a deliberate least-privilege decision (owner, 2026-09-10) to solve a problem that filesystem push solves without it.
4. **A second dispatch authority (an out-of-band notifier beside the router).** Rejected — ADR-052 Rule 3 prohibits it, and it would reintroduce the registry split this ADR exists to end.

## Consequences

- **Positive**: one place to be correct; the `SIRSI_ROUTER_URL`/plist misconfiguration class is eliminated rather than patched; air-gapped lanes become reachable by push instead of stale by default; every delivery is acknowledged, so a silent non-arrival becomes an observable state; ADR-052's "sole authority" and "edge-triggered" claims become enforced properties.
- **Negative**: the informer is a new single point per host that must itself be supervised (Decision 6); registry gains a required `Delivery` field, so every existing `agents.json` row needs a migration entry; the per-lane LaunchAgent install path (`sirsi router wake-install`) is retired and its docs/tests removed.
- **Risk**: **cut-over while lanes are live.** Retiring a lane's wake plist before the informer is proven to reach it strands that lane. Mitigation is the same shape as the rs-22 relay cut-over: informer up → a per-lane push **receipt** verified (item delivered, `read_at` set) → *then* that lane's plist is booted out — one lane at a time, negative control (a lane whose push is deliberately misaddressed must surface as unreachable, not silently unarmed) before the first retirement. No whole-fleet flip.

## References

- `docs/ADR-052-A2A-CONDUIT-OPERATING-RULES.md` — the compliance claim this ADR makes enforceable; property table amended per Decision 2
- `docs/router-service/A2A_CONTRACT_ASSESSMENT.md` — property-by-property evidence; §6 is the ack gap; addendum records the live incident
- `docs/router-service/ROUTER_STACK_LAB_RECIPE.md` — component inventory; Change Log carries this ADR
- `docs/router-service/stacklab/WING.md` — `stacklab.wing.ra-horus-fabric`; this ADR is registered against the wing (task `ra-horus-fabric-wing-v1`)
- PANTHEON_RULES.md — A29 (wake subsystem exists, do not rebuild), A32 (load-bearing recognition), A33 (census), A35 (scope the check to the claim), Rule 0
- Ledger: `rs-34-router-body-loss-empty-guard`, `rs-35-a2a-contract-assessment`, `rs-36-ssa-sandbox-sync-never-operated`, `rs-37-adr065-router-owned-informer`
- Router: `20260913-043215` (SHA's originating item), `20260913-063953` (assessment), `20260913-070742` (bundle notice)
- Code: `internal/router/wake.go:912` (`RunWakeLoop`), `internal/routerstore/dispatch.go` (`notifyWaiters`/`ListenNotify`/`Wait`), `internal/routerstore/remote.go:412` (`RemoteStore.Wait`), `internal/router/registry.go:16` (`AgentConfig`)

### Wake controller identity

The resident wake controller accepts one persisted lane thread and its store at the controller boundary. It uses that store for inbox and task reads, thread publication, attended detection, progress sampling, acknowledged-item conversion, and event waits. The existing single-lane command still owns registration and bootstrap.

Shared residency requires a separate scoped store and consumer authority for each lane. Qualify fault isolation before cutover, then run a 24-hour pilot on one low-traffic lane. Retire the incumbent only after dispatch by the successor is visible in an authoritative readback. Every lane retains its existing gates. The owner hold on #639 applies.

## One-lane pilot results (2026-12-20)

The pass marks were written before the first run and were not changed afterwards. The plan also required that the hourly spawn ceiling never be exceeded and that no new router 5xx appear; neither was recorded, so neither is claimed here. The task-claim check was added after the first runs showed that workers had no thread ID. One headless lane was used. Its own wake loop kept running throughout, and the shared informer ran in the foreground.

The run logs support the attestations, the dispatches, the consumer counts and the 42 s miss. The marker times, the claim result, the 36 s and the wrong-Mac refusal come from notes written during the test.

| Check | Mark | Result |
|---|---|---|
| Lane-to-Mac pin attested by the service before any dispatch | within 60 s | passed in all eight saved run logs |
| Delivery marker after the send command returned, five timed runs at least 10 minutes apart on v0.24.208 and later | at most 5 s | 1.6, 2.7, 2.0, 3.9 and 2.1 s |
| Consumers for the lane at once | never two | one at most in every run |
| Worker claims a scratch task under its own lane name and thread | works | passed on v0.24.208 |
| Informer off | wake loop still delivers | delivered in 36 s |
| Informer on a Mac the lane is not pinned to | refused, no dispatch | refused by the service, no worker started |

One earlier run (v0.24.206) missed the 5 s mark: 42 s. The host-load gate held the informer's dispatch at a load of 9.2 on 10 cores. That is the gate working as designed, but it is a miss against the mark: the 5 s figure holds only when the host accepts new work.

Faults the pilot found, all fixed: the idle poll outlasted the relay's header timeout (#1756), workers got no thread ID (#1760), and workers inherited their launcher's agent name (#1763).

What this does not show: behaviour over 24 hours, more than one lane, or lanes that are read by an attended session. The informer is not installed as a resident service, no wake loop has been retired, and both need a separate owner decision. The 24-hour pilot required above is still open.

The informer borrows the wake loop's thread ID, so it cannot yet serve this lane without that loop. The delivery marker was observed with the service's Rule of Ra in `log` mode, not `enforce`. The service now enforces lane pins (#1752) and `claude-nexus` remains opted in, which supersedes the 2026-12-19 note that no live lane sets `delivery.informer`.
