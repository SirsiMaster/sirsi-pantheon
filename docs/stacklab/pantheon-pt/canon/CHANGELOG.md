# Changelog — Pantheon PT canon

## 2027-01-02 — v0.24.245 release candidate

- Report current process footprint separately from lifetime peaks, and mark incomplete footprint checks unverified.
- Preserve Git's leading status column so Osiris reports unstaged changes as modified instead of staged.
- Show filtered and withheld Ma'at Knowledge counts as results for that view, rather than describing an empty search as an empty local library.
- Show a manual Full Disk Access Settings path when macOS rejects the explicit request to open Settings.
- Preserve one bounded Fabric read across view lifecycles, and refuse further reads if its owned child exit is unconfirmed.
- Distinguish Ra’s independently refreshed task/message snapshot from the router board and its separately timed relay evidence.
- Preserve each main and develop push's CI and Docs Canon runs while continuing to supersede older runs of the same pull request.
- Show an unknown Apollo status when telemetry is stale instead of incorrectly claiming that Apollo is idle.
- Fix `sirsi anubis clean --dry-run --json` to return structured scan errors and exact selected preview targets, including empty plans. Preview selection and Trash cleanup scope are unchanged. Refs: docs/user-guides/anubis.md, docs/SAFETY_DESIGN.md.
- Preserve older Activity history as read-only with a bounded read, store new actions separately with bounded retention and retry receipts, and continue saving independent entries when another exceeds a storage limit.

### Carried forward from the unpublished v0.24.244 candidate

- Replace code-search entries atomically per project when indexing again, remove entries for deleted files, and identify preserved older entries whose origin and freshness cannot be verified. New results show canonical absolute paths; scans report skipped symlink and oversized sources and retain their previous snapshots.
- Report native Thoth sync's derived statistics and journal outcomes accurately, without claiming authored memory changed or assuming a delegate's file effects.
- Correct `sirsi thoth sync` help and completion messages; make dry-run a read-only native preview and reject unsupported `--since` instead of ignoring it.
- Show Mercury's publisher-reported activity and snapshot run status when other
  link measurements are incomplete. Publisher sample freshness remains explicitly
  unverified. Native labels reported state freshness as unverified and withholds
  status when the snapshot read fails or expires.
- The native Mercury workspace now shows and refreshes its live dashboard while
  supporting Ra and hardware details are still loading. Slow supporting reads no
  longer hide the dashboard or delay its next refresh.
- Require complete, current Ma’at memory evidence for managed update consent and strip terminal escapes from displayed updater stderr while retaining the original receipt.
- Set the intended file modes explicitly in retirement-restore and private-peer permission test fixtures, including under umask 077.
- Clarify that recovery depends on the action instead of claiming every Activity entry is reversible.
- Fix Mercury's native link count: show the snapshot's reported link total rather than mistaking the rate-contributing cable count for the number of links. Withhold absent, inconsistent, or expired counts.
- Show the first Fabric read as loading rather than claiming it is unavailable before the read completes.
- Mercury's native workspace offers an explicitly confirmed one-way cable run on a current reported route. Mercury validates the route and may queue the run; an uncertain response is never retried automatically. Native Stop remains unavailable until fleet compatibility is qualified.

## 2027-01-01 — v0.24.244 release candidate (unpublished; proposed carry-forward to v0.24.245)

- Replace code-search entries atomically per project when indexing again, remove entries for deleted files, and identify preserved older entries whose origin and freshness cannot be verified. New results show canonical absolute paths; scans report skipped symlink and oversized sources and retain their previous snapshots.
- Report native Thoth sync's derived statistics and journal outcomes accurately, without claiming authored memory changed or assuming a delegate's file effects.
- Correct `sirsi thoth sync` help and completion messages; make dry-run a read-only native preview and reject unsupported `--since` instead of ignoring it.
- Show Mercury's publisher-reported activity and snapshot run status when other
  link measurements are incomplete. Publisher sample freshness remains explicitly
  unverified. Native labels reported state freshness as unverified and withholds
  status when the snapshot read fails or expires.
- The native Mercury workspace now shows and refreshes its live dashboard while
  supporting Ra and hardware details are still loading. Slow supporting reads no
  longer hide the dashboard or delay its next refresh.
- Require complete, current Ma’at memory evidence for managed update consent and strip terminal escapes from displayed updater stderr while retaining the original receipt.
- Set the intended file modes explicitly in retirement-restore and private-peer permission test fixtures, including under umask 077.
- Clarify that recovery depends on the action instead of claiming every Activity entry is reversible.
- Fix Mercury's native link count: show the snapshot's reported link total rather than mistaking the rate-contributing cable count for the number of links. Withhold absent, inconsistent, or expired counts.
- Show the first Fabric read as loading rather than claiming it is unavailable before the read completes.
- Mercury's native workspace offers an explicitly confirmed one-way cable run on a current reported route. Mercury validates the route and may queue the run; an uncertain response is never retried automatically. Native Stop remains unavailable until fleet compatibility is qualified.

## 2027-01-01 — v0.24.243 release candidate

- Router: fence injected waker lifecycle writes to the existing thread's exact agent and refuse to recreate a missing row. The versioned remote restriction requires an updated service; older services refuse it.
- Added a disposable PostgreSQL contention control for the injected waker's update-only thread predicate.
- Fence injected updates against the complete observed thread row and retry lost races from a fresh read, preserving unrelated payload fields.
- Require matching native runtime identity for injected lifecycle writes; document and test the unresolved large-payload spool limit before rollout.
- Carry a fixed-size observed-payload digest under a locked update transaction. V4 passes one exact legacy 4 MiB spool boundary control; parity for every metadata shape and direct-request boundary remains unverified.
- The fence protects injected writes from earlier concurrent changes; legacy whole-row writers can still overwrite a later injected result. Mixed-version rollout needs coordination.
- Update check: return a versioned JSON report for `sirsi update --json`, distinguishing an available release from an incomplete release catalog without implying installation.
- `sirsi maat repair retire-service` can now stop a job that is still loaded after its plist is gone. It records the facts first, then boots the job out. Ownership and protection checks are unchanged; `--restore` refuses such a record because no plist was saved. It refuses if launchd names a plist that still exists, or names none.
- Retired the `codex-sirsinexusapp` agent id. It and `rpa`/`RPA` now forward to `sirsi-software-admin`.
- The local-model liveness duty now closes its own owner notices (restore failed, weights absent) once the broker on the same machine answers healthy. Notices from another machine or from anyone else are left open. The supervisor exemption covers only those two titles.
- Horus now inspects Ma’at failure memory before liveness-watch repair review, offers genuine first-use initialization as a separate confirmation, and directs incomplete state to the existing recovery controls. Initialization never starts the repair; changed findings and uncertain outcomes still require fresh review. Command output shown in repair results strips terminal escape codes.
- `sirsi apollo chat` now sends every model the installed Apollo app lists (including its default, Qwen 4) through that app, not only the shared Gemma. Without `--mode` it picks plain where the app lists flash as unavailable. Models listed as not exact are reported as not exact. The native fleet capability gate is unchanged.

## 2027-01-01 — v0.24.241 release candidate

- The router now closes its own dead-letter, saturated, throttled and breaker notices once the condition has cleared, checked after each send. Unknown conditions and items written by anyone else are left open; a recurrence reopens the notice.
- `sirsi router claim <id>` leases an item before it is worked: a leased item leaves `router pull` and a second claim is refused. `--renew <token>` extends the lease, and `router close` and `router respond` take `--lease <token>`. Without it, both refuse a leased item before anything is written or sent.

  Refs: docs/ADR-035-RUNAWAY-PROOF-EXECUTION.md
- The release train can run one stage at a time
- The remote router store no longer reloads a cached session the service has rejected. When the cache directory is not writable the file could not be removed, so every later command failed; the client now mints a new session.

  Refs: docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md

## 2026-12-30 — v0.24.240 release candidate

- Console: a Summary view

## 2026-12-30 — v0.24.239 release candidate

- Wall chart: each entry is one short line; a stuck lane shows its first three blocked tasks and how many more.

  Refs: PANTHEON_RULES.md, ADR-062

## 2026-12-30 — v0.24.238 release candidate

- Wall chart
- One agent may now retire five of its own finished background jobs with `sirsi maat repair retire-service`. The registry lists the exact labels, nothing else changes.

  Refs: PANTHEON_RULES.md, docs/user-guides/retire-one-service.md

## 2026-12-27 — v0.24.237 release candidate

- `thoth compact` skips hook-only input before journal rotation and keeps decisions from mixed input. Refs: ADR-016, ADR-019.
- Release operators can compare a signed file with two pinned release records,
  check the last release handoff and review unresolved work older than seven days
  with a read-only report. It reports stale tracking branches and counts
  unresolved ownership separately. See [the publication guide](docs/user-guides/release-publication.md).
  Refs: ADR-004, scripts/maat/release_controls.py.
- The standalone records check accepts historical release URL and merge commit fields and runs without a lane checkout. Refs: docs/user-guides/release-publication.md.
- Wake loops: a lane with a live attended session and waiting work no longer lists every live thread on each pass; it rereads the one thread that proved it attended (about half the CPU per pass in a local measurement). Loops started together now tick at different points of the interval.
- Wake loops reread a session transcript only when it changed, instead of parsing every recent one on every pass.
- Report a conflicting dependency or exhausted refund as a final conflict on task release. Malformed yield requests now return a client input error. Storage and transport failures retain their unknown-outcome handling. Refs: ADR-057, ADR-062.
- `sirsi maat repair retire-service <label>` retires exactly one launchd service listed in the owner's `retire_services`: preview by default, evidence kept, and a `--restore` way back. Fabric, CI and system services are always refused. No service is listed yet. Guide: `docs/user-guides/retire-one-service.md`.
- Recheck worker capacity under a shared host lock before launching from either dispatcher. A pending start holds its place across a restart. The existing shared reviewer allowance still applies. Refs: ADR-065, ADR-024.
- `SIRSI_ROUTER_RELEASE_LINES` (`owner/repo=branch,...`) on the router service: a `pr:` receipt is also accepted when the merge commit is on the one release line set for that repository. The default branch is checked first; malformed entries are ignored and logged.
- macOS app builds remove their isolated Go cache after compilation. Final DMG verification removes its empty mount directory after detaching.

  Refs: Makefile, macapp/build-app.sh, scripts/build-dmg.sh, scripts/PACKAGING.md.
- `sirsi maat who-is-on <resource>` lists every live holder, one per line (quiet and full reservations first, then newest), instead of one that could hide the others. `--json` keeps the primary holder's fields and adds a `holders` list.
- The fabric endpoint selector finds peer Macs through Tailscale status (by host name) first and the private `~/.sirsi/fleet-peers.json` second, and says when the two disagree or when it falls back. It no longer holds Thunderbolt peer addresses in the source: list them per peer as `links.<origin machine id>` in that file, otherwise no surveyed direct or relay candidate is offered.

## 2026-12-25 — v0.24.236 release candidate

- 0.24.235 was not published: the screen of the signing Mac was locked, and the notary profile is readable only while it is unlocked. This version carries its fix. `docs/RELEASE_SIGNING.md` now says what to check before tagging.

## 2026-12-25 — v0.24.235 release candidate

- On macOS 27.3.1 the run wrapper refused every run started over SSH: `proc_pidinfo` now denies reading another user's process, such as the root `sshd-session` above the run. Identity reads fall back to `sysctl KERN_PROC_PID` on that denial only; the signalling path is unchanged.

## 2026-12-25 — v0.24.234 release candidate

- A lane whose session has had a question card on screen for more than five minutes and less than a day now reads "WAITING FOR AN ANSWER ON SCREEN since HH:MM" in `router fleet`, `router ping --json` and the boards, and one notice is sent per card. Only the fact, the lane and the time are reported; no transcript text leaves the machine.

## 2026-12-24 — v0.24.233 release candidate

- The builder worker prompt reads the one selected task with `router task show` instead of printing the whole task list.
- The run supervisor no longer borrows a leftover booking that ends before the run's time budget: it asks for its own, and borrows only if none is granted. Before, such a run was stopped after about four minutes. A borrowed run that stops this way now says the booking was borrowed and not renewed.

## 2026-12-24 — v0.24.232 release candidate

- SQLite driver updated (modernc.org/sqlite 1.44.2 to 1.46.2, SQLite 3.51.2 to 3.51.3): fixes the upstream "WAL-reset" bug, which could rarely corrupt a WAL database written by two connections at once.
- SQLite driver updated (modernc.org/sqlite 1.44.0 to 1.44.2, SQLite 3.51.1 to 3.51.2): opening and closing database connections at the same moment could deadlock the process for good.
- `sirsi router task show <agent> <task-id>` prints one task's full record (`--json` for the same object `task list --json` gives). Before, reading one task meant printing the whole list. It is read-only and shows nothing `task list` does not.
- When one `pr:` receipt is refused for a second task, the message now shows the line the PR description needs (`Task <id>: what was delivered`), and an edited-after-merge refusal says to use a later merged PR. `task complete` help and the ledger guide give the same form. The rule is unchanged.
- A push behind a long pre-push gate no longer starts with a nearly expired GitHub token: the git credential path reuses a cached token only when it is under 5 minutes old (other calls still reuse up to 30 minutes). A gate longer than about 55 minutes still cannot push this way.
- One builder worker prompt asked for the full task list before anything else; the output was long enough to be cut, and runnable tasks were missed. It now lists claimable tasks first, then open ones, and reads the full record of the selected task only.

## 2026-12-24 — v0.24.231 release candidate

- A new inbox item, or a task added by someone else, no longer restarts a running worker's stall clock. Before, every message sent to a stuck worker could keep it alive longer. Only the worker's own queue actions restart it.
- `sirsi router task renew` now says when the agent has open inbox items (count, newest item, and the pull command), so a worker that is waiting for an answer sees it. With `--json` it is an `inbox` field. An empty or unreadable inbox prints nothing and never fails the renew.
- One-pass workers are no longer stopped by the 30-minute stall rule in the middle of a long item: their prompt now has them hold one leased ledger task for an item that needs more than 20 minutes, and commit and push early.

## 2026-12-24 — v0.24.230 release candidate

- Router workers started with `claude --print` no longer have background subagents stopped a few minutes after the parent's turn ends. Spawned consumers now get `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=7200000` (the two-hour worker limit). A value set in the agent config or the environment is kept.

## 2026-12-23 — v0.24.229 release candidate

- A thread's "released from quarantine" line is now printed only after the release has been saved, and only once. Refs: PANTHEON_RULES.md.
- `sirsi maat reserve --regime quiet` now warns on stderr when it runs in the macOS background class, where speed measurements come out too slow. The reservation itself is unchanged.
- The pre-push gate now runs `go` without the hook's git variables, so a module download during a push can no longer fail the gate or re-initialise the pushed repository.
- docs(router):

## 2026-12-23 — v0.24.228 release candidate

- `sirsi router respond` on an item the router had auto-closed now records the real Result, with one line naming what auto-closed it; a second `respond` on it is refused. When an item was already closed by hand, `respond` says its first Result is kept. Recording the Result needs the router service updated; the new messages need the client updated. Refs: PANTHEON_RULES.md.
- A release is no longer marked failed when the published Homebrew cask is read back too soon.
- `sirsi setup` no longer says "Pantheon is ready". It now says what it checked: the tools Pantheon needs are installed and it could read a protected folder. If it cannot, it says Full Disk Access is the usual reason and how to turn it on. `sirsi setup --json` adds `readiness_scope`; `ready` is unchanged. Refs: PANTHEON_RULES.md.

## 2026-12-23 — v0.24.227 release candidate

- The memory watcher no longer leaves a program frozen when it has to close it.
- The dashboard and the memory watcher now restart themselves after an update.

## 2026-12-23 — v0.24.226 release candidate

- The menu bar app is reopened only after a crash or an update restart: Quit and `sirsi menubar quarantine` now keep it closed. Re-run `sirsi setup` to update an existing login item.
- The relay no longer sends a write again when it cannot tell whether the first try arrived.

## 2026-12-23 — v0.24.225 release candidate

- After an update the menu bar app restarts itself
- `sirsi menubar quarantine` now stops the installed menu bar app and says so only when it did; the app leaves at once while quarantined.
- fix(menubar): a failed reply, handoff or cleanup now says what happened in one plain sentence, with the raw error under "Details".
  "Not sent", "sent but still open" and "not confirmed" have their own icons; "Mark handled" is hidden while an answer is unconfirmed.
  Leaving the screen no longer forgets that an answer went out, and an unconfirmed handoff cannot be resent unchanged.
- Machine addresses are no longer in `machines.json`.

## 2026-12-23 — v0.24.224 release candidate

- The machine registry now reads each Mac's addresses from the private `~/.sirsi/fleet-peers.json`
- Router: wake instructions tell lanes to answer with `sirsi router respond`.
- A worker that keeps renewing its task lease is no longer stopped as stalled after 30 minutes.
- Release: the release script waits long enough for a slow release.
- Release train: a failed GitHub read no longer ends a release wait.
- fix(menubar): your decision now reaches the lane that asked. It is sent from `owner`, then the item is dismissed, and a failure is shown as one.
  "Mark handled" now uses `router dismiss` too: the router refused the old `router close` on items addressed to the owner.
  A failed work handoff or ghost cleanup is no longer shown as a success.
- Release build:
- Release: the Homebrew Cask is prepared on the M1 and published from Linux.

## 2026-12-22 — v0.24.223 release candidate

- v0.24.222 was tagged but never built or published; its changes ship in this release.
- `router respond` now checks that the acting agent may close the item before sending the response, so a refused close no longer leaves a delivered reply.
- Releases no longer wait for a `macos-15` hosted runner.
- Ma'at run: the time limit and cancel now also end payload processes that left the payload's process group
  (for example with `setsid`), when they were seen descending from the run. TERM, then KILL after 2 s, with the
  kernel start time and user re-checked before each signal; lane, fabric and load-bearing processes are skipped.
  Ended and skipped pids are in the terminal evidence.
  A normal exit still leaves deliberately detached processes running. macOS only.
- Tests: the pre-push fixture no longer calls the real `gh`, and Git's automatic maintenance is off in its main test repository. Both could still be writing while the temporary folder was removed.
- In a confined lane (`SIRSI_ROUTER_FILE_ROOT` set), `--agent` must equal `SIRSI_AGENT_ID` and `router show` returns only items the lane sent or received. Elsewhere, a `--agent` that differs from `SIRSI_AGENT_ID` prints a warning and proceeds.
- In a confined lane, `router close --proof` is refused unless the file is inside `SIRSI_ROUTER_FILE_ROOT`. The completion gate separately requires the proof inside the caller's git worktree, so in claude-mail (root `~/.sirsi/handoff/claude-mail`, outside any worktree) `close --proof` cannot succeed today.

## 2026-12-22 — v0.24.222 release candidate

- Moving to Trash no longer overwrites a same-named item
- `sirsi maat should-defer`:
- CI runner hook:
- CI runner move stops on a failed copy:
- CI runner isolation:
- Router: fail a lease claim that demonstrably could not reach the service instead of queuing it after its caller has left. Existing queued requests are unchanged. Refs: ADR-069.
- Router: preserve a newer session when a delayed rejection arrives for an older request. Refs: ADR-062, ADR-069.
- Ra retains a queued mutation for reconciliation if a successful-looking response has the wrong number of results, an invalid built-in string or boolean result, an invalid outer shape for an ordinary pointer-to-struct result, or uses a method whose result contract this relay does not know. Custom decoders, nested fields, other result types and later traffic remain unverified by this check. Refs: ADR-069, PANTHEON_RULES.md.
- Router: stop following HTTP redirects for non-read requests and report their outcome as unknown, preventing automatic replay at a second endpoint. Refs: ADR-069.
  Invalid redirect locations are also kept out of error text.
  Cancellation remains available to standard, spool and legacy transports.
  Cancellation fixtures are bounded and check legacy request identity.
- `sirsi router quarantine --agent <id> --reason "<why>"` holds one lane on one Mac, and `sirsi router unquarantine --agent <id>` releases it. The lane's wake loop keeps running and starts nothing, its messages stay in the inbox, and its wake label is not revived. This is an owner-approved action. Without `--agent` both commands behave as before. Running wake loops honor the hold once they run a build that includes it. A lane with a resident consumer is refused. Both commands now reject positional arguments.
- Ra retains a queued mutation for reconciliation when the service replies with HTTP 200 and an empty body. The relay no longer treats the missing response as proof of delivery; it stops that drain pass and keeps later queued requests. This does not add a durable fence for later passes or fresh requests. Refs: ADR-069, PANTHEON_RULES.md.
- When the relay retried a queued request and could not tell whether the service
  had applied it (502 or an unconfirmed 2xx), it parked the envelope and said
  nothing. The sender's next router command now prints that the message may or may
  not have arrived, and to check before sending again. Nothing is re-sent.
- Refs: ADR-069
- The Pantheon tag release and TestFlight deployment workflows check their event commits against freshly fetched main before publication. This check does not cover other publishers or a workflow altered in an untrusted ref.
- Ma’at's release source preflight checks for the tag workflow’s ancestry step and helper; this source inspection does not prove execution or a release.
- Native, cask and npm publication jobs repeat that ancestry observation on each attempt, including job reruns; the npm job remains non-fatal to the overall workflow.
- Refuse pre-push checks that cannot safely qualify multiple content refs, a range that reaches a shallow-history boundary, or an unresolved comparison, and always run deep checks when VERSION changes.
- The `claude-mail` lane now reaches cylton@sirsi.ai through `sirsi-mail` (scripts/sirsi_mail.py), which can read, label and draft but has no send, reply, forward, delete, trash, spam or settings verb, and refuses labels that would trash or spam. Draft bodies are read only by bare name from `~/.sirsi/handoff/claude-mail/` (symlinks, FIFOs, dotfiles and paths refused before any read). `draft-update` edits only drafts `sirsi-mail` itself created (recorded in `~/.sirsi/state/sirsi-mail-drafts.json`, outside the lane's writable directory); message, draft, thread and label ids are validated before any API call, search is capped at 100 results, and the audit log holds verbs and ids only, never query text. The lane runs `claude --print --restricted --strict-mcp-config --tools Bash,Read,Edit,Write` under `dontAsk` with an allow list limited to `sirsi-mail`, the inbox-loop router verbs (acknowledge, close and respond pinned to `--agent claude-mail`), and Read/Edit of that one directory; user and project settings and MCP servers are not loaded. `scripts/install_sirsi_mail.sh KEYFILE` installs the reviewed script and wrapper and prints the sha256 of source and installed copy.
- New `SIRSI_ROUTER_FILE_ROOT`: when set, every router `@file` (`--result`, `--instructions`, task files) must resolve inside that directory (via `os.Root`: absolute paths, `..` and escaping symlinks refused; regular files of at most 1 MiB). The `claude-mail` lane sets it; unset leaves every other lane unchanged.
- Route `sirsi gemma status` to a read-only local status check instead of treating `status` as an inference prompt. Status output distinguishes marker and endpoint observations without claiming model readiness; `serve --status --json` now emits structured JSON.
- Hardened local gate fixtures for bounded host-pressure uncertainty, delayed native child scheduling, and ordering of a simulated ledger-read failure, preserving dispatch and process-safety behavior. Refs: `internal/router/backpressure.go`, `internal/setup/launchdgemma_darwin.go`, `internal/router/wake.go`.
- `sirsi clean` reports partial failures and estimated target size without presenting a move to Trash as measured reclaimed disk space.
- Git maintenance rules refuse Trash-mode requests instead of performing non-reversible Git operations under a Trash-only confirmation.
- Direct Git-rule cleanup also requires confirmation for non-dry-run operations.

## 2026-12-22 — v0.24.221 release candidate

- Router: a `router:` completion receipt also ties to a manual task whose short id is the tail of the answered request id (after a "-", at least 12 characters), still only when the request was addressed to the completing lane. Refs: PANTHEON_RULES.md A35, #1839.
- Pantheon: open Apollo chat from the tools library and keep the run planner as a separate entry. Refs: Sirsi Portfolio Manifesto §4, ADR-015.
- Apollo:
- Split wake-loop startup from the lane-bound controller so scoped store calls can be tested with two lanes in one process.

## 2026-12-22 — v0.24.220 release candidate

- Accept `claude-code` as a Claude runtime surface for thread registration.
- Refuse status or blocker changes on terminal router tasks while allowing notes and metadata edits.
- Clarify that Apollo's planner checks a plan without starting a model, and add an Open Apollo action that preserves the draft. Clarify Mercury's incomplete and historical readings while retaining the cable diagram.
- On recognized hosts, warn when the local reader reports another lane's deferring current booking; enforcement remains opt-in and reader failures fail open.
- The casebook exact-ID test now follows bounded partial-history continuations while checking the total scan work and the final resolved result. Refs: `internal/maat/casebook/casebook.go`, ADR-120.
- In human-readable output, `sirsi router pull <agent>` and successful non-queued `sirsi maat reserve` calls may show other recently live threads or active reservations with the same ID. Lookups are best-effort; when the caller's thread cannot be identified, it may appear in the thread list. This is informational and does not change exit codes.
- `verifyRouterItemReceipt` now accepts a third link: the response names a request ("your item R") that exists, was addressed to the completing agent, and whose id equals the task id. Lanes that `task add`ed a task after already answering and closing the request (SHA/SSA review tasks) could not complete it. Every other check (from-agent, dead letter, response/closed) is unchanged. Refs: PANTHEON_RULES.md A35.
- Preserve queued mutations with non-200 2xx responses or invalid HTTP 200 wire envelopes for reconciliation.
- Preserve mutation custody when a server error leaves the outcome unknown.
- Preserve an unknown mutation outcome on HTTP 3xx without forwarding to the redirect target.
- Preserve queued mutations when HTTP success carries a service error.
- These custody changes do not guarantee that later same-lane requests wait for an unknown outcome to be reconciled.
- Start the embedded Apollo page while its status probe runs.
- Keep committed Apollo content accessible while loading and offer an explicit reload after a failure on an exposed page.
- Report uncertain Apollo installation status without claiming the app is absent.
- On Unix, bounded Ma’at history requests report inability to advance a continuation. Prefix-skip and captured-record reads preserve cancellation and deadline errors; the MCP history surface still reports errors generically. Knowledge provenance query failures preserve an already-canceled context.

## 2026-12-21 — v0.24.219 release candidate

- On the M1, `thread unquarantine --thread <id>` printed "released ... status=active" and exited 0 for 101 threads owned by the M5. `SaveThreadRegistry` skips records of another host (the service refuses cross-host writes), so nothing persisted. `UnquarantineThread` now checks ownership first and, in store-wake mode, returns `thread <id> is owned by host <h>; run unquarantine on that host` (non-zero exit, no "released" line). Own-host and cloud-executor records behave as before.
- Refs: A35 (scope the check to the claim), ADR-067 (host authority)
- `sirsi router task complete --receipt` takes a fifth kind, `router:<item-id>`, for reviews whose request forbids any admission or execution, so nothing exists to point at except the verdict delivered as a router response. The router refuses unless the item exists, is from the completing agent, is delivered (a `RESPONSE:` decision, or a closed item; not a dead letter or a plain open request) and is tied to the task: it names the request converted into that task, or is addressed to the task's `commissioned_by` requester. `recheck-receipts` re-verifies these too. It proves delivery, not that the verdict is right. A router service redeploy is needed for the cloud path.
- Refs: ADR-057, owner decision 2026-11-02 "Router-checked receipt"

## 2026-12-21 — v0.24.218 release candidate

- The advisory recent-write scan tolerates unrelated ancestor timestamp changes while retaining checks for observed replacement and changes within the scanned tree; it is not an atomic snapshot.
- Git stale-branch scanning no longer fetches or prunes remote-tracking refs; missing locally recorded upstreams are warnings rather than proof of remote deletion.
- Stale-branch advisories no longer recommend force deletion, and the stale-branch cleaner refuses unverified findings, including older saved findings.
- When Trash is requested, the standard DeleteFile helper refuses permanent fallback if the platform does not support Trash. Rule-specific cleaners are outside this change.

## 2026-12-21 — v0.24.217 release candidate

- The relay's pooled HTTP/2 read client now waits 15 s (was 2 s) for a health-ping ack, so a slow or bufferbloated link no longer kills healthy connections mid-response ("http2: client connection lost"). Dead-connection detection after sleep is now about 17 s instead of 4 s.
- Correct the local Gemma commands shown by `sirsi ops` to use the supported `--task` flag for analysis and summaries.
- Corrected the Ma'at exact-evidence history fixture to resume bounded partial queries and verify counts after completion, including a forced continuation. Product history behavior is unchanged. Refs: `docs/stacklab/pantheon-pt/canon/COMPONENT_CATALOG.md` (PT-P33).
- Fleet logins and tailnet addresses move out of the public source.

## 2026-12-21 — v0.24.216 release candidate

- Tests: desktopcustody sleep fixture uses synthetic platform/boot IDs.
- test(seba): `TestFileHotspotsHandlesRealGitPaths` now clears inherited `GIT_*` env so the pre-push hook's `GIT_DIR` no longer makes the fixture commit land in the real repo and fail the gate (blocked the v0.24.216 push).
- On macOS, Seba's local HTML renderers secure an empty staging directory, clear inherited ACLs before writing, request mode 0600, and replace the final path without following existing links. The output directory must be trusted.
- Seba's generated diagram viewer uses a pinned bundled Mermaid renderer and system fonts instead of loading third-party scripts or fonts. It encodes diagram source, escapes titles and blocks external resource connections with a content security policy.
- Fixed Seba file hotspot charts for filenames containing quotes or Mermaid entity markers.
- Reject unexpected entries in secured Seba HTML staging before writing the diagram.
- Fix macOS package inventory to require the exact third-party notices bundled with the offline Seba viewer, allowing development and release package assembly to verify the complete app payload.
- Clarify that managed-hook matcher tests check literal source names, and add a representative MCP tool name without claiming runtime hook coverage.

## 2026-12-21 — v0.24.215 release candidate

- Seba's render fixtures use an isolated event sink, preventing synthetic test renders from being appended to the workstation's Stele ledger. Normal renders continue to record their events.
- Seba's HTML diagram command writes to the local `.pantheon` directory without automatically overwriting the project's public documentation. The checked-in historical page omits machine-specific system snapshots.
- Seba's knowledge diagram identifies Ma'at as the knowledge authority and Seshat as a compatibility adapter; diagram help describes the current source scope and external HTML dependencies.
- Ma'at's console can inspect an exact retained historical preflight receipt from its case detail without granting authorization or recovering a store.
- Ma'at's historical receipt command offers non-waiting read-only lock acquisition, and the TUI uses it to report a busy store without waiting for the lock.
- Historical Ma'at receipt details now distinguish a case-bound store from an unverified older or legacy store, so the Mac app does not imply custody that the case did not record.
- Mac receipt inspection uses the non-waiting read path; explicit receipt recovery remains a separate confirmed operation.
- Add a synthetic measured-finding privacy control for the Ma'at MCP historical receipt projection.
- Ma'at MCP can read a privacy-limited, non-authorizing projection of an exact retained historical preflight receipt without initializing or recovering its store.
- Ma'at's workstation knowledge endpoint rejects foreign browser origins and non-loopback Host values before reading retained knowledge, while preserving existing authenticated tailnet access.
- `sirsi maat should-defer` now reports elevated local memory pressure and exits 97 even without a reservation, instead of panicking in its text output. JSON output and reservation-based decisions retain their existing behavior.
- Ma’at’s local dashboard can inspect a case-bound historical receipt through a privacy-limited, read-only projection. It rejects stale or ambiguous case history, withholds private detail and never authorizes action.
- Ma'at's local casebook and decision history rejects requests with an untrusted Host, Origin or browser fetch context, on the workstation listener while preserving existing authenticated tailnet access.

## 2026-12-21 — v0.24.214 release candidate

- Label incomplete-output wake logs as scoring decisions and include the observed consumer PID.
- Anubis path verdicts now warn that tool-wide cleaner scope is unverified instead of presenting a cleaner command as authorized. A path verdict does not assess sibling data or configured tool scope. Help describes the bounded recent-write scan, its incomplete-traversal refusal, and the limits of a go verdict.
- Fix Anubis advisory recent-write checks to scan descendants and refuse incomplete scans, including errors, nested links and resource limits. This remains advisory and does not authenticate owner decisions or execute cleanup.
- Harden the advisory recent-write scan with bounded descriptor-relative no-follow traversal on macOS and Linux, refusing incomplete scans and detected mutations. Unsupported platforms refuse; metadata observation is not a filesystem snapshot or proof of concurrent safety.
- Add a read-only `sirsi menubar inspect` command to observe local launch agents, disabled overrides, and quarantine state. Bound launchctl output and report timeouts and cancellation without exposing command errors. Observations are non-atomic and do not prove that the interface is responsive.
- feat(maat): Show recorded disk-growth advisory measurements and evidence in native case details and the dashboard. The browser directs users to the CLI receipt when an integer cannot be represented exactly; this does not schedule scans or authorize cleanup. Refs: `docs/stacklab/pantheon-pt/canon/MAAT_DISK_GROWTH_ALERT_V1.md`, `PANTHEON_RULES.md` A1.

## 2026-12-20 — v0.24.213 release candidate

- Log incomplete consumer output in each wake lane so operators can count occurrences over time.
- Report an adopted router consumer's unobservable exit as unknown rather than successful, preserve its observation across quota transitions, and apply bounded uncertainty backoff. The active wake loop publishes before its own replacement or retirement. This does not recover its result or close the controller-death dispatch window.
- Correct the release supervisor tests to preserve the independent protected-route pin and verify current-source matching on the ordinary route. No release selector or enrollment changes. Refs: scripts/maat/release-supervisor.sh, PANTHEON_RULES.md A6.
- Bind this checkout's protected v164/v165 selector to its pinned supervisor source snapshot while ordinary releases continue to require the maintained source. Existing tags, host enrollment and signing checks remain unchanged. Refs: scripts/maat/release-supervisor.sh, PANTHEON_RULES.md A6.
- Include the protected supervisor source snapshot in the isolated menubar release-contract fixture. Refs: scripts/verify-menubar-release-contract.test.sh, PANTHEON_RULES.md A6.
- Fix fresh Ma'at executor payloads inheriting a launching provider session that can override their registered router thread. Existing dispatcher and provider-session resolution remain unchanged. Refs: PANTHEON_RULES.md, ADR-062.
- Stabilize the Apollo WebKit HTTP-error recovery test by holding the fixture in its failure state until the test explicitly requests recovery.

## 2026-12-20 — v0.24.212 release candidate

- Router usage-limit retry timing starts when the current controller observes a worker exit, reducing additional wait when a queue check is delayed. Sleep can extend the wait; restart recovery is unchanged.
- Router wake and informer workers collect a bounded output tail before scoring an exit; incomplete output is reported as uncertain, uses a separate increasing retry backoff and does not infer a provider quota or consume the no-progress quarantine budget.
- The informer's "dispatch held — consumer(s) already running on this host" log line now reads `informer <agent>` instead of `wake-loop <agent>`, so an informer hold is no longer mistaken for a second wake-loop dispatch path. Wake-loop output is unchanged.
- Every dispatch-gate log line (QUARANTINED, fabric quarantine, CPU deferral, measurement window, attended session, answer grant, spawn ceiling, ceiling-held-closed, rate-ledger warning) now uses the caller's prefix, so the informer's lines read `informer <agent>` instead of `wake-loop <agent>`. Wake-loop output is unchanged.

## 2026-12-20 — v0.24.211 release candidate

- Preserve existing matching applications when starting the Pantheon menu bar. Modern instances still use their shared local lease; older instances that do not use it may remain open and produce a second icon.
- feat(maat): Show the recorded disk-growth advisory's scope, exact measurements and evidence in terminal case details, with its read-only limits. Refs: `docs/stacklab/pantheon-pt/canon/MAAT_DISK_GROWTH_ALERT_V1.md`, `PANTHEON_RULES.md` A1.

## 2026-12-20 — v0.24.210 release candidate

- Fixed a router liveness check that could retire a live worker supervisor when its command did not contain its logical agent's model name. Worker reaping still checks PID and process start time; interactive surface command checks are unchanged.
- Fixed the relay's pooled-read "OUTCOME UNKNOWN" error text, which contained "401" and made the Ma'at runner classify a transient relay failure as a hard denial (exit 78) instead of retrying. The message no longer uses denial words; the runner's denial check is unchanged.
- test(maat): Check bounded work and progress when a time-limited MCP history query requires continuation, instead of assuming it always completes within 80 requests. Refs: `docs/stacklab/pantheon-pt/canon/MAAT_DISK_GROWTH_ALERT_V1.md`, `PANTHEON_RULES.md` A6.

## 2026-12-20 — v0.24.209 release candidate

- A one-shot worker's own finished session record no longer holds its lane: the wake loop ignores a claude/codex record whose host, pid and start time match a consumer it dispatched itself.
- `sirsi router task list <agent> --claimable` now works out the answer from the rows it already fetched plus one count, instead of asking the router once per open task (it took up to three minutes); as text it prints at most 50 rows and says how many more there are, and `--json` still lists them all.

## 2026-12-20 — v0.24.208 release candidate

- Every consumer the router starts for a lane (informer or wake loop) now runs as that lane: `SIRSI_AGENT_ID` is set to the lane's id instead of inheriting the launcher's (the informer's `ra` made `task claim-id claude-nexus` refuse), an inherited `SIRSI_THREAD_ID` is dropped unless a thread is bound, and the worker's environment keeps one entry per key. A value a lane declares in its registry `env` still wins.
- fix(registry): the standard wake instruction tells workers to list the rows they can claim (`task list --claimable`) instead of reading the whole ledger, which gets cut off, and to claim with `--ttl 30m` and renew. Workers were missing claimable work, and leases that expired used up a row's three tries. Refs: PANTHEON_RULES.md A35

## 2026-12-20 — v0.24.207 release candidate

- The shared informer now gives each worker it starts the lane's real thread id (the live wake-loop thread on this host) instead of the unreplaced `{{thread}}` text, and sets `SIRSI_THREAD_ID`, so workers can claim ledger tasks. With no live thread (or a failed lookup) it holds that lane, logs one HELD line per change and retries on the normal backstop instead of starting a worker with no identity.
- The installed Apollo app check (`sirsi apollo chat`) now uses the shared Gemma instead of the retired Qwen: it drops the pinned checkpoint, tokenizer, template and precision, keeps the code-signature check, accepts modes `plain` and `flash` (default `flash`), asks `GET /v1/models` first and sends no completion if the model is not listed, and requires an exact reply in the requested mode. The catalog engine id is now `apollo-app-gemma`; `--precision` is ignored on this route.

## 2026-12-20 — v0.24.206 release candidate

- Every place Pantheon names its default Gemma now uses one name, `sirsi/gemma-4-12B-it-abliterated-8bit`, chosen by one shared function (`internal/gemma.ResolveModel`): flag, then env, then the Mac's `gemma-model.conf` if Apollo's `/v1/models` list contains that exact id, then Apollo's shared Gemma, then the conf (Apollo down or no Gemma listed), then that name. Asking Apollo is one read-only list request that never loads a model. `--max` keeps its own conf first. The cleaner also now always protects the two shared models (the Gemma above and the Qwen) in the HuggingFace cache, whatever a Mac's conf says.
- New `scripts/maat/merge-freshness.sh <owner/repo> <pr>` warns before a merge when the base branch has gained commits since the PR's checks were created (the checks tested the PR combined with an older base). It only warns, always exits 0 for fresh or stale, and prints `cannot tell: ...` with exit 2 when GitHub gives no answer. Its offline test runs in the "Test extras" CI job.
- `sirsi-maat-run` (`scripts/maat/admitted-run.py`) now treats SIGHUP like SIGTERM/SIGINT: a closed app or dropped session stops the owned child group, writes the final `terminal.json` and releases the reservation instead of orphaning the child until the lease expires. A run started with SIGHUP already ignored (for example under `nohup`) stays ignored. SIGKILL of the runner is still not covered.
- `scripts/router-service/deploy.sh` now sets `SIRSI_ROUTER_LANE_PIN_ENFORCE=true` (owner approval, Dec 19): the router refuses a `Wait` for a pinned lane from any Mac other than its own. To turn it off, set it to `false` in that file and redeploy.
- fix(router): the informer's idle long poll is now 15 s, safely under the spool relay's 20 s header wait. At 25 s every idle poll through a relay failed, so a remote lane logged "new dispatch HELD: no attestation: Wait failed" even though the service answered. The lane-pin attestation window stays 60 s, a test ties the poll to the relay timeout, and the first good attestation now logs its line. Refs: ADR-065, PANTHEON_RULES.md A35
- Registry: `claude-nexus` opts in to the shared informer (`delivery.informer`) as the one pilot lane. Its wake loop keeps running, and nothing changes unless `sirsi router informer` is started on the M1.
- Registry: `claude-nexus` now declares `session_mode: headless`, which is how its wake loop already runs it (`claude --print`). Without it the informer pilot refuses the lane as interactive.

## 2026-12-20 — v0.24.205 release candidate

- `sirsi router task update <agent> <task> --blocked-by ""` on a row whose status is `blocked` now also moves it to `pending` in the same atomic update (no new permission: `--status pending` already did this without a lease), so the row is claimable instead of sitting blocked with no reason. An explicit `--status` wins; other statuses are unaffected; a row at its attempt limit becomes pending but stays unclaimable. The CLI prints a note when this happens and the `--blocked-by` help is corrected.
- `internal/selfupdate` bounded-probe tests no longer fail with "signal: killed" or "child.pid: no such file" on a busy Mac. Fixtures that aren't about the 200 ms budget now use the longer menubar probe budget.
- `sirsi router close <id> --result ...` now prints a stderr note when the item's sender is another agent: the sender was not told, and `sirsi router respond <id> --result ...` notifies them (it also works on an item already closed, keeping the first recorded result). No note with `--quiet`/`--json`, an empty result, a self-sent item, or a `RESPONSE: ` item. Close's stdout and exit code are unchanged; its help text now says it is audit-only.
- The spool relay's lane worker now retries one held outbox item per pass and rescans `req/` before the next, instead of draining the whole held outbox first. A long run of held messages no longer delays fresh requests from the same lane. Order, frontier stop and backoff are unchanged (salvaged from closed draft #1378).
- The relay self-refresh half-written-install test no longer races a writer goroutine against the check interval, so it stops failing on loaded CI runners. It now feeds a changing file identity to the watch directly, then proves the same watch does act once the file holds still.
- Two timing-sensitive tests no longer fail on loaded runners: the default-off wake-loop test now waits for the loop's first pass over the empty inbox before sending its item (it used to sleep 150 ms), and the `router_wait` empty-inbox test asserts it asks for a zero deadline (one poll, no waiting) instead of bounding wall-clock time. Test-only apart from an unexported var in `internal/mcp/router_wait.go` naming the facade call; no behavior change.
- The scheduled liveness watch and the router's gemma-liveness duty now ask the local model service only `GET /health`, which loads nothing. Before, every 15-minute check sent a real chat completion, so the service reloaded about 13 GB each time after unloading an idle model. "No model loaded" is now a healthy state, and a service that does not answer is still reported. The old generation check is available on request as `sirsi liveness-watch run --probe-generation`.
- `internal/ka` tests no longer read the host's launchd. Package run time drops from 44s to under 1s, and the tests no longer fail when the engine job's arguments are briefly unreadable.
- `TestInformerExitCleanupSparesSuccessorMarker` keeps its consumer alive until the test releases it, instead of `sleep 1`. Under `-race` or load `lane.pass` outlasted the consumer, whose exit cleanup correctly removed its own marker before the first check read it ("marker names 0"). No product change.
- `AGENTS.md` tells Codex lanes that GitHub is unreachable from their sandbox, and where the local copies of open pull requests and history are.

## 2026-12-20 — v0.24.204 release candidate

- `router task complete` is now idempotent: retrying a completion that already committed (reply lost) with the same receipt succeeds instead of reporting "lease token invalid", which invited retries that burned attempts.
- `sirsi router doctor` reports wake LaunchAgent plists that predate the current template (missing PATH, ThrottleInterval, error log, KeepAlive or the wake-loop argv). Report-only: it never rewrites or restarts a lane.
- `scripts/fleet/gh` now prints its read-only PR copy hint (stderr only) whenever `gh` fails inside a Codex sandbox (`CODEX_SANDBOX` set, or the network flag); `scripts/maat/fabric-run.sh` bounds the SSH origin reservation label to the Ma'at 128-character cap (prefix + id head + 12 hex of sha256) so a long router item id is no longer refused; short ids and the remote `--work` are unchanged.
- Thread-registry save now attempts every changed row even when one loses its compare-and-swap fence, then reports the lost fence, instead of persisting an arbitrary prefix and dropping the rest.
- Peer relay repair opens a router item only when a repair did not work (the attempt failed, or the beacon is still silent 5 minutes after a repair that reported success). A repair that worked is only logged and shown in `router peer-status`. The item can never close itself because the duty is a headless worker, so the closing path and its "closes itself" promise are gone. At most one item per outage.
- Supervisor duties with a cadence equal to the tick (the 1 minute peer repair) are no longer skipped on about every other pass for a few milliseconds of wake jitter; a 5 second slack on the cadence check brings the repair to about 3 to 4 minutes of silence instead of about 5.
- `TestDarwinKill_ForcesAfterGraceWhenSigtermIgnored` waits for the shell to install its SIGTERM trap before calling Kill, removing a load-dependent race.
- CLI integration tests bound a hung subprocess at 6x their nominal budget instead of failing on a loaded host (TestHorusStats, TestDeityCommands and the other runSirsi callers assert on output, not startup speed).
- `SuspendThread`, `ResumeThread` and `CompactTerminalThreads` now redo on a lost lifecycle fence (bounded, like the reap passes) instead of failing the caller on the first lost compare-and-swap.
- Lane escalation no longer pages the owner that a lane is stopped when a live watcher process (`<agent>-watcher`) is running it, even if the thread registry shows no fresh record (third suppression guard, watcher-process liveness).
- `router doctor` and the wake pass no longer report consumer-delivered lanes (wake.mechanism none with a declared consumer.command) as "wake disabled" or mark their items wake-unavailable; the declaration is reported as the normal delivery path.
- `sirsi router doctor` lists result bodies that closed more than 3 items in 24h and how many of those items the body never names (informational candidate list, not counted as an issue).

## 2026-12-20 — v0.24.203 release candidate

- Fix the CI runner wedge check blaming the local runner when GitHub's Actions status page cannot be read: an unreadable page now gives no verdict (`RunnerStateUnknown`) instead of "operational", so a GitHub outage is no longer reported as a wedged local runner. Refs: A35.
- Codex review lanes run in a sandbox with no network, so every `gh` call fails with Forbidden and overnight on 2026-12-20 reviews stopped. A new Horus duty, every 5 minutes and only on a Mac that hosts a Codex lane's wake loop, writes read-only copies of open PRs to `~/.sirsi/pr-readback/<repo>/` (`<n>.json`, `<n>-<headsha>.diff`, `UPDATED`, and `latest-release.json` for sirsi-pantheon) for sirsi-pantheon, compasspoint and compasspoint-app. An idle pass costs one list call per repo; a PR's json is refetched only when its `updatedAt` or head changed or checks are still running, and one diff is fetched per head, pinned to the listed shas (`gh api .../compare/<base>...<head>` with the diff Accept header) so a push between calls can never leave a diff named for a commit it does not hold. A pass is bounded to 45 s and resumes next time. A failed call keeps the old files and `UPDATED` and logs one line. Merged and closed PRs keep their final json and diffs for 14 days; only this duty's exact file names in its own folder are ever deleted, and symlinks are never followed. It uses only `$HOME/.sirsi/fleet-bin/gh` with `GH_TOKEN`/`GITHUB_TOKEN` removed, writes folders 0700 and files 0600, and never logs or sends PR content. `SIRSI_PR_READBACK=0` turns it off. The `fleet-bin/gh` wrapper also prints one line naming the folder when it fails inside the Codex sandbox (`CODEX_SANDBOX_NETWORK_DISABLED=1`).
- Refs: `internal/router/prreadback.go`, `scripts/fleet/gh`
- Menubar and ledger fabric facts compare lane state against the shared `routerstore.Lane*` constants instead of copied string literals, so renaming a state can no longer silently blank the menubar idle count and warning rows.
- Liveness watch no longer reports an owner-quarantined gemma broker as a failed restore (which blamed memory pressure): the `~/.sirsi/gemma-quarantine` marker now suppresses the down finding even when the plist is still installed.
- On 2026-12-19 the M1's relay was down for 26 minutes and nothing noticed but the agents it cut off. Horus gains a `peer-relay-heal` duty (once a minute, whole pass bounded to 45 s, inert until wired). Each Mac's resident Horus already heartbeats its own `horus-supervisor` thread through its own relay every 60 s; when a peer's `last_seen_at` value has not changed for 3 minutes of this Mac's own monotonic clock (so clock skew cannot fake or hide silence), one elected peer runs, over ssh, `/usr/local/libexec/sirsi-pantheon/sirsi router relay guard --once` on it. The guard does nothing when the relay is healthy, so a false alarm costs one ssh call.
- Knowing which Mac is which: the registry names the Macs but a thread row carries only a self-asserted host string (the M5's hostname is literally `Mac`) and the Mac's machine id. This repository is public, so a machine id is never stored or printed: only its fingerprint (hex SHA-256 of `sirsi-peer-v1:` plus the upper-cased id) is, and ids are fingerprinted at compare time. A Mac recognizes itself by that fingerprint when the registry knows it (`machine_id_sha256` in `machines.json`, with the three admitted Macs' fingerprints built in), else by an `hw.model` that exactly one registered Mac has; each supervisor row is placed by machine-id fingerprint, else by host name, and a name is refused when the registry knows a different id for that Mac. Anything unknown or contradictory means no action and one log line, never a guess. When `machines.json` cannot be read (an app-bundle Horus with no checkout) the built-in table is used.
- Guards against false alarms: nothing is judged when this Mac's own read of the cloud fails (outage, redeploy, no internet), and that blind time does not count as silence; a peer must have been seen beating since this process started; retired machines (`"retired": true` in `machines.json`) are skipped; the lowest-sorted live peer acts first and each lower-ranked peer waits a further 3 minutes, so a failing elected peer is followed by the next; at most one attempt per peer per 15 minutes and three real attempts per hour. The guard's own hold is honored through its exit code (11). An ssh connect failure (exit 255: asleep, traveling, off the network) is logged and never raised. Exit codes 0 (healthy), 11 (held) and anything unexpected are logged; 10 (repaired), 12 (failed), 13 (cannot act) and a request this Mac could not even make (ssh missing, key refused) open one item to `ra` per outage, deduplicated by peer and outage start, and the item is closed with a final line when the peer beats again. The guard's `state` and `action` are logged.
- The ssh call needs no checkout: absolute `/usr/bin/ssh`, argv only, stdin closed, `-F /dev/null`, key only, the strict pinned host keys and aliases of `scripts/maat/fabric-run.sh`, and a fixed in-code map of machine to login and addresses (tailnet address first; the `.local` name only after an ssh connect failure, inside the same 45 s budget). The remote command is a constant; the guard's one JSON line is capped at 4 KiB, parsed strictly and only logged. No new credential, port, permission or sudoers rule. `SIRSI_PEER_HEAL=0` turns the duty off.
- `sirsi router peer-status [--json]` is the read-only view: which Mac this one is and why, each registered Mac's supervisor row and last beacon, and whether this Mac would repair it, from the duty's last recorded pass (`logs/peer-heal-state.json`). It runs no ssh and changes nothing.
- Refs: PANTHEON_RULES.md A32, A35, ADR-065
- On 2026-12-19 `ai.sirsi.router.relay` was booted out on the M1 and a bootstrap that raced the asynchronous bootout failed, leaving it unloaded for 26 minutes; KeepAlive does nothing for a job that is not loaded. The new daemon `ai.sirsi.router.relay-guard` (`sirsi router relay guard`, KeepAlive, RunAtLoad, ProcessType Standard) checks launchd every 5 s and depends on nothing the relay provides. It bootstraps a relay that is unloaded on two consecutive checks (retries forever with a 30 s cap; success needs a pid on a later check) and kickstarts one that is loaded without a pid for over a minute. It also kickstarts a frozen relay on an "unclaimed window": the time of the polls that see a request at least 5 s old in some `req/` (a healthy relay claims within about 150 ms) is added up across different files, so clients that withdraw at 30 s and retry cannot hide a freeze; any activity (a change in the newest `inflight/`, `outbox/` or `res/` modification time in any lane) resets it, a gap of over 30 s between the guard's own polls adds nothing and starts a 60 s grace, 45 s over at least 5 polls is stalled (150 s if claimed work sat in any `inflight/` at a counting poll: above two 25 s forward timeouts plus 30 s, so a slow cloud that keeps claiming is never restarted), at most one restart per 5 minutes, files of a window that earned a restart never count again, and after two restarts with no activity it stops and reports "restarts did not help". Slow cloud, no internet, an idle Mac, a wedged lane beside working lanes and a healthy relay under constant traffic cause no restart. A missing or invalid plist is restored from a root-only last-known-good copy (0700 directory, 0600 file, refreshed after 10 healthy minutes, never over a valid plist that merely differs); the plist's token is never logged, hashed or put in argv or env. The plist's `--spool` may be `/var/sirsipantheon/relay` or `/private/var/sirsipantheon/relay` (the Studio's) and a missing `ProcessType` is valid. The guard's log and status go to the root-owned `/var/log/sirsi-relay-guard/` (checked for owner and mode before every write), not `/var/sirsipantheon`, which `_sirsipantheon` owns. A root-owned `hold` file pauses the guard for at most 30 minutes; the installer's relay lifecycle lock also pauses it. `guard install` installs or refreshes the daemon (replacing a running guard), `guard hold` writes the hold, and `guard --once` makes one bounded evaluation and repair for a remote caller (one JSON line; exit 0 healthy, 10 repaired, 11 held, 12 failed, 13 cannot act; re-executes through `sudo -n` when not root; also acts on the resident guard's own stalled window). `sirsi router doctor` now warns when the system relay's spawn type is background or the guard is not loaded. The relay plist template stays ProcessType Standard (now asserted by a test). The pkg has no postinstall script, so install is the root command `guard install`; see docs/router-service/RUNBOOK.md.
- Refs: PANTHEON_RULES.md A35, ADR-062, docs/router-service/RUNBOOK.md
- Field report 2026-12-19: `sirsi maat release <id>` run as `mercury` released a live
  reservation held by `claude-inference`, because a script took the first `"id"` in a
  timed-out `reserve --queue --wait` result, and that was the other lane's `conflict`.
  Nothing refused it: the service never asked who was calling.
- Service (`internal/routerstore/maatholder.go`, called from `serve.go`).
- Operator override.
- JSON.
- Rollout.
- When the child finished, `admitted-run.py` read its reservation back exactly once, and a transient transport error on that one read raised `Child completion admission readback unavailable` — so a job that had succeeded was reported as exit 78. On 2026-12-19 this discarded release v0.24.202, already built, signed and notarized: the M1's relay stalled about 30 s while the lease still had 206 s of proven time left (`proven_lease_remaining_sec` 206.764, `transport_retries` 2). The wrapper now repeats that same read, only on a transient error, with the existing 1, 2, 4, 8 s backoff, until it succeeds or the earliest of 60 s after the child finished, the overall `--timeout` deadline, and the proven lease deadline passes; each lookup's own timeout is capped at that bound. Only the read repeats — never a mutation, never the child, and no renewal is sent. A read that succeeds but shows the lease gone or changed still fails at once, and a bound that passes keeps today's exit 78 and message. The child's process group is stopped and reaped before any waiting, so stray descendants never run on during the retry window (cleanup that cannot be confirmed still ends the run as cleanup debt without waiting). `terminal.json` gains one additive field, `completion_read_retries`, written only when a completion read was repeated. `release-supervisor.sh`'s `supervisor_sha` follows the new source hash, as in #1708.
- Refs: PANTHEON_RULES.md A35 (scope the check to the claim), scripts/maat/admitted-run.py `retry_completion_read`
- Add `sirsi anubis verdict {weigh,record,patterns,learn}` and `internal/verdict` (ADR-121). Anubis weighs each path against a fixed floor, then against learned authority. The floor covers protected paths, personal folders, the never list, 24-hour recent writes, git-tracked files and open files. Learned authority is per-pattern verdicts from the owner (weight 10) and owning lanes or apps (weight 1), authorized at 0.90 confidence or 0.98 for sensitive paths. It names the tool's own clean command (go, npm, pnpm, brew) and defers while that tool is busy. `learn` records home-folder growth between runs. Nothing in this change deletes anything. Refs: PANTHEON_RULES.md A1/A11/A16/A21/A35, docs/ADR-121-ANUBIS-LEARNED-AUTHORITY.md, docs/user-guides/anubis-verdict.md.
- On 2026-12-19 `codex-compasspoint-contract` held 26 open items, all acknowledged, and no claimable ledger task, so every wake saw "nothing claimable", scored NO PROGRESS and backed off up to 32 minutes. The wake loop now converts the oldest acknowledged items to pending tasks when the lane has no claimable or leased task, no consumer running, and a consumer that can claim tasks (not one-pass, not attended). Only items acknowledged at least 2 hours ago qualify; at most 3 convert per pass and at most one pass runs per 15 minutes. It uses the existing atomic `ConvertItemToTask` (item closes, task with the same id is added) as the lane itself on its own item and ledger, so no `close:any` is needed and no permission is widened. Items for `owner`, unacknowledged items and items with a dependency are never touched. An item whose task already exists is treated as represented and not retried. Detection reuses the inbox and task load the loop already reads each tick: zero extra reads, one store open only on a pass that converts. Not done: reporting `blocked_by` names that point at a lane with no matching work, because no machine-readable `blocked_by` convention exists yet (a text guess was ruled out).
- Refs: PANTHEON_RULES.md A36, A35, `internal/router/ackedconvert.go`

## 2026-12-19 — v0.24.202 release candidate

- Release v0.24.201 was burned because `release.yml` requires `~/.local/bin/sirsi-maat-run` to be byte-identical to `scripts/maat/admitted-run.py`, and that was only discovered after tagging. `scripts/release-prime-modcache.sh <commit>` now fails first, before any priming, when the installed supervisor is missing, not executable, or differs from `<commit>:scripts/maat/admitted-run.py` (compared against the commit, not the working tree). The message names the fix: install that file as `~/.local/bin/sirsi-maat-run` (0700) on every Mac. The check is read-only and installs nothing. `scripts/release-modcache.test.sh` covers missing, non-executable, differing and matching, in a temporary HOME.
- Refs: PANTHEON_RULES.md A35, docs/RELEASE_SIGNING.md

## 2026-12-19 — v0.24.201 release candidate

- Fleet board no longer shows a lane WORKING because someone filed or edited a pending/blocked row on it.
- A stall kill or a watcher stop could reach a stranger's process group after a pid was reused. `terminateConsumer` now takes `owned` (a child this process forked and has not reaped, `run.done != nil`). For an adopted consumer nothing is sent unless the pid is alive and its start time is readable and equals the one recorded in the marker (an empty recorded start, an unknown state or an unreadable start all refuse with an error); the recorded start is the baseline for the SIGKILL at the end of the grace, never a re-read one, and a leader whose state is unknown withholds the SIGKILL and logs. A leader that is gone or defunct while the group is still non-empty still gets it. An owned child needs no start time, so the rollback in `admitConsumer` (which waits on `run.done`) can no longer hang on an unreadable one. A refused kill is no longer reported as "terminated": the thread record and the log say `NOT terminated (<reason>)`.
- `sirsi thread close/suspend/discover` stopped any pid found in `/tmp/sirsi-router-watch-<thread>.pid` with SIGTERM. It now reads only a regular, non-symlink pidfile owned by the current user, and signals only a pid above 1 (not itself) that runs as the current user and whose command line is `watch-router --thread <this exact id>` (new `router.PIDCommandOf` over the existing command prober); otherwise nothing is sent and the stale pidfile is removed. On Windows only the command-line and regular-file checks apply.
- Refs: PANTHEON_RULES.md A35 (scope the check to the claim), ADR-022
- Finished v0.24.163/164/165 release-recovery code.
- When the router's answer to `admitted-run.py`'s reservation release was lost, the wrapper read the reservation back and treated any terminal row (`released`, `expired`, `invalidated`, `done`) as a successful release, without looking at the row's recorded `exit_code`. A reservation that had expired or been settled by something else therefore passed as settled with a canonical exit code that was never checked. A readback now counts as verified only when the row is `released` and its `exit_code` equals the one we sent. Any other terminal row still ends the retry loop (the reservation is over, no further mutation is sent) and does not change the run's own exit code or raise a failure, but `terminal.json` now says so with two additive fields: `canonical_exit_code_verified: false` and `canonical_exit_code_unverified_reason`. A row with no `exit_code` (an older installed CLI) is reported as unverified, not as a mismatch. When no exit code was sent, nothing is claimed. A normal release writes neither field. Nothing reads the new fields yet; `sirsi router ledger` still reads only `admission` from `terminal.json`.
- Refs: PANTHEON_RULES.md A35 (scope the check to the claim), internal/maat/schedule/reservation.go `ReleaseExit`
- When a lane is served by both the old wake loop and the new informer, they must never run two consumers. The wake loop now spawns through `admitConsumer` (per-agent flock, adopt-or-spawn, fail-closed marker publish) instead of calling `dispatchConsumer` and writing the marker unlocked; an adopted live consumer is tracked with unknown depth (scored as progress, never fruitless) and is not recorded in the rate ledger, and a lock or marker-publish failure takes the existing start-failure backoff. The consumer marker is written atomically (temp file + rename), and the exit cleanup of both dispatchers now takes the admission lock and removes the marker only if it still names that run (pid and start), so a finished run can no longer delete a successor's marker and permit a duplicate.
- `ListenNotify` now opens the FIFO synchronously and returns the error, refuses a non-FIFO at the path (EOF from a regular file spun a goroutine at 100% CPU), and closes the channel after a run of persistent read errors. The informer no longer ends a lane when its event channel closes or its subscribe fails: it logs and stays on the periodic backstop (a remote lane's authority stays unattested, which holds dispatch).
- Over a remote store, `ListenNotifyAttested` no longer hammers the service while an inbox is non-empty: `Wait` answers "woke" at once in that case, so consecutive wakes are now paced 2s, 4s, 8s, 16s, capped at 20s (a not-woke answer or an error resets it; ctx cancel interrupts the wait). The first pulse is still immediate, the lane-pin attestation is still reported on every `Wait` and stays inside its 60s freshness window (worst gap = 20s cap + a full 25s long-poll + one round trip = 45s + RTT), and a new item arriving on an already non-empty inbox is seen up to 20s later.
- The consumer exit cleanup now opens the admission lock without `O_CREATE` (`lockExistingConsumerAdmission`; a missing lock file means nothing to release), so it can never recreate a file inside a router root that is being removed — that recreation made a concurrent `RemoveAll` fail with "directory not empty" on a loaded CI runner.
- The hourly spawn ceiling no longer fails open: only a missing ledger counts as zero. An unreadable file, a read that stopped early, or a malformed line holds the gate closed with a logged reason and never compacts or removes the file. A permanently corrupt ledger recovers without a human by mtime: every append refreshes it, so a file untouched for a whole window holds no entry inside it and is moved aside to `<ledger>.corrupt`.
- Refs: ADR-065, PANTHEON_RULES.md A35, #636

## 2026-12-19 — v0.24.200 release candidate

- Release run 50519452349 (v0.24.199) failed because `~/go/pkg/mod` on the M1 had been emptied and the cache-only release job (correctly) could not fetch the private `sirsi-inference` module. The M1 build job now sets `GOMODCACHE` to `~/.sirsi/release-modcache`, checks the private modules there (and against `go.sum`) before the draft is reserved, and `scripts/release-prime-modcache.sh <ref>` fills it with the releaser's normal git credentials before tagging (called from `scripts/release-train.sh` on the M1). The job still never holds private-SDK credentials.
- Refs: docs/RELEASE_SIGNING.md, PANTHEON_RULES.md A17, A35

## 2026-12-19 — v0.24.199 release candidate

- test: `TestOwnedUpdaterUnconfirmedCleanupReturnsBoundedUnknownAndLeavesReplayDebt` no longer flakes.
- The router answered every `MaatReserve` / multi-reserve validation error (resource, holder, regime, start, est_end, a resource listed twice) and "duplicate reservation id" with HTTP 500 and logged nothing, so a client mistake looked like a server fault with no reason in the log. Validation now answers 400 and a duplicate id answers 409 (`ErrReservationRefused`); message text is unchanged, so older clients print the same line. The last 500 branch of `writeCallErr` now logs `method` and the error text, with postgres URLs, `host=`/`password=` pairs, `tcp ...` socket addresses and IPs redacted. A lost answer from `sirsi maat reserve` still creates a second row (unchanged).
- Refs: ADR-120, commit 8aa15305 (typed refusals for Heartbeat/Extend/Release/Invalidate)
- maat: `sirsi maat build-rules` — the three build rules, warn only.
- maat: daily `build-rules` Horus duty — the build rules now cover every repo under the dev folder.

## 2026-12-19 — v0.24.198 release candidate

- router: the informer can run over the router service, only for a lane the service attests is pinned to this Mac with enforcement on (rs-37 part B, PR 4 of 6).
- router: token rotation now ends with `sirsi thread adopt`, and `sirsi router doctor` flags a token with no adopted machine id (task rotation-readopts-machine-id-20261219).

## 2026-12-19 — v0.24.197 release candidate

- perf(relay): large relay responses are gzip-compressed before they are written to the spool
- The relay wrote 23 MB/min on the M5, almost all of it `res/<id>.json` files for list reads
  (thread lists, task lists, inbox). `Relay.publish` now compresses the response body (stdlib gzip,
  BestSpeed) before it is base64-encoded, when the request carried the new `gzip` mark, the body is
  over 32 KB and the result is smaller. The file stays a normal JSON envelope with an optional
  `body_gzip` field; `read` is still the first key, so the sweep is unchanged. Measured on live data:
  4.9x on a task list, 7.2x on a thread list. Negotiated both ways: an old client never sends the mark,
  and an old relay never sets the field. Responses built outside a forward (recovered in-flight,
  queued-for-retry) carry no mark and stay plain. The client decompresses with the existing 64 MiB
  response limit; corrupt, truncated or oversized data is the usual OUTCOME UNKNOWN "malformed" error.
  Kill switch: `SIRSI_RELAY_GZIP=0` in the relay's environment. The signed request, nonce and what
  reaches the service are unchanged.
- Refs: ADR-062, ADR-069, PANTHEON_RULES.md A35

## 2026-12-19 — v0.24.196 release candidate

- Session starts no longer list the whole thread history (~10 MB per call over the relay). Three reads narrowed, none changing an outcome: (1) any process that mints a session under an inherited env thread (`sirsi mcp`, `router pull`, `router ledger`, every CLI call in a Claude session) looked up its own registered thread with a full ListThreads; it only accepts live rows, so it now reads ListNonTerminalThreads (full read only against a service that predates it). (2) Unpinned `thread register`, `thread ensure`, the census and the wake loop's first registration read the live rows: the session/PID reuse scans never adopt a terminal row. (3) `thread discover` reads live rows plus rows seen within `TerminalRetention`. The terminal-record compaction that every unpinned registration used to run (rows older than 3 days, this host's, same predicate and retirement fences) now runs once a day as the `thread-compaction` supervisor duty, so aged terminal rows can linger up to a day longer than before and never leave sooner.

## 2026-12-19 — v0.24.195 release candidate

- The Horus supervisor writes far less to disk through the relay (the relay was averaging 7.5 MB/min on the M1, mostly responses to `horus-supervisor`). The 60 s work-board tick now keeps its last item read and asks only for items closed since a cursor (trailing the newest close the service returned by 10 min, full re-read every 30 min, on restart, or when an item it held open disappears) instead of re-reading 8 days of rows (~2.5 MB per tick), and reuses the registry read it already made (one `ListNonTerminalThreads` fewer per tick, ~0.7 MB). The 10-minute lane-escalation pass reads open tasks only through a new read-only `ListOpenTasks` store method instead of the whole task ledger (~22 MB per pass); a service that predates it falls back to the full read on "no such store method" only. Escalations, wakes and board contents are unchanged.

## 2026-12-19 — v0.24.194 release candidate

- `sirsi thread reconcile` (the SessionStart hook) no longer lists the whole thread history (~10 MB per call over the relay). A new read-only store method, `ListThreadsSince`, returns every live row plus closed/reaped rows last seen inside `ReconcileReapedLookback` (24 h), which is all reconcile reads. A service that predates the method falls back to the full read on the unknown-method error only. Same lane scope as `ListNonTerminalThreads` (own agents only; observers do not get it).

## 2026-12-19 — v0.24.193 release candidate

- Spool relay idles at a 1 s full-pass backstop.
- fix(router): an idle wake loop reads the live thread list once per five minutes, not once a minute — the attended probe behind its published hold label is memoized (dispatch gates still read live).
- Router M1 floor passes on all three hosts.

## 2026-12-18 — v0.24.192 release candidate

- Router M1 results updated.
- The relay dialed fresh (DNS+TCP+TLS) for every forward, 31–43 ms of each call
  (measured 2026-12-18 on M1, Studio, M5). Pure reads that return promptly now go
  through a second, pooled client built by the same constructor path (same proxy,
  same TLS pin, same redirect refusal; a malformed pin still refuses to start).
  Mutations, `Wait` and `MaatRead` keep the fresh-dial client unchanged (rs-30).
- Dead versus slow. The service accepts each signed nonce once and the relay cannot
  re-sign, so a read is never resent after a timeout: a slow service has the request.
- Dead connections are found by HTTP/2 health pings (`SendPingTimeout`/`PingTimeout`
  2 s each, about 4 s to detect), not a short header wait. The pooled client keeps the
  fresh client's 20 s header wait, so a slow read behaves as it does today.
- A pooled read that fails on a lost connection (reset, closed, ping timeout) is
  retried once on the fresh client. Header/client timeouts are not retried.
- If that retry returns 401 (or fails), the first copy may have been received, so the
  lane gets the read-failed response (502, outcome unknown) and retries with a new
  signature. A 401 on the first attempt passes through unchanged.
- Idle connections are also dropped when the wall clock moved more than 5 s (or
  backwards) since the last pooled use; idle timeout 5 s, at most 4 idle per host.
  A non-HTTP/2 connection has no pings and relies on this rule alone.
- The pooled attempt and its retry share one client-timeout deadline. A dial-phase
  failure still takes the existing rs-30 re-dial, which is bounded by the fresh
  client's own timeout, so the worst case is not a hard 25 s overall.
- `LedgerSchemaVersion` moved to the pure reads (a read-only constant: Postgres returns
  the version verified at open, SQLite reads `PRAGMA user_version` on a `mode=ro`
  handle), so `router probe floor` measures the pooled path. Side effect: during a
  service outage it now fails at once (503, not queued) instead of being queued.
- `SIRSI_RELAY_REUSE=0` in the relay's environment restores fresh dials for everything
  (read once at start).
- Refs: rs-30 (#742), ADR-062.

## 2026-12-18 — v0.24.191 release candidate

- Short-lived thread commands no longer list the whole thread history (~7 MB, ~10 MB on the spool) on every run. A pinned `thread register --thread`, `setThreadFields`, the wake-loop read-back, `thread suspend`, the Gemma worker role check and `resolveCurrentAgent`/`resolveSelfThreadID` read one row or the live registry. The dead-PID and stray reapers, the stale-thread heal, the quarantine sweep, wake adoption and the resident-consumer check read the live registry and save only the rows they changed (`saveSweptRows`; a live-only registry is still refused by `SaveThreadRegistry`). `thread reconcile` drops from 3 whole-history reads to 1, the one it needs to mint successors from `reaped` rows. Unpinned register (compaction), prune, menubar prune and `thread discover` keep their full read. If the live set is empty the sweeps fall back to the full read so the one-time legacy import is unchanged. No new Store method.

## 2026-12-18 — v0.24.190 release candidate

- `sirsi thread list` (without `--all`) now reads only the non-terminal thread registry (`LoadLiveThreadRegistry`) instead of the full ~7 MB history; the menu bar polls it. `--all` still reads everything. Output is unchanged: terminal rows were already dropped, and both reads exclude `pruned` rows. `thread discover` is left on the full read (it imports legacy records as a side effect).
- `sirsi setup` menubar install now points the LaunchAgent at the installer-owned `/Applications/Pantheon.app/Contents/MacOS/sirsi-menubar` when it exists and is executable, and no longer writes a second `~/Applications/Sirsi Menubar.app` copy. Without it, the old `~/Applications` bundle behaviour is unchanged. Existing bundles are never deleted.

  Refs: ADR-062, A35

## 2026-12-18 — v0.24.189 release candidate

- Relay: one lane's directory event no longer rescans every lane's `req/`.
- Horus supervisor relay traffic cut
- After the v0.24.188 .pkg replaced the binary, the resident Horus supervisor kept running the old inode for 21 hours until a manual `launchctl kickstart -k`. Each tick it now reuses the wake loop's image identity watch (`router.WatchOwnExecutable`, over `wakeimage.go`). When the installed executable was replaced it finishes the current tick, logs one line, and exits 0; the LaunchAgent's `KeepAlive=true` relaunches it on the new image. An unidentifiable image or an unreadable path never triggers a yield.
- Refs: #1669 (wake-loop image yield), PANTHEON_RULES A27

## 2026-12-18 — v0.24.188 release candidate

- docs(router): spool wake rerun on v0.24.187.
- fix(router): relay sweep reclaims abandoned responses to pure reads.
- perf(router): periodic thread readers stop fetching the full thread history.
- Clarified that router task yield refunds are bounded and a successful yield can leave a task blocked at its retry ceiling; use `router task why` to inspect the resulting state.
- Router wake loop: an installed-executable replacement now waits for a finished-but-unscored consumer exit to be reconciled (after a task-ledger outage recovers) before the retired controller yields, instead of handing off with the exit unscored. Adds actual-loop tests for dispatch, exit scoring and stall handling through a simulated task-read outage (re-lands codex-pantheon's #1585 on current main; the unknown-queue dispatch/score/stall gates already on main are kept).

## 2026-12-18 — v0.24.187 release candidate

- `Wait` on the Postgres-backed cloud router now re-checks the inbox every 250 ms instead of 30 s, because a Send handled by another Cloud Run instance never wakes an in-process waiter. Same-instance wakes are unchanged; SQLite keeps the 30 s safety tick. This was the W2 p95 ~2.4 s tail (task `ra-spool-wake-on-arrival-20261210`).
- The supervisor no longer wakes a lane that already has a live consumer loop. `SuperviseOnce` invoked the wake adapter for every idle lane with work, and for a launch-agent lane that is `launchctl kickstart -k`, which KILLS a running wake loop and wipes its in-memory back-off, no-progress count and drain trial. On 2026-12-17 (M1, `claude-finalwishes-m1`) that meant 13 loop starts in one day against 1 to 4 on other lanes. It now uses the same armed test as `WakePass` (one shared helper: fresh, non-terminal, non-quarantined, inbox-consuming thread whose process is not provably gone) and, for an armed lane, neither invokes the adapter nor claims a wake event, so no lease attempt is burned toward `terminal_failed`. Lanes with no loop, a stale heartbeat, a dead pid or a watch-only loop are woken as before, still with `-k`. Task `supervisor-kills-live-wake-loop-20261217`.
- router
- A lane now learns when a held write was refused. When the relay parks a held mutation as REJECTED (the service's 60 s signature window passed during an outage), it remembers a short notice per lane (newest 20, dropped after 24 h, in memory only) and attaches that lane's own notices to every response it publishes to it, as an optional `undelivered` field that old clients ignore. `sirsi router pull`, `send` and `task list` print one warning per process to stderr (piped or not; `SIRSI_UNDELIVERED_NOTICE=0` silences it for machine callers) and never in stdout or `--json` output: "N message(s) from this lane were NOT delivered ... Check, then send again." Notification only: the relay still does not re-sign, re-send or open `failed/` to lanes. Recipient and title are stripped of control characters and cut to 120 characters. Part of task `ra/ra-outbox-delivery-after-long-outage-20261217`; does not complete it. Refs: ADR-069 §8.
- `sirsi router relay serve` now notices when its installed executable is replaced, drains admitted requests (no cancel, no replay of unknown outcomes), and exits non-zero so launchd starts the new image; before this a package install left the old relay (and its uncapped logs) running until reboot. It acts only on a stable, regular, executable file owned by root or the relay's uid and not group/other-writable, keeps serving and waits 5 minutes before another drain attempt if the drain is refused, and `SIRSI_RELAY_REFRESH=0` turns it off. Relays older than this still need one restart. Source-qualified only until a release containing it is installed. Refs: `docs/stacklab/pantheon-pt/canon/ROOT_RELAY_REFRESH.md`.
- The spool relay no longer calls a refused held request "delivered". A request held in `outbox/` during an outage is re-sent when the service returns, but its signature is only good for 60 s, so after a longer outage the service answers 401 and the relay deleted the envelope with a "delivered on retry" log line (measured: about 128,600 such answers since October; 45 `SendGuarded` and 77 `MaatMutate` among them, after the client had been told "held durably and will deliver"). Only a 2xx now counts as delivered. Any other answer keeps the envelope in `failed/` and logs `relay: held request REJECTED on retry — NOT delivered, kept in failed custody` at ERROR; later held items still drain in order. A held item that fails after send, or a 502, is handled exactly as before.
- Pure reads (every read-only `Store` method, listed in `internal/routerstore/spool_reads.go`) are no longer queued when the service cannot be reached: the lane gets an immediate 503 (not reached, not queued, safe to retry) and nothing is left in `outbox/`, `inflight/` or `failed/`. Reads already sitting in `outbox/` from an older relay are discarded on the next drain with one summary log line. A test fails when a new `Store` method is in neither list.
- The `QUEUED_FOR_RETRY` text now says what is true: it is delivered only if the service returns within about a minute, otherwise it is refused and kept in `failed/` on this host, not delivered. ADR-069 records the remaining gap: delivery after a longer outage is still not provided, because the lane's signature expires. Refs: ADR-069, `docs/stacklab/pantheon-pt/canon/RELAY_REDIRECT_NO_REPLAY_R1_20261025.md`.
- The spool relay now keeps each lane's "NOT delivered" notices on disk (`failed/.undelivered-notices`, relay-private, notice fields only) and reloads them at startup, so a relay restart no longer forgets that a held message was refused and the lane's automatic late re-send still happens. The file is untrusted on load: unsafe, corrupt, oversized, stale or excess entries are dropped and logged, and never stop the relay.
- A message the relay held through an outage longer than 60 s is now delivered late instead of only warned about. When a `SendGuarded` gets `QUEUED_FOR_RETRY`, the lane client keeps its own copy of the request arguments (never a signature, session or token) in `~/.sirsi/held-sends/<agent>/` (0700 directory, 0600 file). If a later relay notice reports that id refused with 401, `sirsi router pull`, `send` and `task list` re-send the copy once, as the same lane with a fresh signature, and print one stderr line (recipient, title, original time, new item id) instead of the NOT delivered warning. Only `SendGuarded` and only 401: any other status keeps the warning, now showing the status. One process wins the claim (hard link, no replace); a crash or an unknown outcome leaves the copy claimed and it is never re-sent automatically; a refusal is not retried; a copy older than 24 h is not sent; at most 20 files per agent, stale held copies are swept. When a copy was saved, the queued error now says so and tells the lane not to send it again right away (client side only; no copy, no change), and that there may be no report at all (relay notices are in memory and a relay restart loses them; an ordinary late delivery prints nothing), so if it matters and no "delivered late" line appeared, check whether the recipient has it before sending again. The 20-file cap evicts held copies first and never a claimed record while its held file exists; a failed removal after the claim blocks the send. `SIRSI_UNDELIVERED_NOTICE=0` also disables the re-send. Stdout, `--json` and exit codes are unchanged. The relay, `nonceWindow` and server auth are unchanged. Completes task `ra/ra-outbox-delivery-after-long-outage-20261217`. Refs: ADR-069 §8.
- The router supervisor no longer counts a one-pass lane's ledger tasks as idle-with-work, so it stops waking a lane whose worker never starts them (follow-up to #1661). The stored lane state, boards and the completion gate still show the full ledger.
- A lane whose headless worker is a ONE-PASS job (ADR-079 D3: `ra`, `mercury`, `claude-finalwishes-m1`) no longer has a worker started for ledger tasks alone. The worker is told to leave the ledger to the lane's interactive session, so a start for a claimable task only produced a run scored NO PROGRESS and a backoff (measured on `claude-finalwishes-m1`: 132 starts in 7 days, about 100 with no progress, the depth being one ledger task). A new `consumer.one_pass` flag in `agents.json` (older binaries ignore it) drops the ledger count from the dispatch depth used by both the wake loop and the informer, at dispatch and at scoring alike; inbox items still start a worker. The shown depth, heartbeat and boards still include the ledger tasks, and the wake log says once per change that they are left to the interactive session. The flag is not part of the quarantine fingerprint, so adding it does not release a quarantined lane. A registry test keeps the flag and the prompt's "ONE-PASS job" in agreement. Refs: ADR-079 D3.
- The Ma'at wrapper (`scripts/maat/admitted-run.py`, installed as `sirsi-maat-run`) now treats the spool client's own timeout text as a transient control-transport failure instead of a refusal. One slow `maat status`/heartbeat read during a job (`spool: <Method> id <id>: OUTCOME UNKNOWN — a relay consumed the request but no response arrived (…)`, `… OUTCOME UNKNOWN — response file unusable (…)`, or `… not picked up (…); nothing was sent — is \`sirsi router relay serve\` running?`) previously killed the job with exit 78; it is now retried with backoff until the proven lease deadline, exactly like the existing HTTP 502/503/504 and relay `OUTCOME UNKNOWN` cases. The match is anchored to the whole ANSI-stripped stderr, so arbitrary or longer output cannot match; a denial anywhere in stderr still wins; the lease deadline is never extended, an uncertain heartbeat or release still goes through exact readback, Reserve is never retried, and the completion readback is unchanged. The script's sha256 pin in `release-supervisor.sh` and the v164/v165 recovery selectors is advanced to the new source (required by `test_release_admission`); the installed `~/.local/bin/sirsi-maat-run` must be replaced with this source before the next release, because the release preflight compares the two byte for byte. Refs: A35.
- The experimental informer (default off) now makes a quarantine durable and visible. When the shared dispatch gate quarantines an opted-in lane (10 consecutive no-progress consumers), the informer records `quarantined_since` in its own status file `~/.sirsi/router-informer-status.json`, and `sirsi router doctor` reports "lane X QUARANTINED by the informer since T". It is cleared when the gate stops quarantining the lane, and when the informer starts (the no-progress count is in memory, so an older record is stale). A quarantine is not a push failure: it never changes the lane's push outcome, and a lane with only a quarantine does not show as UNREACHABLE. Nothing is published to any router thread or heartbeat. No new file, verb or store. The `RemoteStore` refusal is unchanged (rs-37 part B PR 4 is not built), so no lane using the service backend can use the informer yet. Part of rs-37 (part C); does not complete it. Refs: ADR-065.
- `sirsi-gh-token` now reuses its cached GitHub App installation token only while it is under 1800 s old (at least 30 min left), not 3000 s. `git push` fetches its credential before the pre-push hook runs and the deep gate takes about 20 min, so a token with 10 min left could expire mid-push (HTTP 401, seen on PR #1558's branch; expiry is the likely cause, not proven). `scripts/fleet/sirsi-gh-token.test.sh` gains a boundary case (1700 s reused, 1900 s re-minted).
- `terminateConsumer` no longer SIGKILLs a process group that already exited. It refuses a pid whose start time differs from the recorded one, polls the group during the grace period and stops at the first ESRCH, and withholds SIGKILL if the pid has been taken over by another process. A leader that exits while its children remain still gets the SIGKILL. Refs: wake-loop stall gate, `admitConsumer` rollback.
- CI keeps the shared Go build cache on the self-hosted `pantheon-ci` Macs bounded. `scripts/ci/trim-go-cache.sh` runs at the start of the three self-hosted Go jobs (test-go, test-extras, build): when the cache from `go env GOCACHE` is over 20 GB (`GO_CACHE_CAP_MB` overrides) it deletes the least-recently-used entry files, oldest mtime first, and never anything modified in the last 3 hours (Go refreshes an entry's mtime on use at most hourly). The 3-hour age is re-tested at delete time, in batches of 100, so an entry another runner used after the scan survives. It refuses unless the directory is an absolute, non-symlink Go cache, removes only regular `<hash>-a`/`<hash>-d` files directly inside the two-hex-digit subdirectories, never fails the job, and only deletes on a push to main (every other run reports what it would do). The first run after merge deletes roughly 34 GB of regenerable cache on the Studio and takes about a minute. Tested against fake caches by `scripts/ci/trim-go-cache.test.sh`, wired into the Lint job.
- `sirsi benchmark` no longer reports results it did not compute. The CPU Parallel "match" is now compared against the sequential hashes, a wrong hash or wrong hash count shows as a mismatch, and any mismatch or failed backend makes the command exit non-zero after the tables print. A Metal GPU that is absent in this build or host is shown as unavailable with no timing, throughput or speedup (it is no longer replaced by CPU timings), a failed Metal run is an error rather than ignored, and the classifier row names only the backend that served the requests ("ANE placement unverified" for CoreML). `--blocks` and `--size` below 1, or a total over 4 GiB, are refused with a clear error.
- ADR-079 step 2 is recorded as measured: Ra's wake lane has dispatched no headless worker since 2026-10-27. Refs: ADR-079.
- router
- `sirsi router wake-loop` now sets GOGC=25 and a 24 MiB soft memory limit for its own process and calls `debug.FreeOSMemory()` once per idle tick, so an idle lane's footprint tracks its live state instead of its last read's high-water mark (step A of three toward the owner's single-digit-MB waiter goal; counts-only reads and a multiplexed waker remain). The settings are applied by the CLI command through `router.ApplyWakeLoopMemoryDiscipline()`, never inside `RunWakeLoop`, so test binaries and any other embedder keep default GC. Supersedes #1369; the production footprint is not yet re-measured after rollout. Refs: A27.
- router
- Report pre-cutover legacy import issue counts in the supervisor board and CLI instead of silently dropping partial-import diagnostics. Other supervisor work continues; a clean report is not proof of a completed store cutover.
- router
- Bind release-workflow polling to a unique first-attempt run for the expected repository, workflow, version name and source commit; conflicting or changed observations require reconciliation. Bound the read-only GitHub subprocess and stop polling on timeout or uncertain cleanup. Compare cask CLI self-reported version and commit exactly, retain upgrade errors, and do not replay an uncertain remote upgrade. Full tag-event provenance, signed artifact identity and consumer continuity remain separate.
- Keep bounded fleet diagnostics in private evidence files and request cancellation through an additional local control channel when the observation marker is unavailable.
- Run the inert release-publication custody and readback suite in normal CI.
- Classify a direct release-notes-only Git successor and observe the code parent's full CI separately from the successor's documentation and secrets checks. Optionally bind the observation to an existing merged release preparation, its current PR-head tree, version and first-parent history. This evidence does not authorize publication or establish artifact equivalence.
- router
- `sirsi router pull` now prints an `acked: <ts>` line on each acknowledged item and accepts `--unacked`, which lists only unacknowledged items with an "N unacknowledged of M open" count (JSON keeps its shape). The claude-m5-compasspoint consumer prompt now starts from the oldest unacknowledged item and no longer sends the worker to the full ledger dump, so repeat runs stop reopening the item they already acknowledged.
- The wake loop no longer counts an open inbox item toward DISPATCH when the recipient has acknowledged it, it has its own ledger task row (same id, same agent), and that row holds no lease and cannot be claimed for a reason a new run cannot change (unresolved `blocked_by`, status `blocked`, or attempts at the retry ceiling). Such items produced empty runs ("no claimable task") that scored no-progress and quarantined the lane after ten. Unacknowledged items, items with no row, rows with any lease and terminal rows still count, and when a blocker clears the item counts again with no new message. The item stays open and the shown inbox depth (logs, heartbeat status, boards) is unchanged; dispatch depth is `max(items - parked, 0) + dispatchable`, never negative. The service now returns `parked_open_items` in `RunnableState` (one COUNT composed from the existing claim predicates, SQLite and Postgres), the loop reads it from the `RunnableFor` call it already makes, and the #1632 drain rule watches the dispatch depth. DEPLOY: a service deploy AND a CLI release are both needed, in either order: a new CLI against an old service reads 0 (every item counts, the old behavior); an old CLI ignores the new field (the old behavior). Refs: A27, A35, #636.
- Keep node-status metadata-only: CLI presence no longer runs model requests or proves authentication. Report unverified status separately from an explicitly supplied authentication failure, and avoid directing the owner to sign in for an agent.
- Use native macOS checkboxes for scan-finding and Trash-entry selection, and bordered controls for hygiene, Ma'at and Stack Lab navigation and actions. Existing review and confirmation boundaries remain in place.
- mcp
- `sirsi disk-growth --record-alert` can retain one redacted Ma’at casebook advisory per root/scope/threshold/UTC day when a growth threshold is met. It is opt-in and does not schedule scans, send notifications or authorize cleanup.
- Run the macOS app's Swift test suite on a hosted Intel Mac and include its outcome in the required aggregate Test check, keeping UI test windows off active fleet workstations. Apple Silicon qualification remains separate.
- Simplify Mercury's cable-label view expression to support the hosted Swift compiler while retaining its layout and accessibility label.
- Match Apollo's WebKit delegate callbacks to current SDK concurrency signatures, restoring the declared navigation, response and permission delegate methods.
- Avoid recommending Git repository compaction when status, upstream, or commit-time observations are incomplete, and detect untracked files even when Git configuration hides them by default.
- Include hidden entries in disk analysis, report incomplete scans, and show estimated allocated space alongside logical size.
- The Ma'at front-door refusal now says when a shell operator (pipe, redirect such as `2>&1`, `||`, `&`, command substitution, heredoc) is what stopped an otherwise allowed command, and tells the worker to rerun it as a single plain command or put several steps in a script run through sirsi-maat-run. Workers had read the bare refusal as "all Bash is blocked" and stopped. Text only: the allow/deny decision is unchanged for every input (compared against origin/main over 7,200 generated lines), and the original refusal text is kept as the prefix. The claude-finalwishes-m5 consumer prompt gains the same guidance, the sirsi-maat-run form for GitHub/build work, and a rule never to close a request it did not carry out.
- `sirsi disk-growth` compares two compatible versioned local disk-analysis snapshots, reports observed allocated-byte growth per day and a threshold result, and supplies a deterministic daily key for future alert consumers. This report-only command does not schedule scans, persist deduplication, send alerts or delete data.
- Fix the existing CompassPoint builder's wake prompt so a current selected implementation task is read through supported task-list JSON and claimed by exact ID before coding and evidence. Replace the three-step housekeeping limit with the owner-directed finite implementation mode (10 USD invocation cap; at most7200seconds per separately admitted payload). Preserve all other lane configurations, normal single-consumer dispatch, quotas, identity, admission, fences, STOPs and independent Contract acceptance. Source publication alone does not prove builder execution.
- A Codex consumer that exits with an error and whose last non-empty output line is the complete "You've hit your usage limit." diagnostic (curly or straight apostrophe, optional `ERROR: ` prefix, with or without the "try again at" clause) now scores as the new outcome `usage_limit` instead of NO PROGRESS. It is a temporary condition: the durable provider-quota hold is NOT armed, the fruitless count is left unchanged (still reset by real progress), and the next dispatch is set one hour out in both the wake loop and the informer through one shared helper (`usageLimitExit`). The lane publishes the verdict `USAGE_LIMIT` with the provider's own text (shown, never parsed for control) and says it retries hourly by itself; one log line per occurrence. A zero exit or the same text in a prompt, item body or earlier output never matches. Claude spend-limit handling is unchanged. Before this, a lane out of usage backed off, then quarantined after ten failures and stayed off after the allowance returned. Refs: A35, #636.
- The shared claimable predicate (`claimableTaskPredicate`, and so `dispatchable_ledger_tasks`) now applies the same `attempts < MaxRetriesPerItem` rule as claim and `task why`. A task at the retry ceiling no longer counts as dispatchable work, so wake loops stop starting paid workers that end in `claim-refused-no-claimable-task`, and reconcile no longer backfills wake events for it. It stays actionable (lane is never COMPLETE; `task why`, ledger, ClassifyLane) and is reported in the new `exhausted_ledger_tasks` count; `leased_ledger_tasks` no longer absorbs it. Attempts and MaxRetriesPerItem are unchanged. The predicate runs in the router service, so it takes effect after a service deploy. `sirsi router task list <agent>` gains `--open` and `--claimable` (one short line per task; default and `--json` output unchanged without them); `--claimable` uses the service's existing task-eligibility read, so it works against the current service. Refs: A27, A35.
- claude-m5-compasspoint consumer prompt now tells the builder how to recover an exhausted task: `sirsi router task resume-claim` inspect (no --thread; the bound session passes the same principal check as `--apply`), then `--apply` with row version, proof file, SHA256, corrected cause and a TTL of at most 30m. Attempts are never reset.
- The CompassPoint builder lane's bounded-unit prompt now names the allowed standalone router verbs (`acknowledge`, `show`, `ledger`, `close --ack --result`, task `claim-id`/`complete`/`yield`), forbids the guard-refused legacy `router ack`, `--help`, pipes and redirects, tells the worker to close status-only or superseded items honestly with a truthful reason, to acknowledge each item once read in full, and never to close an item just to show progress. Go progress logic is unchanged; a registry test pins the verbs and the rule.
- `sirsi analyze --exclude` skips exact root-relative paths before its metadata lookup and descent and distinguishes a complete included scope from a complete whole-root inventory. Exclusions are lexical and do not provide isolation from concurrent filesystem changes.
- router: the informer now applies the wake loop's stall policy (rs-37 part B, PR 3 of 6).

## 2026-12-16 — v0.24.186 release candidate

- On macOS, save the latest scan with an atomic replacement to preserve previous results when staging fails.
- Add a host-credential-bound session-thread observation using a consistent read snapshot without reserving the SQLite writer. A token holder can name a same-host sibling; the read neither proves process ownership nor fences later operations.
- Explain task lease limits and renewal in the router task claim help.
- Ma’at Submit checks wrapper thread identity and status against the store and verifies its local process anchor. Remote stores use a host-credential-bound session observation, including legacy payloads without a machine ID when the token has an adopted ID; local SQLite is a trusted operator-selected boundary. This does not attest physical identity or fence a later decision, and the server capability must be deployed before dependent clients.
- Print the reservation ID in Ma’at floor-share grants so operators can release the granted reservation without switching to JSON.
- On supported relay log paths, rotate at a 50 MiB threshold when rotation succeeds and periodically summarize routine forwards when there is activity. Rotation failures and a single large write can leave the file above the threshold; the relay warns when a regular stderr file uses an unsupported path and keeps forwarding if logging fails. Spool files are unchanged.
- Give full Mac scans a longer, cancellable capture window and show an incomplete-scan warning alongside any previous results.
- Scan completeness: preserve available findings and show incomplete or unverified coverage; see the root changelog for details.
- Count distinct router probe replies, preserve timeout and cancellation failures, and report unresolved cleanup. Duplicate detection covers replies observed through the final cleanup read; it does not guarantee that no later reply exists.
- Release train inspects named checks and their latest actual job attempts on the reviewed PR head and exact merge, then deploys and tags that verified merge. Existing local release branches and worktrees are preserved for reconciliation. Server-enforced check coverage remains unverified.
- Release publication waits through normal workflow discovery delays, bounds individual GitHub observations, and reports the existing tag and run for reconciliation on failure or timeout; CI runs the release-binding and publication-wait fixtures.
- Open Ma’at release preflight from Review readiness even when Casebook history is unavailable. Bind reviewed source and credential observations to retained attempts so an uncertain recording can be reconciled without a duplicate, and distinguish replay from a fresh observation. Local intent recovery remains bounded by retained-store capacity and does not qualify a signed release. Refs: ADR-004 and Pantheon PT certification canon.
- Allow explicit recovery of an exact prepared release or credential review when its retained v2 intent and journal binding verify. Repair retains the locked parent and checks the backup and installed journal identities and bytes. These checks do not prove a signed release, installed runtime, or automatic recovery after a journal replacement.
- Make both MCP router send tools report known committed or deduplicated item IDs on audit-view failure and avoid describing an unknown send outcome as a refusal. Refs: ADR-036, ADR-068.
- Ma'at can reconcile an existing reviewed release or credential attempt after one verified journal repair using independently retained transition evidence, without rerunning the observation or appending a duplicate decision. The reconciliation observation is not proof that later history was never truncated or that the repair call returned successfully.
- Retain a versioned repair manifest and a pre-publication transition observation after verifying the journal, backup and replacement. The observation does not prove that the repair call returned successfully or authorize recovery after a journal replacement; interrupted and legacy repairs still need separate reconciliation.
- Refuse local legacy item migration when the invoking process observes store cutover, so a routine import cannot overwrite newer store-only closures with old files. Pre-cutover file refresh and receipt-backed remote import remain available; cross-process cutover fencing remains separate.

## 2026-12-14 — v0.24.185 release candidate

- Record the 0.24.185 source changes and distinguish changes present in v0.24.184 tagged source first documented in this release's public notes. See the root changelog for details.
- Qualification, signing, notarization, publication, and installed-runtime verification remain separate from this source preparation.
- Correct router migration reporting to describe its limited field sampling accurately.
- A wake-loop lane quarantined for consecutive no-progress dispatches now gets exactly one trial dispatch when its consumer command or prompt in `agents.json` changes (the thread id substituted into the prompt is ignored). A trial that makes no progress re-quarantines the lane, and the same unchanged config never earns a second trial. A config load error, or a missing or resident consumer, never counts as a change. Quota holds, the hourly spawn ceiling, fabric quarantine and the attended and measurement-window gates still apply. The informer keeps its startup consumer and does not reload config, so it is unchanged.
- fix(maat): `sirsi maat submit` accepts a wrapper-registered thread after ancestry verification.
- `sirsi router task cancel <agent> <task-id> --reason "<text>"` ends a lane's own task that will simply not be done, with no successor. It sets the terminal status `canceled` (never counts as done, never claimable, not counted open), requires a non-empty reason, and follows the same own-lane, lease and fencing rules and audit entry as `withdraw` (`--lease` takes the fence token). Served over the router API and the remote client as `LaneCancelTask` and `LaneCancelTaskLease`; the owner-only board `CancelTask` is unchanged.
- The CompassPoint builder lane (`claude-m5-compasspoint`) dispatch prompt now bounds one wake to at most three durable steps (ack/close an item, or claim one task and record progress). The $1 headless session previously spent its whole budget reading the ~95-item queue and ~345-task ledger before any durable step, so the wake loop scored it as no progress and quarantined the lane.
- Preserve the correct request identity when cede-ledger retention removes old terminal rows.
- Compare an app update with the verified installed app version, so a signed updater started from the candidate image can update an older installation while same-version installs and downgrades remain refused.

## 2026-12-07 — v0.24.184 release candidate

- Release Cask publication reuses the same-run, source-bound and Developer ID-verified bundled CLI for canonical Cask rendering and verification.

## 2026-11-29 — v0.24.183 release candidate

- Build the macOS app's bundled CLI for the app's declared macOS 13 minimum and reject a bundle when its executable declares a different minimum. This applies to release and developer app builds. Refs: `cmd/sirsi-menubar/bundle/Info.plist`, `macapp/Package.swift`.
- Add optional fleet GitHub App token and sign-in helpers, including a Git credential helper and an alert-only sign-in check. The helpers require separately configured App credentials; fleet installation and sign-in behavior have not been verified by this release preparation.
- Prevent Stack Lab model-hub redirects from forwarding the machine account token or accepting a listing from a different endpoint.
- Preserve an existing unpublished release's notes when adding later changes, and stop the release train if the remote tag's existence cannot be verified.
- Report unavailable or unstamped binary-version inventories as unverified instead of in sync, and avoid offering an automatic update until the inventory is complete.
- Verify that the signed Pantheon app carries its own notarization ticket before packaging and publication, and check that the ticket survives both release containers.
- Open Apollo's local interface directly in the Pantheon workspace, while keeping the existing details and run planner available from the Apollo view menu.
- Fix Apollo's embedded screen reporting an HTTP error page as ready, and ignore completion or failure callbacks from superseded navigations.
- Use the async WebKit download delegate required by newer macOS SDKs.
- Harden signer-daemon and signing-transport test fixtures so setup errors, unexpected source changes, or unavailable fake tools fail before execution. These changes affect tests only and do not change signing or publication.
- The router-service traffic preflight honors Cloud Run's documented zero default
  for omitted or null traffic percentages while requiring valid revision
  identities and exactly one explicit 100% serving target. It permits safe staging
  with a retained untagged zero-allocation revision; it does not change traffic or
  claim a deployment.
- Cloud Run traffic cleanup and rollback accept omitted/null percentages as zero
  for entries with valid revision identities, while still requiring a single
  explicit 100% serving target and preserving version-bound compare-and-set
  updates. This repairs post-promotion tag cleanup when Cloud Run omits a zero
  allocation; synthetic controls cover stage, tag removal, and rollback.
- Fix the fleet GitHub login helper found during the three-Mac hand install: the `gh` wrapper now falls back to `/opt/homebrew/bin/gh` and `/usr/local/bin/gh` in non-login shells, resolves symlinks so it never selects itself, and finds `sirsi-gh-token` beside itself or in `~/.sirsi/bin`; `install.sh` creates `~/.sirsi/fleet-bin` symlinks, appends the PATH line last in `.zshenv`/`.zprofile`/`.zshrc` once, verifies a login shell resolves fleet `gh`, and refuses to reset the git credential helper when `~/.sirsi/fleet-app.pem` is missing; `signin-check.sh` probes a repo instead of `gh api user`, which App installation tokens cannot call.
- Retire two remaining FinalWishes Codex sub-lane names to `claude-finalwishes-m5` in the shared router registry. Moving existing ledger rows is a separate operation; the task-transfer safety correction remains under review. A transfer does not mark work complete.
- CI: the required `Build (self-hosted, macOS, ARM64, 1.25)` check is now a single non-matrix job that runs on the self-hosted `pantheon-ci` runners instead of queueing on hosted macOS. The duplicate hosted `branch-protection-build` compatibility job is removed.
- Route commercial builds through the enrolled signing service without importing credentials into release jobs; require cached private dependencies and verify the signer before reserving a draft. Signing and notarization require the qualified release run. Refs: `docs/stacklab/pantheon-pt/canon/CERTIFICATION.md`.
- router: refuse to write the host token to a non-loopback plist without a valid TLS pin.
- Lanes answer messages but never close them, so inboxes saturate at `RecipientHaltAt`. `SendGuarded` now closes, after a fresh (not deduped, not refused) send from X, the open `proposal`/`review`/`decision` items addressed to X that the new title or body cites: by full item id or `YYYYMMDD-HHMMSS` prefix (any recipient), or by the bare `HHMMSS` stamp (only when the message is addressed to the item's sender and the item is older). Result: `auto-closed: answered by <new id>`. Never closes owner-addressed items, untyped work requests, items not addressed to the sender, or more than 50 per send; a failed close is logged and never fails the send. Lives in the shared store, so a router service deploy activates it with no Mac client release.
- router: experimental node-side informer loop and delivery marker, default off (rs-37 part B, PR 2 of 6).
- router: informer census row, load-bearing pidfile and doctor check (rs-37 part B, PR 5 of 6).
- Keep changelog reference lines attached to the changes they document during release preparation, rather than counting them as separate release notes.
- `sirsi router probe` cleanup now closes its leftover probe requests as their recipient. It closed them as the sender, which the router refuses, so on the live service the requests stayed open (`leftover_open=2`). The test fake now enforces the recipient-only close rule, so this class cannot hide behind a permissive double.
- router: token mint no longer revokes a good token when Secret Manager answers with the project number.
- router: consumer admission and dispatch gates extracted into a shared layer (rs-37 part B, PR 1 of 6; internal refactor, no behaviour change).
- router: `sirsi router probe floor|echo|run`, the measurement probe for M0 tests T1-T3.
- Admit pull requests authored by the `sirsi-fleet[bot]` GitHub App to the CI private-SDK gate. Fleet lanes open PRs through that App, whose author association is NONE, so every CI job on those PRs was refused with exit 77. The gate still refuses forks first and matches the bot login exactly; look-alike logins and other non-collaborators stay refused. Owner-approved 2026-12-06.
- The CI private-SDK fixture script no longer inherits the real pull request's `CI_AUTHOR_LOGIN`, `CI_AUTHOR_ASSOCIATION`, `CI_HEAD_REPO`, `GITHUB_EVENT_NAME` or `GITHUB_REPOSITORY`. On App-authored PRs the job env leaked `sirsi-fleet[bot]` into cases that expect refusal (exit 77), so they were admitted and Lint failed on every such PR. Each fixture now sets what it relies on explicitly.

## 2026-11-29 — v0.24.182 release candidate

- Fix guard installer release builds to target macOS 13 using a fresh cgo cache and verify the resulting minimum version before signing. This build check does not replace testing on older macOS hosts.
- Show usage and proof requirements when guard installer help is requested, without attempting a target operation.
- Retire the separate `codex-finalwishes-web` router lane into the existing
  `claude-finalwishes-m5` alias. The task-drain command preserves task status,
  history, leases, dependencies, and completion receipts; transferring a row is
  not completion. Release promotion and rollback use Cloud Run's versioned
  service replacement so a competing service update invalidates the stale
  resource version instead of being overwritten. The release train attempts
  that version-checked rollback only before publication and suppresses it after
  the public tag exists; a published release failure requires explicit
  reconciliation. Abrupt publisher or host loss still requires serving-state
  readback and operator recovery. Alias task transfer preserves old wake history,
  defers rows with a live wake-delivery lease, and creates a successor wake only
  when the moved task is currently dispatchable. The transfer RPC is now scoped to
  the declared successor; the service's own registry must map the retired alias
  to that successor.

## 2026-11-29 — v0.24.181 release candidate

- Fix the Ma'at whole-app updater's release identity check so a signed helper
  reporting `vX.Y.Z` matches the exact selected `X.Y.Z` package tag without
  weakening helper identity checks or changing the canonical staged release.

## 2026-11-29 — v0.24.180 release candidate

- Stack Lab: "Copying now" lists a model copy only while its job is actually running (it holds the job's lock), so a copy that was stopped no longer shows as "running", and a real copy that runs past an hour is no longer hidden.
- Stack Lab: the two-Mac split weights show as "Gemma 4 31B (8-bit) — two-Mac split weights" instead of an internal id.

## 2026-11-29 — v0.24.179 release candidate

- Router: `sirsi router task drain-aliases --alias <retired name> [--dry-run] [--reason]` moves the ledger task rows of ONE retired registry alias (`aliases` in agents.json) to its declared successor — the ledger counterpart of `router drain-aliases`. A real run must name the alias; only a forward `--dry-run` without `--alias` lists every alias. Status, attempts, timeline, links, receipt and `blocked_by` are kept; each move appends a `transferredFrom <alias>/<id>` timeline entry and one `alias-transfer` row in the task-lease audit log (old/new agent, old/new id, actor, reason). Live-leased rows are skipped and reported, and so are the dependents of a leased colliding blocker; an id the successor already uses is kept as `<id>--from-<alias>` and reported. `--reverse` moves that alias's transferred rows back to their original ids from the audit rows (same lease fence, own `alias-transfer-reverse` audit row). Served as the `TransferAliasTasks` / `ReverseAliasTasks` store RPCs: the service checks the alias against its own registry (the Cloud Run registry projection now carries `aliases`), stamps the authenticated session as actor, and a scoped token must hold both names. No schema change. Refs: ADR-072 C5, ADR-062.

## 2026-11-29 — v0.24.178 release candidate

- Router: `sirsi router wake-latency` now reports task first-claim latency separately from item latency.
- Stack Lab: reject ambiguous or unsafe model listings and identify successful results as listing-only evidence, without implying checkout or model qualification.
- CI: show temporary PostgreSQL startup diagnostics when its test server cannot start, so failed setup is distinguishable from an unrun database test suite.
- CI: isolate temporary PostgreSQL servers with private Unix sockets so concurrent jobs do not compete for a shared TCP port.
- Router: the source registry aliases `codex-finalwishes` to `claude-finalwishes-m5`. With the updated registry active, new mail to the old name routes to the successor; `sirsi router drain-aliases` can move open inbox items after the registry is re-pinned. Ledger task transfers are separate.

## 2026-11-28 — v0.24.177 release candidate

- Deep links reach the running Pantheon even when macOS opens them with another installed Pantheon.app (for example /Applications next to ~/Applications): the second copy hands the workspace over instead of re-opening the link.
- Apollo screen: the installed version comes from the engines Apollo serves, not from a deployment that still names the previous version right after an update.
- Keep launchctl format and model-directory checks while omitting live service output and arguments from failure messages.

## 2026-11-28 — v0.24.176 release candidate

- Permit read-only review of a retained pre-sign release reservation when its initial post-create listing did not show the draft, while preserving exact draft, artifact, tag and skipped-signing checks.
- Release: the source-bound draft reservation waits (bounded, read-only, never recreating) for GitHub's eventually consistent release list to show the draft it just created. v0.24.175 stopped at "reserved release not uniquely visible" and stays an unpublished draft; its changes ship in v0.24.176.

## 2026-11-28 — v0.24.175 release candidate

- `stacklab store`: "1 model", not "1 models".
- Apollo speed: the Apollo screen and `apollo overview` show the median decode speed of Apollo's answers of 32+ tokens in the last hour ("about 67 tokens/s"), or "No recent answers". The activity-log fallback for `apollo telemetry` uses the latest qualifying answer, which may be older than an hour. That fallback skips shorter requests.
- Apollo overview preserves malformed deployment identifiers rather than crashing.
- Apollo machines list Fleet Care deployments by friendly model name, flag "model not installed" and a failing self-test.
- Stack Lab names quantization-aware builds plainly ("Gemma 4 12B (4-bit, quantization-aware)"); the q4g32 detail stays in the model ID under Details.

## 2026-11-28 — v0.24.174 release candidate

- `sirsi stacklab store [--json]` and the Stack Lab screen: the models in this Mac's store (friendly name, size, Apollo's default, abliterated or original), the hub it copies from and whether it answers, copies in flight and recent copies, and the engines. The old recipe settings moved under "Advanced" with plain labels; the disabled "Show recipes" button says why.
- Apollo screen lists the modes this Mac can actually run, including Flash-Max, with the model families each applies to.
- Mercury screen: empty compression gauges say why ("No compressed transfer right now"), the transport is one plain sentence (raw indicators under Details), and the Studio is called "Studio".
- `apollo overview` and the Apollo screen: a Mac without the fleet view is named "This Mac" (not "This Mac (this Mac)"), and a last answer without a mode no longer prints a trailing ", ".

## 2026-11-28 — v0.24.173 release candidate

- Pending wake-event backlog no longer grows without bound. Wakes are minted by triggers on many transitions but only
  left `pending` when the supervisor leased them, so items closed or acknowledged by their recipient (and tasks
  completed or withdrawn) stranded their wakes forever (tens of thousands of rows on the service). The periodic
  `ReconcileOperationalState` pass now relabels, per agent and at most 5000 rows per kind per pass, pending wakes whose
  source item is closed/completed/dead_letter or acked, whose source task is done/withdrawn/canceled, and all but the
  newest pending lane wake, to the new status `superseded` (`ack_ref` = `superseded:source-closed|source-acked|
  source-done|coalesced`). Rows are never deleted and leased rows are never touched. New reconcile counter
  `wake_events_superseded`. No schema migration, no trigger change.
- Refs: ADR-057, ADR-062, task wake-events-pending-backlog-20261128
- Threads: new reversible `quarantined` status for stale thread records. `sirsi thread quarantine --thread <id> | --stale [--stale-after 1h] [--dry-run]`, `sirsi thread unquarantine --thread <id>`, and `sirsi thread list --quarantined`. Quarantined records are never reaped or pruned, are excluded from live/stale counts, attended-session detection, armed credit and wake targeting, and are listed separately by `sirsi router doctor`. A heartbeat or re-register from the same thread releases the record ("proved alive"). The router service's thread CAS accepts the equal-timestamp transition into and out of `quarantined` (no schema change). `router board-serve` now waits for its own thread close on SIGTERM so Cloud Run instances stop leaving stale `router-board` records. See `docs/user-guides/thread-quarantine.md`.
- Threads: `sirsi thread quarantine --stale --orphan-hosts` parks stale records of dead Cloud Run hosts (`cloud-board`, `cloud-ra-*`) that no Mac can write. The router service allows exactly one cross-host write: agent `ra` moving a stale (>=1h) live-state row on an unadopted `cloud-*` host to `quarantined` (and back to its recorded prior status), changing nothing else; every other cross-host write is refused as before. Rows are marked `quarantined (orphan host)`. See `docs/user-guides/thread-quarantine.md`.
- Threads: new hourly supervisor duty `thread-quarantine` (ON by default; `SIRSI_THREAD_QUARANTINE_DUTY=0` turns it off). Each Mac quarantines its OWN threads whose heartbeat has been quiet for 24h (never other hosts, never orphan hosts) and writes a dated snapshot of stale and quarantined threads to `~/.sirsi/evidence/stale-threads/` (newest 30 kept). See `docs/user-guides/thread-quarantine.md`.
- Router: removed the expired FinalWishes seven-day recipient-limit override (expired 2026-11-28T05:50Z, already inert). A saturated recipient now always takes the escalate-and-refuse path; the `finalwishes_override_admit*` counters are no longer written. `recipientLimitExempt` is unchanged. Task fw-seven-day-override-20261111.
- Restores the `sirsi maat gate` CLI and its repository source-pattern package on
  current main (FinalWishes `.githooks/pre-push` calls it). The A–H checks are optional heuristics; ADR-076 remains
  unallocated. The command has no hook-install mode, and JSON exposes skipped
  checks separately from completeness. Pre-push fails closed on empty input,
  incomplete checks, unreviewed secret-policy changes, or a new branch without an
  explicit ancestor base. Gitleaks receives committed policy snapshots; its
  heuristic worksheet JSON has no gate verdict fields. Explicit
  `--lint-only --base <base> --head <head>` reports a distinct `lint-only-range`
  scope and inspects only changed blobs at the selected head; missing endpoints
  remain a refusal, never a working-tree fallback. Bare `--lint-only` now refuses
  unless paired with `--all` or both range endpoints. Git gate subprocesses ignore
  system/global configuration but continue honoring repository-local Git config.
  An explicit `--base`/`--head` run now exits nonzero when any step was skipped,
  as `--pre-push` already did; only `--lint-only` may pass incomplete. A bare
  unranged `sirsi maat gate` is refused instead of exiting 0. The unused
  hook-arming code is removed. The H pipe heuristic no longer flags a
  display-only `tool --version | head` or a verifier word from a different command
  on the same line.
- `routerstore`: a later recipient acknowledgement of one of the lane's own items (`items.acked_at`, recipient-only, never delegable) now resolves an older terminal wake failure, so an attended session that reads its inbox without a lease claim is no longer UNROUTABLE. Closes by other agents are not evidence (items record no closer).
- `routerstore`: a terminal wake failure is now also resolved by any later acknowledged wake for the same lane. Live lanes that finish work by other paths (items closed with `--ack`, tasks completed with receipts) were pinned at UNROUTABLE on the Fabric board by one historical failure.
- Fleet and router task views now classify canceled and withdrawn records as terminal rather than in-flight work. Their original rows and statuses remain in task history; Fleet exposes a retired count, and retired records do not affect active-work or last-mutation projections. Router doctor uses the shared terminal-status predicate, preserving the distinction between historical disposition and successful completion.
- Fabric read: lane classification is now one served `ClassifyLanes` call instead of one `ClassifyLane` RPC per lane (47 lanes took ~9 s through 4 workers, near the 15 s web timeout). Results are identical to per-lane `ClassifyLane`. A client talking to an older service (404 "no such store method") falls back to the per-lane path, now with 8 workers instead of 4. The service needs a Cloud Run deploy for the batch path; the Mac client needs a release.
- CI: `Test extras` now runs on the fabric runners instead of hosted macOS. The self-hosted shell wrapper selects `/Applications/Xcode.app` per process when `xcode-select` points at Command Line Tools, whose Swift cannot build the menubar app. Extras was the slowest PR check on hosted macOS (8.4 min of an 8.5 min run).
- `ledger`/`dashboard`/`router fleet`: every UNROUTABLE lane now carries a plain-English `reason` (retired/aliased, waiting for an attended session, no worker configured, N wake failures, and so on) plus the ping `verdict`, derived from the same `PingLane` result that decides routability (`router.ReachFromRuntime`, one predicate). Additive: no state-enum or schema change. Shown on the Fabric board and printed by `sirsi router fleet`.
- `apollo telemetry` and the Apollo screens show the installed Apollo app's real decode tokens/second (its newest completed request in `~/.sirsi/apollo/activity.jsonl`) instead of "Awaiting session" when no `session-telemetry.json` exists.
- `doctor`: the Mercury RDMA pool counts per-peer pool daemons (`ai.sirsi.mercury-rdma-pool-*.plist`), not only the survey daemon, and the brief prints a `Mercury  RDMA pool: present|missing` line.
- Mercury screen: refreshes every 2 seconds and no longer goes blank ("STALE") between reads; plain-English health line at the top; technical sources moved behind "Details".
- `mercury`: the headline counts the cables carrying data (it said 0 while 3 were up during an RDMA pool run).
- Apollo screen: opens with what a person needs: installed Apollo version, default model by name (abliterated or original), its modes, live tokens/s and the Macs running it. The planner's jargon is rewritten and moved under "Advanced".
- Apollo catalog and plans use the installed Apollo router on 127.0.0.1:8520 and its default model, not the brain's retired sned :8477 route.
- Snapshot renders draw buttons instead of yellow placeholders.
- `sirsi <group> <unknown>` (for example `sirsi stacklab bogus`) now fails with "unknown command" instead of printing help and exiting 0.
- `sirsi apollo overview [--json]`: Apollo's version, default model, modes, speed and machines in one read.
- Deep links: `open sirsi-pantheon://open/apollo` (or mercury, stack-lab, any workspace) and `Pantheon --open <workspace>`.
- Menu-bar menu and Window menu entries for Apollo, Mercury and Stack Lab.
- ADR-065 rs-37 part C (docs only): the ADR status note, the informer authorization decision note (new section 9) and the Phase-1 sprint plan (per-task status table) now record that option (a') was adopted by Ra on 2026-11-28 for the service-side predicate, that part A shipped as #1463 (enforcement flag default off; enabling is an owner decision), that part B (node-side informer) is pending, and the remaining condition-4 question. Negative controls NC1 is marked covered service-side; NC2 to NC6 are not. The informer census and load-bearing rows are left to part B, and lane-pin mismatch counts have no read surface until a served method exists.
- Refs: ADR-065
- CI: the Go suite now runs as four parallel jobs (`internal/maat`, `internal/routerstore`, `cmd/sirsi`, and the other 108 packages), with the non-Go checks in a parallel `Test extras` job. The required check is still the single job named `Test`, which passes only when every part passed and which merges shard coverage into the same `coverage` artifact. Each shard fails loudly if a named package disappears. Before this, PR checks took 15–19 min, mostly one serial `go test -race ./...` (8.6 min).
- Opt-in enforcement seam for the lane-to-Mac pin (ADR-065 rs-37, option a'). New service-side flag
  `SIRSI_ROUTER_LANE_PIN_ENFORCE` (read once at `sirsi router serve` start; unset or false = today's report-only
  behavior exactly; a non-boolean value is a startup error). When on, a served `Wait` whose token's adopted machine
  id differs from the lane's pinned machine is refused with 403 `ErrLanePinMismatch` (message names the lane, the
  pinned machine and the token's machine; no token value). Only an exact mismatch refuses: unpinned lanes, tokens
  with no machine id, and evaluation errors never do. `RemoteStore.ListenNotify` long-polls `Wait`, so it is covered.
  No schema change, no new verb or credential. Turning the flag on is an owner decision.
- Refs: ADR-065, docs/design/ADR065_INFORMER_AUTHORIZATION_DECISION.md
- `sirsi router fabric` (and every `ListActive` caller) no longer falls back to the legacy full-ledger read when
  `SIRSI_ROUTER_URL` is unset on a cut-over host, as in a LaunchAgent with a minimal environment. `routerstore.Resolve`
  already recovered the service from `~/.sirsi/router-service.env`, but `routercfg.StoreWake` only looked at the
  environment and `~/.sirsi/store-wake`, so the store was the service while reads took the slow legacy path (8-10 s
  `ListActive` returning 5 items instead of 706, plus an empty thread registry). `StoreWake` now also treats
  `router-service.env` as the cut-over marker. Measured on the M1 with `env -i HOME PATH=/usr/bin:/bin:...`: see the PR.
- The Fabric snapshot stage now reads open items, tasks and the thread registry concurrently (same calls, same error
  precedence), so the stage costs the slowest read rather than the sum; the 15 s acquisition ceiling is unchanged.
- Refs: PANTHEON_RULES.md A35, ADR-062 section 1
- `sirsi update --app` on hosts whose ledger of record is the router service (https or spool relay) now learns the live ledger schema from the service through the new read-only `LedgerSchemaVersion` store call instead of refusing for lack of a local database; an older or unreachable service still refuses.
- `sirsi update --app` now initializes the Ma'at failure-memory store on genuine first use (store state exactly uninitialized) instead of refusing; incomplete or damaged stores still refuse.

## 2026-11-27 — v0.24.172 release candidate

- Release note: v0.24.171 was tagged (83037912) but never published. Its binaries were signed with Developer ID, but notarization failed with keychainLocked on the default keychain, which the release job had switched to its temporary build.keychain. Fixed in this release (the release workflow keeps the login keychain as the default). v0.24.172 carries the same app content as v0.24.166–v0.24.171.
- `sirsi-signd`: `notarytool` is no longer pinned to the login keychain. The `sirsi-notary` profile is not stored there, so the #1469 pin made notarization fail (v0.24.170). codesign and productsign stay pinned.
- Release workflow: the imported-secret path no longer makes the temporary `build.keychain` the user default keychain. The enrolled signing service on the M1 (`sirsi-signd`) runs in the same user session, and `notarytool` resolves its saved `sirsi-notary` profile through the default keychain, which the job had made locked for it. v0.24.166–v0.24.171 were tagged but never published; v0.24.164–165, which never touched the default, published normally. The pinned `release.yml` digest in `internal/maat/releasepreflight_test.go` is updated deliberately in this change.

## 2026-11-27 — v0.24.171 release candidate

- Release note: v0.24.170 was tagged (1d6cf22b) but never published. Its binary was signed with Developer ID, but notarization failed: "No Keychain password item found for profile: sirsi-notary". The #1469 signer change had pinned notarytool to the login keychain, where that profile is not stored. #1471 removes that pin and keeps codesign and productsign pinned. The fix was deployed to the M1 signer, and a post-deploy job signed and notarized (Accepted). v0.24.171 carries the same app content as v0.24.166–v0.24.170.
- `sirsi-signd`: every `codesign`, `productsign` and `notarytool` call is pinned to the login keychain (`--keychain ~/Library/Keychains/login.keychain-db`). A release job on the signing Mac makes its temporary `build.keychain` the default and first in the search list (and leaves it so when the run fails before its restore step); unpinned signing then picked the identity there, macOS prompted for a password nobody on the Mac has, and signing failed with `errSecInternalComponent` (v0.24.167–v0.24.169).

## 2026-11-27 — v0.24.170 release candidate

- Release note: v0.24.169 was tagged (07157066) but never published. Root cause of the v0.24.167–169 signing failures: while a release job runs, the M1's default keychain and first search-list entry is the job's temporary `build.keychain`. It stays that way when a run fails before its restore step. The signing service's unpinned codesign therefore resolved the Developer ID identity there, raised a console password prompt, and failed with `errSecInternalComponent`. The signer custodian deployed the fix from #1469 to the M1 signing service on 2026-11-27: every codesign, productsign and notarytool call is pinned to the login keychain, the prior script is kept as `sirsi-signd.sh.bak-20261127`, and a post-deploy sign test passed. v0.24.170 carries the same app content as v0.24.166–v0.24.169.

## 2026-11-27 — v0.24.169 release candidate

- Release note: v0.24.168 was tagged (e95b0a83) but never published. Its signing job (b60eafef) hit `errSecInternalComponent` at 08:33Z, after the release run had waited about 3.5 h for the M1 runner, which was most likely asleep. A sign-only test right afterwards (d79501c8) produced a valid Developer ID signature. A retry cannot reuse the run because publication custody is retained only after signing succeeds. v0.24.169 carries the same content as v0.24.166–v0.24.168; their empty drafts await operator reconciliation.

## 2026-11-26 — v0.24.168 release candidate

- Release note: v0.24.167 was tagged (e8b13c47) but never published. Its signing job (f842e6f7) failed with `errSecInternalComponent` because the M1 signer's login keychain was locked. The owner unlocked it and disabled its auto-lock on 2026-11-26, and a sign-only test job (309abe01) then returned a verified Developer ID (9D382WV988) signature. v0.24.168 carries the same content as v0.24.166 and v0.24.167. Their empty reserved drafts await operator reconciliation under cross-run tag custody.

## 2026-11-26 — v0.24.167 release candidate

- Release note: v0.24.166 was tagged (3d1c4bea) but never published. Its signed build stopped at the release Ma’at preflight ("installed Ma’at supervisor does not match release source"), because the M1 runner still had the 2026-11-02 `sirsi-maat-run` (sha256 33b3d5c1…) while release source `scripts/maat/admitted-run.py` is 9515e1a8…. With the owner's approval on 2026-11-26, the reviewed source was installed as the M1 supervisor; the prior copy is kept as `~/.local/bin/sirsi-maat-run.bak-20261126` on the M1. A retry of the same run was correctly refused because no prior-attempt custody artifact existed, and cross-run tag custody refuses a second run for v0.24.166 until operator reconciliation, so its empty reserved draft is left for that reconciliation. v0.24.167 carries the same content as v0.24.166.

## 2026-11-26 — v0.24.166 release candidate

- Pantheon.app: every command is now a standard macOS button (`.bordered` / `.borderedProminent` / `.borderless`). `NavLink` no longer forces `.plain` internally, which had silently overridden callers' button styles and left many buttons rendering as bare text. Full-width stretched labels and the custom `ResultActionButtonStyle` / `DiagnosticRepairButtonStyle` are gone. Anubis Scan and Clean now read the CLI exit status and show failures in red with "Try again" instead of discarding the result (Clean previously showed a green check even on failure). Sidebar order: This Mac (Horus, Anubis, Osiris, Work, Fleet, All Tools) first, then Apollo/Mercury/Ra/Ma'at, then Stack Lab/Release, then Overview/Activity; Overview stays the landing page. Owner request 2026-11-26. Refs: #1464.
- Add a source-bound, publication-only recovery for the retained v0.24.165 release after guard mount verification refused the first attempt. The recovery preserves the existing signed files and draft, and uses a single create-only claim.
- `router task claim` / `claim-id` refusals (`ErrNotOwner`, "caller's session does not own this lease") now name which fact differed (session bound to no thread, claim names another agent, `--thread` is not the session's bound thread) and the next step, instead of a bare sentinel. Fencing is unchanged; `router task why` now notes that claiming also needs the session bound to the same agent and `--thread`.
- The router now keeps its own server-side record of which Mac each lane belongs to (ADR-065 Decision 6, input for
  rs-37; owner decision 2026-11-25). Schema v30 adds `lane_machine_pins(agent, machine_id, set_by, reason, created,
  retired)`: a lane may hold several active pins, a pin is retired and never deleted (history kept), and nothing is
  backfilled. The pin is set only by the router operator (`sirsi router lane-pin set|retire|list --store <backend>`,
  the same surface as `router token mint|revoke`); `SetLanePin`, `RetireLanePin`, `ListLanePins` and
  `ActiveLanePinMachines` are not served over the wire and are refused by the relay, so a lane cannot set, retire or
  read a pin. It is never derived from a thread's self-asserted host.
- Report-only.
- Cost: one indexed read per lane per 60 s per service instance (10 s after a failed read); a pin change is seen by a
  running instance within 60 s.
- Deploy order: the router service and every `sirsi` binary that opens the Postgres ledger require schema version 30
  exactly. Apply `pg/schema.sql` (the apply-schema job now expects 20 tables and version 30), then roll the service,
  the token job and the Mac binaries to the new image together; a SQLite store upgraded by a v30 binary is refused by
  older binaries. Until the operator pins lanes and each Mac token has adopted its machine id, every verdict reads
  `unpinned` or `no-machine-id`.
- Refs: PANTHEON_RULES.md A35, ADR-065 Decision 6, docs/design/ADR065_INFORMER_AUTHORIZATION_DECISION.md §8
- Open-task counts no longer include canceled and withdrawn tasks: the ledger `OpenTasks` figure (CLI `router ledger`, `ctr`), the fabric "open" drill-down filter, `router doctor` ledger-rot findings and `OperationalAgents` now all use the single terminal-status list (`routerstore.IsTerminalTaskStatus`: done, canceled, withdrawn) instead of testing only `done`.
- Record of the M5 checkout loss of 2026-11-20 and its restore.
- A worker that cleanly yields a task no longer burns one of its retry attempts. New `YieldTaskLease` (clean or external-wait, fenced by the live lease and the claiming session, audited in the same transaction) refunds exactly the current claim; earlier failures stay charged and the legacy `ReleaseTaskLease` is unchanged and never parses its reason. `router task release --disposition clean|external-wait` and `router task yield` dispatch through `SettleTaskAttempt`, which negotiates the additive `TaskYieldCapabilities` read first and fails closed (no failure or reset fallback) against an older server. Bound: at most 3 consecutive refunded yields per task; the next yield keeps its attempt charged (and blocks at the retry ceiling), so a worker cannot yield forever. No schema change, source is the SSA-accepted `bd3357e8` and `1e4c47db` (Refs: ADR-057, A36).
- The one-pass headless worker contract (ADR-079 D3) now also covers the lanes with a live interactive session: codex-finalwishes, claude-finalwishes-m1 and mercury (ra already had it). Only those three prompts changed; lane-specific text (codex-finalwishes' cross-host execution rules, mercury's attended-fence wording) is kept. The registry guard requires the contract for an explicit list of lanes and forbids it on every other lane, so it cannot spread by accident.
- The wake loop can now wake early when a new item lands instead of waiting for its next fixed tick (A27, ADR-065). Opt-in and default OFF: set `SIRSI_WAKE_EVENT_TICK=1` on a wake loop to enable it. The tick stays as the fallback, every dispatch gate (progress gate, spawn ceiling, holds, backoff) is unchanged, bursts coalesce, and any source error or false wake backs off to the tick cadence. Adds `dispatch.Facade.WaitInbox`, a cursor-free park so the observer never steals a lane's own `router wait` delivery.
- `sirsi thread list` no longer retires or imports thread records as a side effect of listing. Intentional dead and superseded local-thread reconciliation is available through `sirsi thread sweep --agent <id>` or the explicitly broad `--all`; JSON reports partial results and errors. Older installed clients retain their old behavior until updated.
- A failed publication of a freshly minted host token no longer signs out every session on that host.
  `sirsi router token mint --secret-resource` cleaned up with `RevokeHostToken`, which revokes every active
  session on the token's host because sessions did not record the token that issued them. Sessions now carry
  `token_id` (SQLite schema v29, Postgres schema version 29), stamped by the service at mint from the bearer the
  request authenticated with (never from a client argument; a bootstrap-token, in-process or pre-v29 session is
  `''`). The publish-failure cleanup is the new server-side `DiscardMintedToken(id)`: one transaction marks that
  token revoked and revokes only the sessions whose `token_id` equals it. It refuses an empty id, is idempotent,
  keeps the token and scope rows (marked revoked, not deleted), and is not served over the wire or forwarded by the
  relay. A cleanup that itself fails is still reported as `CLEANUP_DEBT`. The operator command
  `sirsi router token revoke` (`RevokeHostToken`) is unchanged: it still revokes the host's every session.
  Deploy order: the router service and every `sirsi` binary that opens the Postgres ledger require schema version 29
  exactly, so apply the schema and roll the service and token job to the new image together; a SQLite store
  upgraded by a v29 binary is refused by older binaries. Sessions minted before v29 have no `token_id` and are
  never matched by a discard (a later rotation that must clear them uses the explicit revoke).
- Refs: PANTHEON_RULES.md A35
- `recheck-receipts` finishes inside the service limit and makes progress across calls.
- One merged PR may close every task its description names.
- `sirsi maat reserve --queue --wait <seconds>` waits for the resource and returns the grant.
- Ma'at reserve latency findings for Mercury (2026-11-24).
- Ma'at heartbeat, extend, release and invalidate answer a legitimate refusal with HTTP 409 instead of 500.
- `sirsi maat reserve r1 r2 ...` reserves several resources all-or-nothing.
- The direct task claim's transactional wake-ACK rollback test now runs on Postgres as well as SQLite (test-only; the other direct-claim ACK tests already ran on both through `ci-postgres.sh`).
- Three design/report notes under `docs/design/`, documents only, no behaviour change.
- The recipient-halt stalled count no longer forgets a started task when
  `task reset-attempts` zeroes `attempts`. New column `tasks.first_claimed_at`
  (SQLite schema v28, Postgres schema version 28) is written once by every task
  claim path (`ClaimTask`, `task resume-claim`) and never cleared or rewritten by
  reset-attempts, release or withdraw. The "was started" predicate is now
  `status='in-progress' OR first_claimed_at<>'' OR attempts>0`; `attempts>0` is
  kept because there is no backfill, so rows claimed before v28 count exactly as
  before. Deploy order: the router service and every `sirsi` binary that opens
  the Postgres ledger require schema version 28 exactly, so apply the schema and
  roll the service and token job to the new image together; a SQLite store
  upgraded by a v28 binary is refused by older binaries.
- Expose evidence-backed owner sign-off on the shared board without private task enumeration. Bind the opening account, preserve uncertain responses without automatic retry, and atomically refuse any retained worker custody before owner completion; cancellation remains distinct.
- Preserve the enrolled protected signing/supervisor route and native-artifact-only publication scope for v0.24.165; refuse mismatched tag/version without legacy fallback. No signing, publication or host-adoption success is implied.
- Router and board context builders explicitly set the generated binary to 0755
  and only the copied public registry, machine-list and changelog assets to 0644.
  Private context directories and unrelated files are not widened. Both static
  builds require `-buildvcs=true` instead of permitting automatic omission.
- Inert-compiler fixtures exercise both actual context functions under umask 077,
  including private-file preservation and build argv. They are not real compiler,
  container startup, deployment or installed-runtime qualification.
  Existing staged-tag and traffic-selection fixtures now create their named
  inert compiler output; every prior traffic/refusal assertion is retained.
- Refs: docs/router-service/RUNBOOK.md, docs/user-guides/router-board.md, ADR-062
  Diagrams: unchanged — packaging and provenance only
  ADR: not required — correct existing distroless nonroot packaging contract
- The native release publisher now verifies guard-image mount identity by filesystem object rather than path spelling, allowing macOS `/var` and `/private/var` aliases while retaining the single-mount and device checks. This fixes a pre-publication refusal; it does not itself publish a release.
- Embed versioned production completion policy, require exact item and contract-command declarations, refuse caller-selected helper and Git-root substitution, and provide explicit non-overwriting standalone export. Preserve actor/session/lease fences; declaration validation is not proof that tests or delivery occurred.

## 2026-11-24 — v0.24.165 release candidate

- Host-readiness change-only history retains changes in admission and GUI reasons and distinct SSH and screen-sharing probe state/reason signatures, while ignoring timestamps and attempt ordering. Existing history is not removed; variable diagnostic text may increase retained private history and storage. This is a source change; live deployment remains separate.

- Upgrade the OpenTelemetry Go root, metric, and trace modules to v1.47.0 to address GHSA-q7gw-24fr-5p69 (CVE-2026-128085). Module resolution also selects otel/log v1.47.0 and logr v1.4.4; the application's Go language version is unchanged.

- Ma'at: a lane waiting with `--queue` now goes before the same lane's next full hold on that resource (waiters first, ADR-120). The repeat request is queued behind the waiter or refused with reason code `waiter-first` (`waiter-bound` after 120 s, reachable only with a queued lease of 121-600 s); `sirsi maat reserve --json` names the waiter and still exits non-zero. The older queued row always keeps precedence (no cycle can starve the owed waiter), only an overlapping FULL grant counts as serving a waiter, and a queued row's lease is capped at 600 s. Only a lane that queues is protected.

- Added a write-only, signed-in owner control to retire reviewed ledger IDs without disclosing private task rows or counting cancellations as completed work. Cancellation atomically preserves custodial and terminal records; unconfirmed responses stop the pass for reconciliation.
- Registered and embedded the reviewed-retirement script, with a regression check for every script referenced by the actual hosted index. The staged check failed before any cancellation; the guarded router is unaffected.
- Allow a task's authenticated lease holder to withdraw duplicate work with a live fence, while serializing successor validation and refusing expired leases.
- Run this repair's protected checks without materializing private SDK deploy keys.
- Verify fenced withdrawal under the router's restricted PostgreSQL service role.
- Exercise fenced withdrawal with registered-session enforcement enabled.
- `scripts/router-service/deploy.sh` now sets the Cloud Run `source` label to the deployed commit (`git rev-parse --short=8 HEAD`, the same HEAD `stage.sh` requires clean and builds). No script ever wrote that label, so every revision kept the value set once out of band (`d7e1a505`) and carried forward.
- `task resume-claim` refusals (terminal/dependency state, live or malformed retained custody, below-ceiling original, stale row version, changed request with no replay, recorded lease no longer live, lost row CAS) now return HTTP 409 with the new wire sentinel `ErrTaskResumeRefused` and the reason text, instead of an HTTP 500 that read as a service fault. Which requests are refused is unchanged; input errors stay 400, lane-scope errors 403, and genuine store failures stay 500.
- Owner decisions of 2026-11-24 recorded: disposition of six stale Ra tasks, receipts, Horus, M1 relay credential.
- Add a one-shot continuation for the v0.24.164 release that verifies the original signed guard and reproduced inputs before completing the existing draft.
- Correct the retained v0.24.164 custody archive digest and reconcile the failed pre-publication claim before continuing publication.
- Reconcile the retained v0.24.164 signed custody and complete publication with a verified physical mount path, without repeating signing.
- Reconcile the failed v0.24.164 recovery and reproduce the tagged inputs before claiming a continuation, using the local module cache without network or SDK keys.
- Guard signing verification accepts either adjacent 16 KiB `__LINKEDIT` virtual-size rounding when both Mach-O layouts are valid and every other byte is identical. The v0.24.164 failed run's retained input and output exposed the downward case; arbitrary size changes and other byte differences remain refused.
- Recovery anchor verifier: `BuildPolicy` parses each authorized_keys source independently
- Give thread-watch CLI integration fixtures a private inert service controller,
  with captured-argument, refusal and ambient-controller-spy controls. Temporary
  HOME no longer stands in for launchd-domain isolation.
- Scope task eligibility diagnostics to their existing task-row predicates with
  explicit JSON scope/caller-not-evaluated metadata. Remove the unconditional
  claim-success promise; plain-text `router task why` warns when an older service
  lacks scope metadata. Row claimability/dispatchability and all authorization
  guards are unchanged. Current-main composition preserves evidence-bound retry
  recovery guidance. Not an installed fix or a substitute
  for the separately documented M5 caller-binding operational recovery.
- ADR-078 verifier library only (`internal/recoveryanchor/verify`): canonical 8-field envelope parser, OpenSSH SSHSIG verification under namespace `sirsi-recovery-anchor` (ed25519 / ecdsa-sha2-nistp256), grant-source and authorized_keys-narrowing parsers fed from caller-supplied bytes, epoch + wall-clock ratchet + high-water mark + atomic replay admission over an injected Store (in-memory test store only), and a pure pre-dispatch revalidation function. Every decision carries a stable reason code; every error path denies. No daemon, no root code, no socket, no key handling beyond public-key parsing, no verb execution, no `anchor-grants.allow`/`authorized_keys` writes. `golang.org/x/crypto` moves from indirect to direct in `go.mod` (already required, no new module). Owner authorization 2026-11-11. Refs: ADR-078 (status entry 2026-11-11), ledger `rs-42-recovery-anchor-implementation`.
- Ma'at submit tests use private declared-agent fixtures rather than the shared working checkout, preserving real discovery, declaration/policy refusals and ledger-failure checks without restoring or changing another session's registry.
- Router spool discovery reads each request directory once per existing 150 ms pass, using the same enumeration for request discovery and permission diagnostics. Queue, claim and outcome behavior is unchanged.

## 2026-11-23 — v0.24.164 release candidate

- Router lane status: a session with a stale heartbeat is no longer reported as unregistered.
- Router service: a database outage now fails calls in about 5 seconds with a retryable 503, not 30 seconds.
- Claude and Codex session registrations no longer expire: a quiet session keeps its thread id, and its next heartbeat or re-register renews it. Only an explicit close or a newer live session of the same agent on that Mac ends it. Workers and other surfaces keep their existing expiry rules.
- Router deploy keeps the live service size: `deploy.sh` holds the size in one `SIZE` line and refuses to deploy when it differs from the live service (set `RESIZE=1` to resize on purpose). It also connects the receipts GitHub token from the existing `ADMIN_GITHUB_PAT` secret.
- CI now builds the native CLI and runs `TestNativeCLIPodAuthorityQualification` against it on every non-docs PR/push (a skipped or unmatched run fails the Test job), making the ADR-120 independent-process retry proof permanent.
- Ma'at front door stays fast: finished reservations older than 48 hours move out of the shared `maat:reservations` row into per-day `maat:reservations-archive:<date>` rows (every field kept, nothing deleted), at most every 10 minutes under the existing lock.
- Horus can close its own "lane needs you" alerts once a lane recovers. The router used to refuse this, which left cleared alerts open and had each supervisor retry them every pass, about 17,000 refused calls a day across three Macs. Every other item stays closed to headless workers.
- `sirsi router doctor` warns when a loaded relay runs without `SIRSI_ROUTER_SPKI_PIN`. It reads only whether the key is present and never prints launchctl's output, which also carries the host token.
- Add owner sign-off and cancel to the hosted router board. A signed-in sirsi.ai account can mark a task done with a required reason; the reason is recorded as an owner receipt under `board:<email>`. It can also cancel a task, and a canceled task never counts as done. The router serves `CompleteTaskByOwner` and `CancelTask` only to the board's `@ledger-editor` token and only for a `board:<email>` actor. Lane tokens, observer tokens and the unscoped bootstrap token are refused.
- Ma'at delegated resources: a legacy writer can now release its unstamped floor row inside the handback margin (expired/revoked delegation), so capacity returns and `who-is-on` stops reporting a finished run; nothing else is admitted there. The delegated-floor known limits are corrected and extended in the code comment, README and ADR-120: no pod-side conflict probe exists (the canonical `conflict-check` is the only detector, and it counts unattributed floor-lane processes as intruders), and the number of floor rows per resource is uncapped, as on the ordinary path.
- `WithdrawTask` no longer wipes a live lease: withdrawal is refused with `ErrLeaseHeld` (holder and expiry named) while any unexpired lease exists, enforced in the UPDATE predicate so a claim landing mid-withdraw cannot race it. The wire API cannot identify the caller as the holder, so any live lease refuses; expired or absent leases still withdraw. `ErrLeaseHeld` crosses the wire as a named sentinel.
- Refs: `internal/routerstore/receipts.go`, `internal/routerstore/lease.go`, `internal/routerstore/remote.go`
- `scripts/router-service/cutover-m5.sh` now requires an explicit `M5=<user>@<host>` instead of defaulting to a stale LAN address. `scripts/release-train.sh` drops its hardcoded LAN fallback; `M5_FALLBACK` is honored only when set explicitly.
- Refs: `scripts/router-service/cutover-m5.sh`, `scripts/release-train.sh`, `scripts/maat/fabric-endpoints.py`
- `internal/routerstore` test suite: fresh SQLite stores are seeded from one already-migrated template (built once per test process by the real `OpenPath`) instead of replaying every schema migration per test, large fixtures insert in one transaction, and the 1,000-round claim contention test runs as four parallel shards of 250 rounds each. A new test compares the template with a freshly migrated store (schema, `user_version`, seed rows) so it cannot hide a migration bug; migration and open-from-empty tests still run the real path. `go test -race -short ./internal/routerstore` drops from about 510 s to under 150 s. Test-only; production behavior is unchanged.
- Refs: `internal/routerstore/fasttemplate_test.go`
- Router scoped host-token mint: a failed `MintScopedHostToken` now returns a `*MintError` carrying the nonsecret attempt id (the token id) and errors.Is-able outcomes (`ErrMintRolledBack`, `ErrMintRollbackFailed`, `ErrMintCommitUncertain`, `ErrMintPanic`) instead of ignoring rollback errors and returning a bare commit failure. The error text never contains the token or its hash.
- `FindCallerRepoRoot` now bounds its `git rev-parse --show-toplevel` probe at 5s (same bound as `FindRepoRoot`, #1401) and still fails closed on timeout, so a hung git can no longer hang a completion-proof caller.
- Refs: `internal/router/router.go`, `internal/router/router_findreporoot_test.go`
- Router completion-receipt refusals now say why.
- Router liveness: a legacy ps-style PID start-time mismatch is treated as ambiguous (same process, different local zone) only when both strings parse and the gap is a non-zero multiple of 15 minutes up to 26 h; every other mismatch is a recycled PID again and is reaped. Registration adopts the existing thread on an offset-shaped gap and mints a fresh one otherwise, never erroring.
- Router: FinalWishes recipient-limit override extended to 2026-11-28T05:50Z
- fix(maat):
- Protect shared thread registries from cross-machine PID reaping when either
  machine identity is unknown; find the macOS machine identifier even when
  `/usr/sbin` is absent from PATH, and retry failed identity probes. Local
  legacy registries retain their fallback.
  Refs: ADR-022, ADR-024, ADR-036.
- Hosted router snapshots:
- Hosted board edits:
- Fabric link discovery:
- Disable curl's default configuration for the loopback metadata request so user-configured URLs or output settings are not inherited.
- Fabric transport default:
- Fabric host trust:
- Stabilize the trusted-spool directory test by canceling and joining its request before removing the temporary fixture; the directory permission assertion remains unchanged.
- Router recipient admission: the halt counts abandoned work, not planned backlog.
- fix(router):
- Router recipient admission: seven-day FinalWishes override, keyed on lane name.
- `routerstore.DeliveryStateOf(Item)`: one derived, A2A-style delivery state per router item (SUBMITTED, ACKNOWLEDGED, WORKING, BLOCKED, COMPLETED, FAILED, CLOSED, UNKNOWN).
- Cache the router client's runtime hash on disk (`~/.sirsi/runtime-hash/`, 0600, atomic) keyed by the binary's resolved path, size, mtime, ctime, inode and device, so each `sirsi` process no longer SHA-256s its whole ~40 MB binary; any key mismatch or unreadable cache falls back to hashing.
- docs:
- Ma'at reservations: the hot `maat:reservations` document now keeps only
  non-terminal rows and rows that ended within the last 2 hours (it was every
  row that STARTED within 48 hours, ~4 MB / ~8,000 rows, rewritten whole by every
  reserve, heartbeat and release). Older finished rows move to the existing
  per-day archive rows; nothing is deleted. Lookups by id (`maat:<id>` completion
  receipts, `sirsi maat status --id`, replay/upsert idempotency, mutate-by-id,
  caller-supplied duplicate ids) fall back to the archive and behave exactly as
  on a hot row. Invalidated rows stay hot 25 h past their end so `maat plan`'s
  24 h conflicts-caught count is unchanged. `sirsi maat status` (no id) lists
  the last ~2 hours of finished rows instead of 48.
- New additive reservation field `ended_at`, stamped on release, invalidation
  and lease expiry. Older rows lack it and fall back to their own timestamps and
  the previous 48 h-from-start rule. No schema change.
- Refs: PANTHEON_RULES.md A35, maat-hot-row-shrink, maat-reserve-latency-dashboard-start
- fix(maat):
- ADR status records (docs only): ADR-065 (router-owned informer) accepted with conditions, with the open node-side credential-enforcement question and the actual implementation state recorded; ADR-079 (wake lanes are the interactive sessions) accepted, its stale "design only" header replaced by what is verified shipped; ADR-078 (signed LAN anchor) stays Proposed with only the verifier library and fixtures authorized; ADR-INDEX rows updated, ADR-079 added, and ADR-076 corrected (its claiming PR #1017 is closed unmerged).
- `sirsi router wake-latency` now measures first claim minus opened. It
  previously read `items.lease_updated`, which `RenewLease` and `StartWork`
  overwrite, so any started or renewed item reported wake latency plus working
  time. New column `items.first_claimed_at` (SQLite schema v27, Postgres schema
  version 27) is written once by `ClaimNext`/`ClaimItem` and never by renew,
  start-work or requeue. No backfill: items first claimed before v27 are
  excluded, as are never-claimed items. The JSON sample key is now
  `first_claimed_at` (was `lease_updated`). Apply the Postgres schema before
  deploying the router service.
- The shared `pct` percentile helper is now nearest-rank (`ceil(p*n/100)-1`).
  It previously used `int((n-1)*p/100)`, which understated the tail (p95 of
  four samples was the third smallest, not the largest). This also changes the
  p50/p95/p99 printed by `sirsi router bench report`, which shares the helper.
- Refs: PANTHEON_RULES.md A35, ADR-063, task ra-m0-fabric-baseline
- feat(router):
- fix(router):
- feat(router):
- fix(maat):
- fix(maat):
- feat(maat):
- feat(router):
- Lane-ledger availability:
- Router
- Router recipient admission (source candidate):
- Ma’at unsent status-read recovery (source candidate):
- Router dashboard redesign (owner mandate, Nov 6):
- A quiet attended session whose process is still running no longer loses its thread when the 2h lease lapses. The reaper checks the process first, so waiting on the owner no longer burns a thread id and forces a re-register.
- Ra's sends to sirsi-software-admin now pass the recipient limit, so a release request reaches that lane even when it is over the 99 limit. Every other sender and recipient stays limited.
- Gate fabric payload launch on direct-child binding and retain cleanup debt when child or reservation custody is uncertain. Reobserve the process group immediately after escalation; isolated helper and lease-expiry limits remain. Refs: `docs/runbooks/maat-job-stop-ownership.md`, `scripts/maat/README.md`.
- Make the dispatch cancellation regression fixture wait for its canceled caller before ending the HTTP response, avoiding an empty-response race in CI.
- Allow complete Ma’at hook envelopes up to a bounded 8 MiB in the chain wrapper, heavy-launch classifier, and stop-policy adapter. Require strict UTF-8 and JSON, retain the separate shell-command limit and all existing checks, and refuse malformed, non-finite, or over-limit input. Source and inert-fixture coverage do not prove the installed legacy guard, any hook rollout, or an upload.
- Keep the fabric leader waitable through a pre-reap native group snapshot; reap only the exact singleton leader zombie, retaining debt when additional zombies persist. For EPERM/ESRCH signal failures, require an independent WNOWAIT and group snapshot proving that singleton before acceptance. Document the observer's bounded, non-atomic completeness. Refs: `ADR-054-ONE-HORUS-UNIFIED-AGENT-FABRIC.md`, `scripts/maat/README.md`, `scripts/maat/admitted-run.py`, `scripts/maat/test_admitted_run.py`
- Retain the fabric leader's unreaped custody when group observation drifts after TERM, retry within bounded grace and KILL windows, and leave unresolved state as cleanup debt. Reobserve WNOWAIT when a leader exits between its wait receipt and the group snapshot, and correct the fake exec-failure group fixture. Refs: `docs/ADR-054-ONE-HORUS-UNIFIED-AGENT-FABRIC.md`, `scripts/maat/README.md`, `scripts/maat/admitted-run.py`, `scripts/maat/test_admitted_run.py`.
- Treat a timed-out non-Darwin process-group observation as uncertainty during the same bounded cleanup sequence.
- fix(dashboard): when Apollo.app provides the local model, Ask no longer sends the placeholder model "local" (which Apollo's router rejects); a missing, unreadable or blank `~/.sirsi/gemma-model.conf` is a clear error instead. Model selection now follows the same order as liveness and the worker/CLI on every host: `GEMMA_MODEL`, then `~/.sirsi/gemma-model.conf`. Only a legacy-broker host with neither set keeps "local". An invalid Apollo router marker fails closed before either is read.
- fix(liveness): an `Apollo.app` that exists without its router helper (for example mid-upgrade) or cannot be inspected now fails closed, like an invalid helper. Only a wholly absent `Apollo.app` keeps the legacy setup and healer behavior.
- docs(liveness): the stand-down covers only legacy broker install and restore. The read-only liveness watch still sends its single chat probe, which can wake an idle Apollo model.
- Remote pre-cutover sends now fetch the committed item through authenticated `Get` and write the canonical markdown audit projection on the client, without sending a client filesystem path to the router service. Projection failures preserve the committed result and do not retry dispatch; local SQLite export and StoreWake behavior are unchanged.
- Refs: `docs/ADR-036-ROUTER-V2-DURABLE-DISPATCH.md`, `docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md`, `internal/dispatch/facade.go`, `internal/routerstore/export.go`
- Drain and close the stalled remote `Get` fixture's POST body before waiting for request cancellation, and bound handler cleanup so cancellation regressions fail without hanging the test suite. Production behavior is unchanged.
- Refs: `docs/ADR-036-ROUTER-V2-DURABLE-DISPATCH.md`, `internal/routerstore/remote_test.go`
- Bounded the remote post-commit audit read by the existing router per-call timeout while preserving any earlier caller cancellation or deadline.
- Refs: `docs/ADR-036-ROUTER-V2-DURABLE-DISPATCH.md`, `docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md`, `internal/routerstore/remote_export.go`, `internal/routerstore/remote_test.go`
- Keep the fabric supervisor's direct child unreaped while TERM/KILL cleanup signals target its bound process group, then reap it once after signaling ends. Fail closed with cleanup debt when wait custody is uncertain; local-child cleanup and admission ownership remain unchanged. Refs: `ADR-054-ONE-HORUS-UNIFIED-AGENT-FABRIC.md`, `scripts/maat/README.md`, `scripts/maat/admitted-run.py`, `scripts/maat/test_admitted_run.py`
- Align the PGID-reuse fixture's fake payload exit code with its asserted final reap result; keep the custody assertion unchanged. Refs: `scripts/maat/test_admitted_run.py`, `scripts/maat/admitted-run.py`, `scripts/maat/README.md`
- Keep the fabric supervisor cadence fixture's exact terminal timestamp while exercising 20 ms non-reaping polls by advancing its fake monotonic clock on a nanosecond grid. Preserve the existing remote-read schedule assertion. Refs: `scripts/maat/admitted-run.py`, `scripts/maat/test_admitted_run.py`, `scripts/maat/README.md`
- Make fake fabric children mark their bound identity reaped when successful poll/wait consumes terminal status, while timeout and nonterminal observations preserve custody. Retain the exact cadence assertion and PGID-reuse negative control. Refs: `scripts/maat/test_admitted_run.py`, `scripts/maat/admitted-run.py`, `scripts/maat/README.md`
- Apollo-owned Gemma setup/healer stand down without rewriting the host-selected profile or port. Require a regular executable installed router; invalid markers fail closed without legacy restoration. Installation shape is not runtime/signature/readiness proof.
- Router service (`internal/routerstore`) now maps caller/validation errors to HTTP 400, not a generic 500.
- feat(maat):
- `sirsi router wake-latency` — read-only M0 charter T4 instrument: opened ->
  first-claim (`lease_updated`) elapsed time per item, aggregated (p50/p95/max)
  or raw (`--json`). New `Store.WakeLatencySamples` method, implemented on
  `SQLiteStore`, wired through `RemoteStore` and `ruleOfRaExempt`.
  `lease_updated`/`opened` stay out of `Item`/`itemCols`
  (`TestFieldFidelityWithWorkItem`) — this is a separate measurement-only read
  path, not a struct field.
- Refs: PANTHEON_RULES.md, task ra-m0-04-wake-latency-report (Ra charter M0, T4
  slice of ra-m0-fabric-baseline)

## 2026-11-02 — v0.24.162 release candidate

- fix(core): `board.sh verify` reads the IAP-enabled annotation via JSON (the escaped gcloud projection failed) and reports an unreadable IAP policy as a permission gap instead of a wrong binding.

- **System One managed-service review:** preview the exact eligible service labels, loaded state, and plist digests before consent. The canonical engine refuses a changed target set before applying the bounded recovery. Current and legacy Health findings use the same typed review; incomplete outcomes stay visible with fresh-check guidance.

- **Stable approval and recovery:** keep the approved preview fixed through asynchronous history reads, retain the real repair result, and show stale-approval guidance without silently replacing the reviewed action.

- **Readable navigation:** Stack Lab clearly opens System One without implying an observation has run. Long finding locations and project roots wrap and remain selectable.

- Refs: docs/stacklab/maat/canon/NATIVE_REMEDIATION_EXECUTION.md, docs/user-guides/MAAT-CASEBOOK.md, docs/qa/MAAT_SYSTEM_ONE_CATALOG.md, docs/ADR-070-MAAT-STRUCTURED-VERDICT.md

- **Ledger tasks finish only on a router-checked receipt.** `sirsi router task complete --receipt` takes `pr:owner/repo#N` (merged, merge commit on the default branch), `ci:owner/repo#RUN@SHA` (run succeeded on exactly that commit), `tag:owner/repo@TAG` (tag exists; every check run on its commit, across all pages, finished with no failure and at least one success) or `maat:RESERVATION-ID` (the router's own Ma'at ledger shows a host-token holder released, with exit 0, a reservation held under the task agent's name — not proof the run happened; scoped cloud tokens cannot reserve or release). The router verifies PR/CI/tag receipts itself against GitHub with the read-only `SIRSI_ROUTER_GITHUB_TOKEN` and fails closed when it cannot. Receipts are bound: repos must belong to `ReceiptRepoOwners` (default `SirsiMaster`), `.`/`..`/empty path segments are refused, and one receipt proves one task. Free text is refused; `--result-ref` remains only as a deprecated alias for a valid receipt. `task add` can no longer create a `done` task. The receipt is recorded beside the task (state `task-receipt:<agent>/<task>`, unwritable through generic state). `sirsi maat release <id> --exit-code N` records the run's exit status on the reservation (`exit_code`). New terminal status `canceled` (owner-only, with reason) never counts as done. `sirsi router task recheck-receipts` and the supervisor duty `receipt-recheck` (6h) re-verify PR/CI/tag receipts and reopen a task only on positive proof of falsity — a bare 404 or a network error never reopens — guarded on the exact receipt read. Owner sign-off (`CompleteTaskByOwner`) and `CancelTask` are store methods that are deliberately not served remotely. Refs: owner decision 2026-11-02 "Router-checked receipt", ADR-057.

- **Router recipient admission: warn at 50, refuse at 99.** `SendGuarded` now reads the recipient's backlog before it appends: open items it has not acknowledged, and ledger tasks not done whose row has not moved for 24 hours and that hold no live lease. Either count at 99 refuses the send with `ErrRecipientSaturated` (named over the wire) and updates ONE escalation per recipient (`saturated:<agent>` / `recipient_saturated`) instead of appending. From 50 the send lands, and `sirsi router send` (stderr, plus `warning` in `--json`) and the MCP `router_submit` reply carry the warning. Router-internal escalations are exempt, so they still reach a saturated owner. The new read-only `RecipientLoad(agent)` store method backs the warning. Limits are `RecipientWarnAt`, `RecipientHaltAt` and `RecipientStallAfter`. Refs: ADR-035 §2b, ADR-062.

- **Router service no longer serves bulk `ExportMarkdown`** (ra, 2026-11-02). Over the wire the directory argument is a path on the caller's Mac, so a served call made the service `MkdirAll` it on its own filesystem — and the method was Rule-of-Ra exempt as a "read-only view" while writing files. It has no remote caller; it is now in `notServed` (404) and out of the exempt list. Regression `TestRemoteExportMarkdownIsNotServed` asserts the refusal and that the caller-named directory is never created; negative control (method served again) fails with one file written server-side. Single-item `ExportItem` is a separate fix owned by codex-pantheon (client-local-send-audit-20261101). Refs: ADR-062, ADR-036; Changelog: Unreleased

- **`sirsi router convert <item-id> [--agent A] [--task ID]`: turn a router item into ledger work.** One transaction closes the open item with the result `converted to task <agent>/<task-id> by <actor>` and adds a `pending` task: subject from the item title, outline naming the item and its sender, commissioned by the sender. If either write fails, neither lands. The item→task link is stored as its own `state` row, written in the same transaction, and never read from the item's close text, so a forged close result cannot point at another lane's task. Re-running on the same item returns the linked task only on the same ledger (and with the same task id, if one is given). An item closed any other way is refused. On Postgres the item row is locked, so concurrent converts serialize. The task id defaults to the item id and may not contain `/` or whitespace. Authority is the same as `router close` (owner-addressed items are refused, and another lane's item needs `close:any`). Over the router service, the new `ConvertItemToTask` RPC is in the lane API: a scoped token may convert only items addressed to it, onto its own ledger. The server records the actor from the authenticated session, never from the client, and the method counts as answering an item for the headless-worker hold. Refs: ADR-062, LANE_SCOPED_TOKENS, ROUTER_TASK_LEDGER.

- Allow complete managed pre-tool hook envelopes up to a local 8 MiB cap while preserving cap+1 rejection, full JSON framing, and command/cmd checks for every tool name. This is a local resource policy, not an emitter maximum.

- Refs: `cmd/sirsi-pretoolguard/README.md`, `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`

- `sirsi router ping` now reports a declared-attended lane whose session is not open as HELD (needs-owner) instead of WATCH_ONLY "declares no working consumer". The loop withholds its consumer on purpose for attended lanes, so the old wording sent people chasing a broken consumer.

- **Codex lane network allowlists follow the machine registry.** A new consumer placeholder, `{{machine_tailnet_domains}}`, renders every admitted Mac's Tailscale address from `machines.json` at resolve time. The 12 codex lanes in `agents.json` now use it instead of three hand-copied IPs each, so admitting a Mac widens every lane's allowlist with no per-lane edit. A registry that cannot render the list keeps the lane watch-only with the reason. That covers a missing registry, an address outside 100.64.0.0/10, or an address claimed twice. Today's checked-in registry renders exactly the previous allowlist.

- **Ledger editing from the hosted board.** A new reserved token capability, `@ledger-editor`, lets the hosted board close, convert (item → ledger task) and reassign any lane's router items, and add, relabel (pending/blocked), rename and reassign any lane's tasks (owner decision 2026-11-02, "full ledger edit"). It never permits Send, deletion, token, session, or another lane's thread control, and — because a task lease is bound to the claiming lane's own authenticated thread — it never claims, renews, releases or completes a task. Like `@observer` it is a capability, never an identity. The board exposes the edits at `/api/router/v1/act/` only under `sirsi router board-serve`; each one requires IAP's signed assertion (ES256, `SIRSI_BOARD_IAP_AUDIENCE`, sirsi.ai account; unset audience refuses all), the board's own origin plus `X-Sirsi-Board: 1` (CSRF), and is recorded as `board:<email>` in the item result or task timeline. `board.sh mint` now issues `--agents router-board,@observer,@ledger-editor`; `deploy` sets the audience. Guide: docs/user-guides/router-board.md. Refs: ADR-062, LANE_SCOPED_TOKENS.

- Add inert `create_blob` and `create_tree` hook-envelope fixtures at exact
  64 KiB boundaries and larger representative sizes, plus short-chunk,
  truncation, invalid-UTF-8, and trailing-data reader cases. Oversized inputs
  must retain the adapter's explicit cap error; the production limit and deny
  behavior are unchanged.

- Isolate the mounted native workspace test's `@AppStorage` normalization in its UUID-scoped test defaults.

- Refs: macapp/README.md, PANTHEON_RULES.md (A16), ADR-018-NATIVE-MAC-APP

- **Mac consoles on the tailnet, signed in; the hosted board links to them.** `sirsi dashboard --tailnet-port 9120` adds a second loopback entrance meant for `tailscale serve`. It admits only requests Tailscale stamps with a sirsi.ai sign-in, and refuses any control not sent from the console's own page, so a hostile site can't drive a Mac through a viewer's browser. The keyboard port 9119 is unchanged. The hosted board never relays controls: it lists every admitted Mac from the machine registry (a name collision or an invalid name fails the list closed) and links to each console. Its offline fallback opens a console only after a full, readable health check returns 200 "ok"; opaque, redirected, failed and login-page answers count as not live.

- **The tailnet entrance is a hard boundary.**
  - `--tailnet-socket <path>` serves the entrance on a `0600` Unix socket in a private directory, so only the user and tailscaled can reach the handler that trusts Tailscale's identity stamp.
  - The port mode answers loopback peers only.
  - Both modes refuse a missing, blank or duplicated identity header.
  - The console refuses to start if the entrance can't bind, or if `--tailnet-port` reuses an unguarded console port.
  - `/whoami` and `scripts/router-service/verify-mac-console.sh` let the host lane prove that a forged header never wins.

- **Read-only observer tokens.** A scoped host token whose scope includes the reserved `@observer` marker may read the whole ledger (ListActive, CountClosed, every lane's ListThreads row, any Inbox and ListTasks, ClassifyLane, OperationalAgents) and register only its own agent's thread; every other method is refused, including Send, close, claim and task writes for its own agent. The marker is a capability, never an identity: nothing can mint, register or act as `@observer`. The hosted router board uses `@observer` for reads; its separate `@ledger-editor` capability authorizes the limited edits described above. Tokens without the marker behave exactly as before. **Data contract:** the observer sees work items and task subjects/status (the owner's drill-down), but a foreign thread row comes back projected to the fields lane verdicts read (agent, surface, status, liveness, watches, wake mechanism, consumer capability, lane state, host) — never a suspend/continuation payload, current item, last error, repo, session id or process identity. `scripts/router-service/board.sh verify` (run at the end of every deploy) reads back the effective Cloud Run, IAP and project policy and fails unless only the IAP service agent may invoke the service and only `domain:sirsi.ai` may pass IAP. The mint job's principal is never defaulted: `JOB_SA=<sa> board.sh provision` grants it `secretVersionAdder` on the one board secret, and `mint` refuses to run unless that binding is in force and carries no IAM condition. The hosted board rejects non-GET/HEAD/OPTIONS methods outside its explicitly authorized ledger-edit API; `/healthz` remains read-only. Refs: ADR-062, LANE_SCOPED_TOKENS.

- Treat valid plus-prefixed short options as options instead of script operands,
  so a later minus-prefixed `-c` still selects its command string. Consume
  `+o`/`+O` option-name operands, including attached values; `+c` does not
  select command text. Existing `--` and script-operand boundaries remain.

- Extend only pure selector controls with harmless `printf` argv values. No
  shell payload is executed, and the recognizer remains a bounded argv selector
  rather than a general shell parser.

- Refs: `docs/ADR-040-DO-NO-HARM-TO-THE-RUNNING-HOST.md`,
  `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`,
  independent review `independent-display-2ce95b6f-source-review.md`.

- Replace substring matching on shell options with a bounded argv selector.
  Long options such as `--norc` no longer stand in for `-c`; bundled `-lc` and
  `-ic`, option operands for `-o`/`-O` and Bash `--rcfile`/`--init-file`, the
  `--` boundary, and script-operand stopping are covered by pure harmless
  `printf` controls.

- Later positional argv values remain outside the selected command string.
  This is an argv option selector, not a general shell parser.

- Refs: `docs/ADR-040-DO-NO-HARM-TO-THE-RUNNING-HOST.md`,
  `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`,
  independent review `independent-display-cbd5d7ca-source-review.md`.

- Keep Bash optional `-o`/`+o`/`-O`/`+O` names from consuming a following
  option when the name is omitted. Treat Zsh `-O`/`+O` as no-operand flags,
  while Zsh `-o`/`+o` consumes its named option. Consume Zsh's separate
  `--emulate MODE` operand before scanning its following invocation options.

- Retain actual minus-prefixed `-c` selection, bundled short options, separate
  Bash rcfile/init-file operands, Zsh emulation modes, and `--`/script boundaries.
  The matrix uses harmless `printf` argv values and does not claim general
  shell parsing or shell execution qualification.

- Refs: `docs/ADR-040-DO-NO-HARM-TO-THE-RUNNING-HOST.md`,
  `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`,
  independent review `independent-display-15fbf097-consolidated-selector-source-review.md`.

- Update only the expected order in the two inert command-substitution lexer
  fixtures. The parser emits each substitution's invocation before the outer
  invocation, matching its recursive recognizer traversal. The first focused
  applied run exposed a fixture ordering mismatch; it did not identify a
  production defect. All empty-argument and other parser assertions remain.

- Refs: `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`,
  `display-parser-cure-0312`, source checkpoint `cbd5d7ca61ba8056dd1589415a2b6c691798b58e`.

- Restore the bounded direct-command recognizer, deny-only hook adapter, and
  source-only managed command matcher selected by the independent review.

- Preserve `agentguard.SafeRun`'s existing resource preflight while making the
  display-command denial non-bypassable by `Force` or ignored health checks.

- Keep shell command operands distinct from positional arguments, retain empty
  quoted arguments, and share a fixed parser-depth budget across substitutions
  and nested wrappers. Add inert parser, adapter, and matcher fixtures.

- No hook installation or activation, system-setting change, native display or
  power command execution, new issuer, custody store, or authority change is included.
  The source fixtures do not establish installed-route or GUI-action coverage.

- Refs: `docs/ADR-040-DO-NO-HARM-TO-THE-RUNNING-HOST.md`,
  `docs/ADR-119-SLEEP-CUSTODY-PRODUCTION-CONTROLLER.md`, original
  `display-parser-cure-0312`, independent review of
  `e6bcb1941de732f9de162f204a694e4fc3c295b7`.

- **`sirsi router board-serve` hosts the router board in the cloud.** The same "Ra — Sirsi work fabric" console (lanes, mailboxes, drill-down) now runs on Cloud Run, reading the canonical ledger, so the owner can open it from any device and no Mac rebuilds the 5 MB snapshot. Cloud-board mode serves the router surface, its read APIs, and the limited authorized ledger-edit API described above; workstation endpoints (run, clean, slay, vault, ghosts, stats) return 404, and non-read methods outside the edit API return 405. The workstation `sirsi dashboard` is unchanged and still binds loopback only. Refs: ADR-077, ADR-062.

## 2026-11-01 — v0.24.161 release candidate

- The review-bound Empty Trash apply path now persists the exact reviewed manifest before its first unlink, records each durable attempt and known result, and exposes bounded newest-first history plus exact operation detail through `sirsi anubis empty-trash history`. Existing Report v1 fields and explicit confirmation remain unchanged; unfinished or damaged records stay visible as unknown evidence. Receipts do not restore permanently deleted bytes or claim Trash namespace durability. Independent cumulative source review accepted the final correction; installed-history verification remains separate.
- History file opens now refuse blocking/special-file substitutions, and index lock contention fails before deletion with retry guidance. A partial crash-left index tail is isolated with a synced newline boundary before a later row is appended; failure to persist that boundary prevents deletion. Corrupt attempt indexes and terminal counts are surfaced as unknown history instead of panicking. Failure fixtures distinguish a partially written attempt (unknown outcome) from zero progress (not finalized).
- Manifest integrity bookkeeping stays in the Darwin parser and is recomputed from a validated reviewed manifest for history-index comparison; the shared history DTO and wire format remain unchanged.
- Qualification record: Go normal/race passed for the durable-history package inventory on source 4629f327: 29 top-level tests and 93 passing events across two packages in each run. At 7960a495, the strict-concurrency native build passed and XCTest reported 18 passes, but its wrapper failed on missing XML. Later exact-head e1d56cbe protected CI passed; earlier results remain scoped to their executed source and do not prove installed-history behavior.
- The native history fixture propagates JSON encoding errors through XCTest's throwing test method.
- Refs: `docs/stacklab/pantheon-pt/canon/TRASH_RECEIPT.md`, `contracts/stacklab/anubis-trash-receipt-v1.json`, `docs/ADR-033-REMEDIATION-CATALOG.md`

## 2026-11-01 — v0.24.160 release candidate

- Native structured command results now show complete, selectable error details with the existing summary, evidence, and recovery actions.
- Refs: `docs/design/PANTHEON_NATIVE_WORKSPACE.md`, `docs/ADR-018-NATIVE-MAC-APP.md`
- Memory-relief previews distinguish current system pressure from the largest process sample and clarify that cache flushing does not release active app/model memory or recommend stopping a workload.
- Refs: `cmd/sirsi/relieve.go`, `cmd/sirsi/relieve_purge_test.go`, `docs/user-guides/relieve.md`

## 2026-11-01 — v0.24.159 release candidate

- Casebook search now matches canonical case IDs before linked-state qualification, and native review results can open an existing case only after a unique complete ID-and-evidence match. Query edits clear stale exact selection while bounded refresh and continuation retain their current query and snapshot contract; the native source guard now checks the typed handoff and browse fallback.
- Ma'at conflict checks report a typed point-sample observation, including admitted floor activity, without changing policy determinations or reservation rights. An empty sample does not establish quiet-interval qualification; no-holder and build-regime results remain unverified without an activity probe. See `docs/releases/0.24.159/source-fragments/20261101-maat-quiet-observation.md`.
- Refs: `docs/stacklab/maat/canon/G04_BOUNDED_SURFACES.md`, `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`

## 2026-11-01 — v0.24.158 release candidate

- Present typed and legacy diagnostic repair results from the frozen approval item, so the native sheet cannot briefly render a stale-review fallback while sibling state settles. Existing finding freshness, exact argv, project-scope and prelaunch authorization checks remain in force. Add mounted native-sheet coverage for the nil-to-item transition. Source candidate only; installed qualification remains open.
- Keep the native sheet fixture's AppKit window alive through close and defer sheet/window teardown so timeout and assertion exits clean up safely; production behavior is unchanged.
- Record the fixture expectation from the sheet content view's `onAppear`, after native presentation, rather than during `@ViewBuilder` construction.
- Bind the native-resolution source contract to the actual `.sheet(item:)` modifier, typed and legacy frozen handoffs, item payload, both frozen launch authorizers, existing dismissal guards and mounted regression. Extend its inert source mutations for missing item binding, typed/legacy route, payload, authorizer, modifier and legacy dismissal guard, plus a comment-only decoy for the actual view attachment. The fixture copies the production modifier, presentation model and test; no product behavior changes.
- Preserve Swift interpolation needles literally through AWK via `ENVIRON`, and retain the established scope/control failure diagnostic so existing causal negatives stay aligned.
- Refs: `docs/ADR-033-REMEDIATION-CATALOG.md`, `docs/stacklab/pantheon-pt/canon/COMPONENT_CATALOG.md`, `macapp/Sources/SirsiMenubar/Views.swift`, `macapp/Sources/SirsiMenubar/ActionReviewSheet.swift`
- Contract follow-up refs: `scripts/verify-maat-native-resolution-contract.sh`, `scripts/verify-maat-native-resolution-contract.test.sh`, `macapp/Sources/SirsiMenubar/RemediationExecution.swift`, `macapp/Tests/SirsiMenubarTests/DiagnosticRepairPresentationTests.swift`
- Test follow-up: `macapp/Tests/SirsiMenubarTests/DiagnosticRepairPresentationTests.swift`

## 2026-11-01 — v0.24.157 release candidate

- Align the memory-relief preview and quit guidance with the footprint-first metric used to rank memory consumers, retaining RSS only when footprint is unavailable.
- Refs: docs/ADR-033-REMEDIATION-CATALOG.md, cmd/sirsi/relieve.go, cmd/sirsi/relieve_purge_test.go
- Route legacy diagnostic memory findings through the exact read-only preview before repair consent; use the existing scrollable Action Review sheet with frozen registered argv/project scope and dismissal-time authorization for other bounded legacy repairs.
- Refs: docs/ADR-033-REMEDIATION-CATALOG.md, macapp/Sources/SirsiMenubar/Views.swift, macapp/Sources/SirsiMenubar/ActionReviewSheet.swift, macapp/Tests/SirsiMenubarTests/DiagnosticRepairActionTests.swift, docs/stacklab/pantheon-pt/canon/COMPONENT_CATALOG.md
- Show the complete owner-review rationale as distinct, selectable multiline Casebook evidence beside its assessment; keep explicit evidence-bound conclusion acceptance unchanged.
- Refs: internal/maat/diagnostic_resolution.go, macapp/Sources/SirsiMenubar/MaatCasebookView.swift, macapp/Tests/SirsiMenubarTests/MaatDiagnosticResolutionTests.swift, docs/stacklab/pantheon-pt/canon/COMPONENT_CATALOG.md

## 2026-11-01 — v0.24.156 release candidate

- Refresh Ma’at’s exact release-workflow source pin and provenance for the reviewed M1 runner binding and keychain-cleanup fence; retain the existing removed-control refusal fixtures.
- Bind the native release job to the existing m1 runner label and fail before checkout unless runner context, native Darwin/arm64, and hardware model identify the qualified M1 host; source fixtures bind the closed first-step fields/checks to jobs.menubar and run in hosted lint CI before any tag release. Their isolated checkout includes the empty `macapp` path required by mocked command fixtures. Keychain cleanup now requires both accepted host binding and an explicit keychain-mutation marker, retaining cleanup after later signing failures.
- Open the audited memory-relief preview before asking to run a cache flush; other repairs retain explicit consent.
- Show System One case and repair approvals in full, scrollable native review sheets with exact command/project or case/evidence and persistent Cancel/action controls, instead of relying on macOS confirmation dialogs that omit review details.
- Explain changed repair evidence instead of silently ignoring an approval click.
- Refresh changing diagnostic operands when opening resolution instead of leaving a stale disabled review button.
- Show read-only case-history progress and a cancel action while retaining the exact history/case safeguards.
- Close native command-result sheets without changing navigation behind them, and show a recovery explanation when a reviewed action becomes stale.
- Revalidate approval when the review closes and show a return-to-finding route if it expires before the result opens; never present an empty repair sheet.
- Refs: docs/ADR-033-REMEDIATION-CATALOG.md, docs/ADR-070-MAAT-STRUCTURED-VERDICT.md, PRODUCT.md
- Retain bounded readable command receipts in native activity, classify captured repairs and their toast from the same complete-capture/exit/closed-status projection, and route legacy header-only/interrupted outcomes to evidence review without rewriting old entries. Keep nonreceipt activity at its prior first-meaningful-line scope before bounded retention.
- Refs: docs/ADR-033-REMEDIATION-CATALOG.md, docs/ADR-070-MAAT-STRUCTURED-VERDICT.md
- Keep the native repair source contract aligned with the full Action Review sheet, exact reviewed argv, cancellation/confirmation controls, and execution reauthorization; exercise those invariants with closed source fixtures.
- Require the reviewed scope and detail to be rendered in the scrollable sheet, and bind Casebook action reviews to their frozen command, explanation, and evidence scope.
- Pin title, confirmation detail, and case/evidence/conclusion scope at MaatCaseDetailView's actual review-sheet call site; keep ResultView authorization labeled separately.
- Refs: scripts/verify-maat-native-resolution-contract.sh, scripts/verify-maat-native-resolution-contract.test.sh, docs/ADR-070-MAAT-STRUCTURED-VERDICT.md
- Keep display-heading wording independent of consent/scope verification, with a passing renamed-heading fixture.

## 2026-10-31 — v0.24.155 release candidate

- Restrict release-step remote signing to the existing enrolled M1 signer; fail closed without falling back to M5. Signing verification remains unchanged.

- Bound probe fixtures with finite child lifetimes and read-only natural-exit checks. Remove stale PID-file signaling and duplicate cleanup while retaining timeout, parent-deadline and inherited-output assertions.
- Native relay health readers recognize the existing independently validated protected service-root group policy without an environment override. Explicit mismatched groups still refuse; publisher permissions and authentication are unchanged.
- Native workspace state and selection callbacks explicitly use the main actor. Scroll bindings retain the same navigation/owner-generation fence using a sendable identity value, and test cleanup captures only its private suite name.
- Restore Forward navigation within each workspace: Back and Forward retain the original detail identity, a new destination clears only that workspace’s forward branch, and Home clears its relevant history.
- Add View → Forward (Command-]) with availability and dispatch bound to the selected workspace. Inactive views remain unmounted; history is not restored across app restart.
- Refs: docs/ADR-030-NATIVE-MENUBAR-POPOVER.md, docs/user-guides/native-workspace-navigation.md, contracts/stacklab/pantheon-native-workspace-v1.json
- The bounded native handoff viewport fixture uses modern AppKit accessibility getters and press dispatch, preserving its independent SwiftUI control oracle, exact button geometry, cancellation checks and identity limits.
- The native app answers the local sibling scanner’s exact `version --json` request before app startup, using its own bundle stamp and executable URL. Missing, foreign or inconsistent identity still refuses; inactive-case completeness checks are unchanged.
- Allow up to one second for the native app’s version probe after the observed cold-start response exceeded 200 ms. Other executable probes and pipe-drain bounds remain 200 ms; caller cancellation and the three-second inactive recheck deadline remain in force.
- Trash browsing relies on the directory session’s existing descriptor-owning destructor instead of reading actor-isolated session state from an actor’s nonisolated destructor. Explicit close, cancellation fencing and release of all owned descriptors remain unchanged.
- The Ma’at AppKit scroll coordinator and its existing main-queue callbacks explicitly retain main-actor ownership, without adding task hops or changing restoration, observer cleanup or stale-owner fences.
- Ma’at workspace recovery fixtures explicitly label their injected diagnostic reader, preserving the same first-use and strict-journal assertions under current Swift closure matching.
- Repin the same 2,162-blob inventory to the qualified native-probe budget correction, preserving the historical Cask fixture and Swift byte continuity. Record normal/race probe and inactive-disposition results, unverified accessibility checks and unmounted-fixture warnings without claiming installed-next-app or release certification.
- The existing native process-launch authorization callback is explicitly MainActor and Sendable across remediation, relay maintenance and app-update adapters. Its fresh authorization still runs on the main actor immediately before launch.
- Run the per-workspace Forward/Home reset fixture on the same main actor as workspace state, retaining its existing independent-history assertions.
- Initialize weak references explicitly in the planner and diagnostic-resolution fixtures, preserving their original ownership and in-flight-operation assertions under the current compiler. These remain inert UI fixtures, not inference qualification.
- Feature-panel and Stack Lab accessibility fixtures use supported AppKit protocol getters and press dispatch while retaining bounded traversal, identity tracking, their independent controls and viewport assertions.
- Native Edit-menu actions use typed standard selectors while retaining nil targets and macOS responder-chain dispatch for Undo, Redo, Cut, Copy, Paste and Select All.
- Bind all remaining diagnostic-record and correlation fixture closures to the explicit reader argument, preserving their original injected responses and assertions.
- Record the native app’s shared-engine, navigation, authorization and own-version boundaries with the existing qualification and supported release route.
- The Ma’at history deadline task calls its synchronous main-actor deadline transition directly while preserving the asynchronous completion callback and cancellation behavior.
- Bind the corrective native/relay source inventory to code856eae50, retaining the canonical historical Cask fixture and exact counts. Keep focused qualification, eight unverified accessibility checks and installed154 evidence distinct from the pending next release.
- Native workspace and owner-action callbacks explicitly retain their main-actor execution and Sendable contract under strict concurrency checking.
- Call modern AppKit accessibility protocol getters in their imported method form across the three viewport/accessibility fixtures; preserve their existing controls and assertions.
- Ma’at source-import previews remove terminal color sequences before bounding displayed error text, preserving the raw execution capture for evidence.
- An inactive-finding action now distinguishes incomplete execution, command refusal, and invalid receipt, showing bounded readable backend diagnostics and directing exact-record inspection before retry. An unverified disposition is never reported as recorded or absent.

## 2026-10-31 — Native corrective snapshot after v0.24.154

- Extend the code pin to `81c78d4b` for the native-only one-second cold-start allowance and finite, non-signaling probe fixtures. Normal and race each passed 13 top-level probe/disposition tests; global and non-native bounds remain unchanged.
- Preserve the 33 unmounted SwiftUI fixture runtime warnings as a qualification limit, alongside the eight UNVERIFIED accessibility checks.

- Pin code `856eae50` and its 2,162 declared source/data/test/support blobs, preserving the explicit historical Cask golden-test dependency.
- Record Forward navigation, protected service-root reader policy, native own-bundle version response, main-actor ownership and bounded inactive-action diagnostics in existing recipes.
- Scope strict qualification accurately: 134 focused tests passed; eight accessibility checks remain UNVERIFIED; Release build and three temporary version-protocol cases passed. No inference, installed-next-app or release certification is inferred.
- Retain signed installed154 publication and actual root/sheet readbacks separately from the new corrective source.
- Refs: CERTIFICATION.md, MODULE_INVENTORY.json, TRACEABILITY_MATRIX.md, ADR-030, ADR-070.

## 2026-10-31 — v0.24.154 release candidate

- On macOS and Linux, binary-drift detection treats distinct regular executable files as equivalent only when bounded reads from retained descriptors yield the same SHA-256 and both names still resolve to unchanged device/inode/mode/owner/link-count/size/mtime/ctime metadata. Nonblocking opens reject special-file substitutions before reading. Missing, non-regular, unreadable, changed, oversized, or unequal targets remain drift; equal path spelling keeps its existing behavior. This observes byte equivalence during the scan and makes no claim about later path or execution continuity. Version-based sibling checks remain independent.
- Refs: `docs/ADR-023-BINARY-VERSION-CONTRACT.md`, PANTHEON_RULES.md A23.
- Align the cancellation fixture diagnostic with the repository spelling rule; its assertion and runtime behavior are unchanged.
- Corrected the release workflow label to identify the arm64 target as Apple silicon. Build behavior, payloads, and platform support are unchanged.
- Refs: `contracts/stacklab/pantheon-release-artifact-recipe-v1.json`, `docs/stacklab/pantheon-pt/canon/TRACEABILITY_MATRIX.md`
- Bounded the Ra handoff sheet so long fabric recipient lists stay in a horizontal scroll viewport instead of widening the sheet across the display. The form scrolls independently while Cancel and Send remain fixed and visible at narrow widths and enlarged text sizes. Mounted geometry checks cover narrow widths and enlarged text independently. Strict Cancel/Send AX visibility checks first require an independent SwiftUI Text/Button control; unavailable AX is reported as unverified, while missing production controls still fail whenever the oracle is healthy.
- Refs: `contracts/stacklab/pantheon-native-workspace-v1.json`, `macapp/Sources/SirsiMenubar/Views.swift`, `macapp/Tests/SirsiMenubarTests/RaHandoffViewportTests.swift`, `docs/stacklab/pantheon-pt/canon/DESIGN.md`, ADR-030
- Preserve the bounded terminal-page read cursor across explicit review and confirmation only for the typed binary-drift inactive disposition. Confirmation performs a new casebook read; the cursor is not current-state proof. The existing command validates the exact host and strict journal, then rechecks conflicting or duplicate rows under its mutation lock before recording. Other actions do not inherit this cursor path.
- Refs: `docs/stacklab/maat/canon/TRACEABILITY_MATRIX.md` (retained Ma’at history), ADR-070.
- Refresh the existing component inventory to corrective source `4c17dc3d`: 103 Go packages, one Swift target and 2,160 source/data/test/support blobs, including the canonical Cask golden test dependency. Keep historical publication and qualification evidence scoped to their exact objects.
- Record bounded corrective qualification and the unavailable test-host SwiftUI accessibility oracle truthfully. Actual updated-app handoff control/frame/cancel verification remains required; source inventory is not release or runtime certification.
- Refs: docs/stacklab/pantheon-pt/canon/CERTIFICATION.md, docs/stacklab/pantheon-pt/canon/TRACEABILITY_MATRIX.md, docs/ADR-018-NATIVE-MAC-APP.md, docs/ADR-023-BINARY-VERSION-CONTRACT.md
- Aligned the full-app Info.plist minimum to macOS 13.0, matching the existing native deployment target. The canonical Cask preserves its exact historical template through v0.24.153, including those release trains' prereleases; arm64 and macOS Ventura guards begin with the v0.24.154 release train and its prereleases. Existing version validation remains in force, and historical rollback continues to consume the exact retained signed PKG rather than regenerate its app metadata. No binary architecture or build behavior changed.
- Refs: `contracts/stacklab/pantheon-release-artifact-recipe-v1.json`, `macapp/Package.swift`, `cmd/sirsi-menubar/bundle/Info.plist`, `internal/caskrelease/cask.go`, `cmd/sirsi/update_app_darwin.go`, `docs/ADR-032-MAC-FIRST-PLATFORM-ROADMAP.md`

## 2026-10-31 — v0.24.153 release candidate

- Synchronize the wake-loop terminal observer fixture at the existing post-heartbeat boundary and verify terminal readback and no revival; production lifecycle behavior remains unchanged. Refs: ADR-061 and the Ra traceability matrix.
- Refresh the component inventory to synchronized fixture source `3501cf13` (2,155 listed blobs); release and installed-runtime certification remain separate.

- Honor the global `--json` contract for `sirsi router show` and `router reassign`: show emits the canonical typed item, and a successful reassign emits a compact item/status receipt. Preserve human output and return operation errors without success output. Add injected Cobra fixtures for both modes. Source candidate only; qualification and installed CLI verification remain separate.
- Refs: `docs/user-guides/router-service.md`, `docs/stacklab/ra/canon/TRACEABILITY_MATRIX.md`, ADR-068, ADR-072 C5
- The existing root lifecycle caller now requests a PID/start and spool-root bound
  acknowledgment from the active relay before retiring it. The relay pauses new
  forwarding duties and waits a bounded period for admitted request/outbox work;
  timeout or unresolved local settlement keeps the selected process and endpoint
  alive and refuses retirement. The default `Serve` join, existing artifact pins,
  service authorization and one-time 0.24.147 unknown-outcome transition remain
  unchanged. Late or unread response metadata is retained until the caller fully
  reads and closes it; no outcome is replayed or reconstructed.
- Post-send unknown outcomes from a first attempt are parked in the existing
  non-retryable `failed/` custody before the response is published. If that park
  fails or an existing destination would be replaced, inflight custody remains
  and sticky settlement debt blocks retirement. The transfer uses atomic
  destination-exclusive rename. If a never-reached request cannot be staged in
  the ordered outbox, it receives a truthful not-sent response and is retained in
  failed custody; failure of that transfer leaves inflight custody and sticky
  debt. Failure to publish the not-sent response also leaves sticky settlement
  debt, even when the envelope reached failed custody.
  Age-based sweeping preserves `res/` and `inflight/` evidence; consuming error
  bytes or elapsed time does not establish remote settlement. Parking records
  local custody only; it does not resolve or certify the remote outcome.
  The shared spool-agent name validator is available on Windows builds as well;
  its existing character and length rules are unchanged.
- Refs: `docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md`, `docs/ADR-069-DURABLE-ORDERED-OUTBOX.md`, `docs/stacklab/pantheon-pt/canon/ROOT_RELAY_REFRESH.md`, `docs/runbooks/LEGACY-ROOT-RELAY-MAINTENANCE.md`
- Admit only the exact clean 0.24.147 source revision to the existing legacy root-relay interruption profile. Fresh instance and endpoint checks remain required; retained envelopes remain outcome-unknown and are never replayed, and completed historical transactions are not reused. Refs: `docs/stacklab/pantheon-pt/canon/LEGACY_RELAY_APP_OPERATION_FENCE.md`, `docs/runbooks/LEGACY-ROOT-RELAY-MAINTENANCE.md`, ADR-062, ADR-069.
- Fix Ma'at root System One scroll retention across sidebar workspace switches.
  The session now rejects late native offset callbacks unless Ma'at is still
  selected at its root. Add a mounted desktop/AppKit fixture for scroll,
  unmount, stale callback, and remount restoration; the fixture waits until the
  native observer is attached and initial restoration is complete before
  scrolling. The offset remains window-local and recovery/detail panes remain
  independent.
- Refs: `docs/stacklab/pantheon-pt/canon/DIAGRAMS_RUNTIME_NATIVE.md` PT-P16,
  `contracts/stacklab/pantheon-native-workspace-v1.json`, and
  `docs/ADR-018-NATIVE-MAC-APP.md`.
- The canonical Ma’at journal append now rejects short writes, attempts one close after write or sync failures, and reports close-only errors. Write or sync failures remain the primary error when close also fails. Per-call injected I/O fixtures cover complete writes and failure ordering without a package-global provider.
- Refs: `docs/ADR-004-MAAT-QA-GOVERNANCE.md`, `docs/ADR-061-DURABLE-CONTINUOUS-EXECUTION-ENFORCEMENT.md`, `docs/stacklab/maat/canon/TRACEABILITY_MATRIX.md`, `contracts/stacklab/maat-system-one-recipe-v1.json`
- Ma’at detail preflight now surfaces typed invalid-journal integrity before generic incomplete-history guidance and opens the existing confirmation-gated preserve-original repair. After repair, the native detail rereads complete exact history and refreshes only the same selected case; the named action remains refused until the operator confirms it again. No action is replayed automatically, and strict history/source/host checks and the existing repair backend are unchanged.
- The regression fixture also covers a terminal exact-evidence page where one match is visible but dirty journal integrity correctly leaves completeness counters unset.
- Refs: `docs/ADR-004-MAAT-QA-GOVERNANCE.md`, `docs/stacklab/maat/canon/TRACEABILITY_MATRIX.md`, `contracts/stacklab/maat-system-one-recipe-v1.json`
- Cede journal fixtures now identify request and response projections by their kind and cede evidence ID, so equal-second timestamps cannot change which record an assertion evaluates. Duplicate and missing projections remain failures; record-order assumptions were removed.
- Cede decision projections now record a factual event description when an optional response reason is blank, while preserving supplied context without inventing an actor's motive. They append through the canonical strict Ma’at journal validator and private mutation-locked writer. Scheduler transitions still commit first; a projection failure remains explicit and must not be retried.
- Refresh the existing component inventory to corrective source baffa748f: 103 Go packages, one Swift target, and 2,155 source/data/test/support blobs, including the exact Root relay and Ma’at corrections.
- Preserve historical certification evidence and open installed/runtime criteria. The metadata commit is checked by an external exact-blob comparison; the inventory never hashes itself or grants release/runtime certification.

## 2026-10-31 — v0.24.152 release candidate

- Retain worker retirement keys while clearing retired payloads, so compatible stale writers cannot resurrect pruned identities. Exact lane, host and observation predicates remain enforced; normal readers hide fences and unrelated fresh registrations remain available.
- Exercise both independently seeded fences and the real pruning producer, including stale-write and retired-ID refusals, opportunistic pruning during registration, and preserved ownership, timestamps and empty payloads for all three retained keys.
- Keep canonical service adoption separate: Ra/SSA must verify the compatible SQL-writer and rollback floor before activation. Source qualification does not claim live pruning or deployment.
- Refs: ADR-057, ADR-062, internal/routerstore/README.md
- Refresh the Stack Lab source module inventory against the reviewed corrective code tree: 104 packages/targets and 2,151 exact source/data/test/support blobs, including direct embedded schemas, SQL, UI and provenance assets.
- Preserve source-only qualification and upgrade boundaries, explicit documentation exclusions, and external final-head comparison without an inventory self-hash or integrated-certification claim.
- Refs: ADR-066, docs/stacklab/pantheon-pt/canon/CERTIFICATION.md
- Re-pin the inventory after the consumer regression correction, preserving all 2,151 listed blobs and distinguishing the last verified prior publication from a future release result.
- The active certification record now identifies published source `b1ddd106`
  and tree `a7c9b8cf`, with the SSA publication/install receipt and Main's
  bounded actual Ma'at CORE receipt. The 140/141 criterion outcomes and
  `958db55b` inventory remain historical; its 1,944-file count is not a
  completeness claim for the following corrective source. That source remains
  unreleased pending its final inventory, review, and supported installation
  readback. No integrated certification is claimed.
- Refs: `docs/stacklab/pantheon-pt/canon/CERTIFICATION.md`, `docs/stacklab/pantheon-pt/canon/TRACEABILITY_MATRIX.md`, `docs/stacklab/pantheon-pt/canon/PLAN.md`, Pantheon ADR-066.
- Keep Ma'at's root System One primary-pane vertical position when switching
  away and back during the same window session. Recovery and detail panes do
  not share that retained viewport. Restore waits for a ready layout, clamps to
  the available range once, and yields to user movement while waiting. The
  bounds callback tracks every changed offset, including fractional points, so
  small movements cancel a deferred restore. The offset remains in memory only;
  workspace selection remains the only persisted navigation value, and
  inactive views remain unmounted.
- Refs: `docs/stacklab/pantheon-pt/canon/DIAGRAMS_RUNTIME_NATIVE.md` PT-P16,
  `docs/ADR-018-NATIVE-MAC-APP.md`, and
  `contracts/stacklab/pantheon-native-workspace-v1.json`.
- New liveness-watch alerts retain the existing remediation guidance and include
  the measured finding detail, host, and UTC observation bracket. Detail content
  is capped at 2048 UTF-8 bytes, with a truncation marker appended outside that
  content cap. The added context explicitly requires a fresh state check and
  grants no repair authority. Existing open alerts are not rewritten, and missing
  historical observations cannot be reconstructed.
- Refs: `PANTHEON_RULES.md` A27/A32, `docs/ADR-022-CTR-OS-TRUTH-LIVENESS.md`, `docs/ADR-040-DO-NO-HARM-TO-THE-RUNNING-HOST.md`, `internal/liveness/livenesswatch.go`.
- Casebook now offers a separately confirmed, exact-host recheck for a single
  canonical binary-drift finding. Ma'at records the bounded observation and
  owner disposition in its existing journal, and resolves only that source case
  as “no longer active”; it does not run or claim an updater. Mixed screens,
  stale or foreign evidence, active or unavailable observations, and journal
  errors remain open/refused. Repeated identical observations return the durable
  existing disposition.
- Diagnostic relief copy now distinguishes the historical `Jetsam Events (7d)`
  count from current RAM, swap, and top-memory readings. Current readings make no
  promise of immediate memory reclamation and direct the operator to recheck.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `docs/stacklab/maat/canon/TRACEABILITY_MATRIX.md`, `internal/maat/binary_drift_disposition.go`, `internal/maat/casebook/casebook.go`, `macapp/Sources/SirsiMenubar/MaatCasebookView.swift`, `macapp/Sources/SirsiMenubar/Views.swift`.
- Paged Casebook history validates the disposition against the unique source
  screen and host before status filtering or page projection. The query identity
  changes so older continuations are refused and can be refreshed. Confirmation
  checks cancellation before and after its fresh scan. The existing three-second
  ceiling applies to that observation scan; it does not bound subsequent strict
  journal validation or append.
- Paged history carries the frozen System One source count and exact all-kind
  evidence count into projection. A rejected typed disposition leaves verified
  repair outcomes and pending attempts visible. Inactive rechecks retain their
  own progress description across detail-view replacement and do not show
  updater timing. History qualification now also resolves its final short match
  batch at end-of-file, preserving exact-source results in real paged journal
  queries. Its inert repair-link fixtures also satisfy the journal’s required
  `Assessed` field, preserving strict decision validation. Confirmed Casebook
  selection now controls both retained operation intent and binary-drift dispatch,
  including after a refused inactive disposition is freshly reviewed for update.
- Diagnostic relief copy also distinguishes historical `Jetsam Events (7d)`
  counts from current RAM, swap, and top-memory readings. Current readings make no
  promise of immediate memory reclamation and direct the operator to recheck.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `docs/stacklab/maat/canon/TRACEABILITY_MATRIX.md`, `internal/maat/binary_drift_disposition.go`, `internal/maat/history_query.go`, `internal/maat/history_prefix_unix.go`, `internal/maat/history_prefix_windows.go`, `internal/maat/history_prefix_test.go`, `internal/maat/history_query_test.go`, `internal/maat/history_repair_query_test.go`, `internal/maat/casebook/casebook.go`, `internal/maat/casebook/casebook_test.go`, `internal/maat/casebook/history_repair_test.go`, `cmd/sirsi/maatrepair_binary_drift_inactive.go`, `cmd/sirsi/maatrepair_binary_drift_inactive_test.go`, `macapp/Sources/SirsiMenubar/MaatCasebookView.swift`, `macapp/Sources/SirsiMenubar/MaatOperationState.swift`, `macapp/Tests/SirsiMenubarTests/MaatOperationStateTests.swift`, `macapp/Sources/SirsiMenubar/Views.swift`.
- `sirsi thread heartbeat --ensure` distinguishes an unavailable session marker from a real mismatch.
- Add an explicit relay duty-drain API that joins owned lane workers, active
  forwards and serial outbox retries after discovery stops. Its bounded timeout
  reports incomplete custody rather than success and never cancels or replays
  an admitted mutation. Preserve `Serve`'s existing worker-join behavior and
  add a separate bounded `ServeDrained` result; reject reuse of a drained relay
  instance.
- Retain consumed requests when their response cannot be published, report
  settlement/cleanup debt through the explicit drain, and keep unparkable
  unknown outcomes outside the automatic retry queue.
- Preserve those settlement fences on current context-aware paths: failed
  unknown-outcome parking or re-hold retains inflight custody and sticky debt;
  checked cleanup failures do the same. The maintenance endpoint remains owned
  through held workers, including after a drain timeout, and closes only after
  those workers finish. The production cleanup fixture binds expected custody
  paths to the canonical spool root used by the relay. Remove the unused
  untracked discovery wrapper; serving continues through tracked discovery.
- This is the first source checkpoint in the existing native lifecycle plan, not
  an installed service refresh, producer-ingress fence or legacy migration proof.
- Record the remaining released136 loaded-service migration requirement under
  the existing Stack Lab root-relay recipe: actual producer/pass completion,
  fresh and held forwarding, bounded failure/resume and honest legacy migration.
  All three installed-client checks and M5 normal GUI adoption remain distinct
  from older loaded background roles. This is a plan, not an implemented drain
  or permission to restart active work.
- Refs: docs/stacklab/pantheon-pt/canon/ROOT_RELAY_REFRESH.md;
  docs/ADR-061-DURABLE-CONTINUOUS-EXECUTION-ENFORCEMENT.md.

## 2026-10-31 — v0.24.151 release candidate

- The wake-consumer reload regression now waits for the same controller thread's
  capability and answer-role update after the old child exits. Its inert child
  hold also demonstrates that the prior fixed-delay assertion can observe the
  old grants before the required join and reload have happened.
- Refs: `PANTHEON_RULES.md` A27, `docs/ADR-022-CTR-OS-TRUTH-LIVENESS.md`, `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `docs/stacklab/pantheon-pt/canon/TRACEABILITY_MATRIX.md`.
- Pass absolute app paths from the release workflow and both paired Make targets to PKG inventory, satisfying its existing absolute-path contract without changing no-follow checks. The workflow records the selected pre-sign receipt path in `GITHUB_ENV` and includes that exact original file in its always-uploaded evidence; a selected path without a created receipt remains missing and is not fabricated. Inert workflow-payload and private-space Make fixtures check receipt lineage, argv/order, and relative-path refusal under Bash 3.2; the strict release-preflight workflow provenance pin matches the final workflow bytes.
- Refs: `.github/workflows/release.yml`, `Makefile`, `scripts/build-pkg.sh`, `scripts/test_artifact_modes.py`, `scripts/PACKAGING.md`, `docs/ADR-066-STACK-LAB-WING-AUTHORITY-ORIGIN-IS-TRUTH.md`, `docs/ADR-015-DEITY-HIERARCHY.md`
- Preserve complete Ma’at diagnostic names in the native finding detail list by wrapping long names across lines; values and selectable text remain intact.
- Refs: `macapp/Sources/SirsiMenubar/Views.swift`, `docs/design/PANTHEON_NATIVE_WORKSPACE.md`
- Carry forward the unshipped source corrections prepared for 0.24.148, 0.24.149 and 0.24.150. Their immutable failed-attempt history remains below; none completed the commercial DMG/PKG pair, cask publication or client rollout.
- Retain Ma’at exact-case lookup and readable preview errors, lifecycle observation and neutral calibration labels. Adopt the exact-reservation admission runner only after its compatible installed CLI.
- Retain explicit native-Apollo-disabled package composition, shared pre-sign digest binding, checked Bash 3.2 receipt reading, and inventory fixtures that remain correct under a private umask.
- Retain per-Codex-thread registration, bounded Fabric cancellation, attended-lane availability and wake/scoring refresh corrections, plus the native Stack Lab GitHub CLI lookup. Full installed workflow and product acceptance remain separately evidenced.

## 2026-10-31 — v0.24.150 failed/unpublished

- Signed/notarized/stapled DMG retained privately; relative PKG caller rejected before PKG creation. No complete release/cask/install claim. Unshipped corrections carry forward into v0.24.151.

- test(core): make Apollo inventory fixture modes umask-independent
- Set explicit modes on the generated signature directory, CodeResources file,
  and Apollo profile in the two positive inventory fixtures. A private caller
  umask can no longer turn these fixtures into unintended negative cases; product
  mode validation and all existing assertions remain unchanged.
- Refs: cmd/sirsi-package-inventory/main_test.go;
  internal/packageinventory/inventory_test.go; scripts/artifact_modes.py;
  scripts/PACKAGING.md; ADR-032.
- Carry forward the changes prepared for 0.24.148 and 0.24.149. Both publication
  attempts failed before commercial packages were published; their historical
  entries remain marked failed/unpublished. Source preparation and development
  fixtures do not establish commercial signing, installation, or runtime certification.
- Ma’at retains the exact-case preview, readable error presentation, source
  lifecycle observation controls, and neutral labels for historical calibration.
  The standalone launcher reads only its exact reservation ID after compatible
  installed-client adoption.
- Packaging retains explicit Apollo capability/profile binding and one frozen
  receipt shared by the DMG and PKG. Official packages remain native-Apollo-disabled.
- Router corrections retain per-Codex-thread session markers, bounded Fabric
  cancellation, truthful attended-lane availability, and scoring/configuration
  refresh before wake replacement. The compatible pruned-row guards do not
  activate pruning or claim the remaining retained-key cure.
- Native Stack Lab retains the corrected GitHub CLI lookup. Existing installed
  app, model-profile, service-lifecycle, and full-product acceptance remain separate.
- Refs: `scripts/PACKAGING.md`, `docs/stacklab/pantheon-pt/canon/CERTIFICATION.md`,
  `docs/ADR-066-STACK-LAB-WING-AUTHORITY-ORIGIN-IS-TRUTH.md`, `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`.
- fix(core): read frozen Apollo digest receipts safely in Bash 3.2
- Both release builders now capture and check the receipt parser's exit status
  before extracting the exact Info.plist and Apollo profile digest pair. The
  existing two-key schema, lowercase SHA-256 validation, and disabled `absent`
  profile value remain required; malformed, incomplete, unreadable, or
  unparseable receipts stop before signing or PKG construction.
  The inert Bash 3.2 regression exercises both complete reader blocks with valid
  enabled/disabled receipts and space-containing paths, plus malformed and
  invalid-profile-digest refusals. Its forced parser-failure control emits a
  valid-looking pair before exiting nonzero, confirming status propagation.
- Refs: scripts/PACKAGING.md; scripts/build-dmg.sh; scripts/build-pkg.sh;
  scripts/test_artifact_modes.py; internal/maat/releasepreflight_test.go;
  docs/evidence/APOLLO_NATIVE_PACKAGE_COMPOSITION_20261015.md; ADR-032.

## 2026-10-30 — v0.24.149 release candidate — publication failed/unpublished

- Corrected the existing Ma'at binary-drift preview to resolve one exact System One case across the complete bounded journal, refusing duplicates and malformed retained tails, and stripped ANSI styling from the preview error label. Added inert retained-history regressions; native error presentation reuses the existing ANSI stripper and still requires installed-app verification. No updater or host action was run.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `docs/stacklab/maat/canon/COMPONENT_CATALOG.md`, `cmd/sirsi/maatrepair_binary_drift.go`, `internal/maat/decisions.go`
- Corrected the retained binary-drift case regression fixture to capture all four values returned by its existing setup helper. Production behavior and the missing-case, host, digest, and duplicate-evidence assertions are unchanged.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `cmd/sirsi/maatrepair_binary_drift_test.go`
- Pinned retained binary-drift case fixtures before their filler records and pinned recent duplicate rows after the fillers. The regressions now assert exact evidence counts in `Recent(100)` before checking full-history uniqueness and refusal.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `cmd/sirsi/maatrepair_binary_drift_test.go`, `internal/maat/decisions.go`
- Added the strict all-kind evidence lookup to the concurrent binary-drift journal fixture under its existing mutex, preserving the concurrent one-launch test's exact oracle. Production behavior is unchanged.
- Tightened the retained binary-drift case lookup to count every exact evidence-reference match across kinds before checking the sole row's System One type. Added an old/new-window regression for a different-kind duplicate; the existing kind-specific lookup remains unchanged.
- Refs: `docs/ADR-070-MAAT-STRUCTURED-VERDICT.md`, `docs/stacklab/maat/canon/COMPONENT_CATALOG.md`, `internal/maat/decisions.go`, `cmd/sirsi/maatrepair_binary_drift.go`
- Require exact-ID CLI support for owned Ma’at reservation readback
- The admitted-run supervisor now requests `maat status --id <full-id> --json`
  for its own reservation and refuses malformed, missing, duplicated, or extra
  rows. It does not fall back to a resource history query. Install the normal
  signed CLI rollout with `status --id` support before using this recovery path.
- Refs: `scripts/maat/README.md`, `docs/ADR-006-SELF-AWARE-RESOURCE-GOVERNANCE.md`
- Initialize the nonempty Apollo inventory argument array with the capability
  pair in both DMG and PKG builders, then append the profile pair only when a
  profile is present. Remove the empty optional array that caused Bash 3.2
  nounset to abort disabled-profile DMG builds.
- Deliberately refresh Ma’at release-preflight provenance hashes for both
  builder files; this keeps their exact reviewed Bash 3.2 argv correction
  pinned without changing any signing, keychain, or contract checks.
- Add a regression to the existing macOS artifact-contract suite. It extracts
  the production argument blocks and first inventory commands from each
  builder, runs them under `/bin/bash` 3.2 against an owned recording CLI, and
  checks exact disabled/enabled argv. The enabled DMG fixture also checks only
  its temporary copied profile bytes and mode. No build, package, signature,
  mount, notarization, or model operation is performed by the fixture.
- Refs: `contracts/stacklab/pantheon-release-artifact-recipe-v1.json`,
  `scripts/PACKAGING.md`, `.github/workflows/ci.yml`.
- Preserve existing internal `pruned` rows across compatible upserts and
  physical deletes, reject callers that try to manufacture the reserved status,
  and hide retained rows from ordinary reads while keeping authority and raw
  migration visibility intact. G1 creates no fences and does not close the
  absent-row stale-insert residual; no prune activation or G2 behavior is added.
- Refs: `docs/ADR-057-OPERATIONAL-ENFORCEMENT-SUPERVISION.md`, `internal/routerstore/threads.go`
- Router wake loop:
- Create the decision-journal mutation lock relative to its retained parent
  descriptor with `O_CREAT|O_EXCL`; only `EEXIST` falls back to opening the
  exact existing leaf without creation. Errors from either operation,
  including `ENOENT`, propagate; there is no retry or pathname fallback.
- Before locking, require the opened leaf to be an owned, private, singly-linked
  regular file. Do not chmod or otherwise repair an invalid existing lock.
- Add per-call injected-open tests for exact flags, create refusal, existing
  lock fallback, open refusal, concurrent first creation, and symlink refusal;
  add invalid hardlink and public-mode fixtures. Existing nonblocking flock
  and descriptor ownership remain in place. Keep refusal messages compatible
  with the repository's spelling check.
- The Darwin concurrent first-create issue is documented by the
  [primary Entire CLI source fix](https://github.com/entireio/cli/commit/9c18f31b23a62749b804718125b17c236420a28a).
- Refs: `docs/stacklab/maat/canon/DESIGN.md`, `docs/stacklab/maat/canon/SECURITY_THREAT_MODEL.md`, ADR-009, PANTHEON_RULES.md A16.

## 2026-10-30 — v0.24.148 release candidate — publication failed/unpublished

- Add source-lifecycle receipt preview, bounded replay and journal/Casebook observations; preserve unqualified model profiles, the deterministic floor and unauthenticated router attribution.
- Place lifecycle controls in System One and identify historical calibration as legacy comparison, not verified qualification.
- Share packaged-engine authority checks across setup and Ma’at, preserving identity checks and the existing token boundary; update lifecycle fixtures, cross-platform tests and Stack Lab recipe inventory.
- Keep the router staging tag within Cloud Run limits without reducing nonce entropy.
- Correct model-router source traceability without claiming production or installed qualification.
- Correct Codex thread-marker identity while preserving registered-agent, host, PID and compare-and-swap checks.
- Add zero-traffic-only router staging with separate compatibility verification and promotion.
- Bind the expected Apollo capability and protected profile across signing and package verification; the official release remains native-Apollo-disabled.
- Bound Fabric runtime classification and propagate cancellation with fixed-stage deadline attribution; remote work already dispatched is not retracted.
- An attended lane without a live session reports needs-owner instead of a wakeable consumer (ADR-079 D4).
- Router send and ping report no live consumer for attended or no-grant holds without a fresh attended session.
- Add `maat status --id ID --json` using server-side exact MaatRead selection with a 64KiB response ceiling. Preserve whole-history status compatibility; unknown is not released, duplicate/oversized rows fail closed, old servers refuse without broad fallback. No admission or reservation mutation; delegated pod IDs refuse unsupported canonical fallback.
- Keep terminal wake failures unresolved when a legacy completion contains only a whitespace-padded no-result marker. Filter in SQLite/PostgreSQL without returning result bodies. Refs: ADR-061; docs/stacklab/LANE_CURRENT_WAKE_FAILURES.md.
- Resolve the existing GitHub CLI from the inherited PATH and standard macOS Homebrew locations for the Stack Lab fabric reader. A missing CLI now yields a typed unknown diagnostic and static native install guidance without exposing command stderr. Refs: ADR-009, ADR-066, `docs/stacklab/LOCAL_TIER1_AND_STACKLAB.md`.
- Canonicalize temporary roots in Stack Lab executable-path fixtures so exact path assertions match macOS symlink resolution. Refs: ADR-009, ADR-066.
- Fix staged router deploy rollback receipts to identify the sole 100% serving revision and refuse ambiguous or unreadable traffic state. Bind health checks and traffic shifts to a freshly named staged revision and refuse tag retargets. Refs: scripts/router-service/stage.sh.

## 2026-10-30 — v0.24.147 release candidate

- Keep Ma'at proposals pinned to their exact catalog bytes while reading proposals from the current catalog or the trusted historical catalog at `68b1ee17ac49d4c087c54bd4860eee597181fd45`. Classify current versus historical only in the read projection, preserve original local bytes, and continue refusing unknown or malformed provenance. Historical proposals remain local evidence for current Stack Lab review and do not affect fabric matching or promotion authority.
- Refs: `internal/maat/knownfail/proposal.go`; `docs/stacklab/maat/canon/COMPONENT_CATALOG.md`; `contracts/stacklab/maat-system-one-recipe-v1.json`.
- ADR-062 G3 two-host contention on Postgres: PASS.
- G3 harness: serve logs no longer record the host's scratch path.

## 2026-10-29 — v0.24.146 release candidate

- Keep long Ma’at recovery, access guidance, Apollo and Stack Lab failures, and Osiris fallback content scrollable; size recovery actions to their wrapped labels and open the actual Stack Lab Doctor from its catalog route.

- Include the native viewport regressions in the Stack Lab native-workspace and Ma’at recovery component recipes.

- Keep synthetic CLI subprocess registrations independent of inherited Codex/Claude session aliases and explicit thread environment; test-only private canaries verify that registration does not rewrite unrelated fixture markers. Preserve explicit fixture inputs and existing production identity policy.
- Reject new authenticated task claims with empty or mismatched caller thread
  before consuming an attempt, and commit the session owner atomically with the
  executable lease. Preserve existing release ownership and same-worker remint
  fences; do not transfer old threadless leases to a newly registered caller.
- Add read-only Ma'at retained-aggregate billing reporting with explicit unknown,
  reported and delayed states. Preserve integer net cost and measured zero;
  never invent available budget, credits or enforcement from absent export.
  Strict JSON and timestamp fixtures reject ambiguous or malformed evidence.
- Repair panels open with a usable viewport before their results load. Primary and secondary result actions wrap their titles and consequences on content-sized surfaces, preserving confirmation and execution behavior.
- Retained qualification records use the exact quoted multi-suite Swift test filter for reproduction.
- Keep diagnostic repair actions fully readable at enlarged text sizes: their gold surface grows with the title and wrapping command, with dark high-contrast text instead of a clipped single-line native bezel.
- Refs: docs/stacklab/pantheon-pt/canon/DESIGN.md; macapp/Tests/SirsiMenubarTests/DiagnosticRepairActionTests.swift.
- Reconcile the provider-quota runbook with its integrated source and v0.24.143 ancestry. Preserve the October20 qualification checkpoint as history; do not infer loaded-controller adoption, provider recovery, or three-home synchronization from a package release.
- Link the later completed protected Test job to all seven actual quota test passes and exact unchanged source/test blobs. Keep race/short qualification distinct from non-short or native-provider/runtime outcomes; no baseline rerun required.
- Refs: ADR-061; docs/provider-quota-retry-hold.md
- Persist a successfully observed canonical loss/change of pod authority in its existing private journal. Refuse new admission, renewal, live guard read and nonce-liveness replay after that observation, including an offline reopen with the old finite cache. Preserve owned release/invalidation and reservation history/sequence; transport outages alone do not revoke a finite delegation. No credentials, listener, deployment or release authority is added. Refs: ADR-120, PANTHEON_RULES A16/A35.
- Reconcile ADR-120's command, journal, canonical state and native mTLS descriptions with implemented source while retaining Proposed status and the unqualified automatic-renewal/offline acceptance boundaries. Runtime integration, independent review, normal publication and three-home synchronization remain open.
- Replace obsolete missing-Git publication status in the existing Ma'at failure-memory contract with the pinned published-source fact. Preserve unverified independent/runtime enforcement and current human-mirror/Workspace synchronization obligations; do not create a competing contract or mirror.
- Observe local Darwin process groups through errno-checked libproc calls with
  same-executor positive controls and zombie-aware metadata, instead of spawning
  sandbox-denied ps during cleanup. Preserve uncertainty/debt and exact owned
  child signaling/reap fences; no missing read is treated as absence.
- Refuse CCD reap/archive before mutations when initial process observation fails, is partial/malformed or cannot establish a runner's session attribution. Preserve successful no-match behavior and existing archive grace/retention/live-session rules; do not treat process visibility failures as proof of absence.
- Typed installed Apollo 2.2.6 Qwen loopback bridge for `apollo chat`, with explicit
  model/precision/mode binding, pinned app bytes, bounded response identity checks,
  and no proxy, redirect, retry or fallback. Catalog exposes the installed binding
  separately without changing Gemma or the signed native fleet route. Source
  fixtures do not establish signed adoption or actual installed-command proof.
- Refs: docs/user-guides/apollo-installed-qwen.md; PANTHEON_RULES.md A16/A21/A35;
  docs/evidence/APOLLO_NATIVE_PACKAGE_COMPOSITION_20261015.md; Rail103939.
- ADR-062 G3 two-host contention: PASS.
- ADR-062 G7 cross-host consumers: PASS.

## 2026-10-29 — v0.24.145 release candidate

- Preserve provider session and surface identity for shared-runtime registrations; refuse a pinned thread belonging to another subject.
- Reject conflicting attended Codex aliases before registry or marker writes; preserve same-subject and legacy idempotence without weakening audience, compute or consumer controls.
- Exact source PR1270 was independently accepted and passed protected CI. Signing, client adoption and actual helper registration remain separately verified operations, not claims from these preparation notes.

## 2026-10-29 — v0.24.144 release candidate

- Compose the reviewed Apollo CLI bridge, native admitted-process observer, atomic authenticated task-session binding, sticky observed pod-authority fence, provider-test isolation and fail-closed CCD observation correction.
- Include read-only retained billing evidence reporting and truthful Ma’at contract/quota documentation; none grants budget, provider authenticity or delegated authority.
- Preserve prior143 rollback, original changelog fragments and failed observations. Actual signed artifacts, compatible service promotion and loaded-image/queue proof remain pending, not inferred from source integration.

## 2026-10-29 — v0.24.143 release candidate

- `sirsi router ping` no longer reports a lane whose background loop is quarantined as "needs a human". That verdict is reached only when no attended session is heartbeat-fresh, so it now says the background loop is quarantined and no attended session is registered. A working session whose thread was reaped (a resumed session with a new PID) must re-register to be seen.
- A Claude/Codex session that resumes with a new process no longer drops off the router. The reaper used to retire an attended session's thread as soon as its old PID died, so the resumed session's heartbeats were refused and re-registering minted a second thread. Attended session-keyed threads now follow the 2-hour session lease (the same rule PID-less sessions already had). Re-registering with the same session ID renews the original thread. Workers keep the immediate OS-truth reap.

## 2026-10-27 — v0.24.142 release candidate

- Record the actual single hosted140 →141 →140 rollback →uninstall commercial cask qualification and bounded cleanup receipts; keep142 GUI/package and full certification acceptance separate.

- Registry: `rpa` / `RPA` now route to the existing attended ReprogramAnything lane `codex-sirsinexusapp` (callsign `RPA`), per the owner's direction to "register with the router as RPA". Identity, claims and consumer policy unchanged; no new worker.
- Readable native Mac workspace
- Responsive Fabric reads
- Preserve Apollo planning intent
- Truthful Ma’at assessment failures
- Stack Lab source traceability
- ADR-079 D1: `sirsi thread attended <agent>` (and the wake hold and worker deferral that share it) now credits a heartbeat-fresh interactive `claude`/`codex` session as attended. It previously also required a watch-loop process that ADR-065 retired, so no Claude lane could ever read as attended and a headless worker answered beside the live session. Stale, suspended, closed, worker and resident records still never count.

## 2026-10-27 — v0.24.141 release candidate

- Pulse deity-count correction uses the selected canonical roster, not six legacy filenames; bounded regular-file parsing preserves offline metrics and existing schema.

- Make each Fabric task count open its exact, snapshot-bound full-ledger selection, including separate blocked and stalled views and completed-task pages; preserve the selected bucket through next-page and refresh, reject changed/mismatched cursors, and keep message counts linked to the distinct inbox stream.
- Align lane headers and numeric columns, keep lane state/count inspectors keyboard-operable, and focus the selected task list after an explicit drill-down without moving focus during background refresh.
- Classify legacy relay retirement only after an independent kernel absence check and complete system job-list absence when Darwin's PID identity read returns EIO or ESRCH; preserve live, reused, inaccessible and indeterminate states.
- Parse complete Darwin system inventories with loaded-inactive PID zero and the native `-`/`(pe)` status forms, while refusing duplicate labels, unknown rows and incomplete inventories; a selected label always remains loaded regardless of PID or status.
- Require a complete, parseable system inventory containing the selected job before recording a retirement request or stopping the original service; invalid, unavailable or absent-job observations leave the original untouched.
- Admit only clean retained legacy sources at the audited 0.24.129 and 0.24.137 revisions to this existing startup-gated kernel-absence recovery profile; the modern drain route remains independent and old remote outcomes remain unknown, not drained.
- Native Ma'at history browsing now continues validated partial reads in a bounded burst, retains the latest accepted cursor on pause or cancellation, and leaves older-page navigation explicit.
- Treat a journal's retained parent directory identity independently of its link count, so creating the canonical mutation lock or another sibling does not invalidate a frozen history prefix. Keep the journal leaf's singly-linked regular-file requirement and all parent identity checks.
- Gemma worker preserves the typed lane-claim barrier and exits cleanly between joined work turns, rather than continuing its idle poll loop. Canonical thread-close failures now propagate. This source step does not add a native lifecycle controller or qualify a live handoff.
- Add a typed SSA-only native Gemma worker plan/apply/recover source route. A durable lane barrier, joined worker-owned pause acknowledgment, kernel PID absence, exact loaded image/program/plist identity and single-use start intent replace generic stop/drained assertions. Broker and model processes are outside the closed profile. Unknown outcomes retain private controller debt. Native qualification and deployment remain separate.
- Reconcile Pantheon Stack Lab canon with current native-product requirements, all-deity/module source inventory, process diagrams, replacement boundaries and criterion-to-proof certification. Preserve verified release evidence separately from final composed and installed acceptance; use established signing and mark changed reading copies stale until refreshed.
- Memory liveness and Doctor alerts now label observed counters with their actual
  UTC sampling window and GiB units. Liveness sizing copy distinguishes measured
  MLX allocation from a model-ID weight estimate and states the applicable
  KV-cache and OS-headroom formula. Session-candidate copy no longer asserts
  Claude-session causality or directs reaping. Both surfaces require fresh
  readings, exact owner/custody, and current-demand confirmation before supported
  resolution at the workload's own idle boundary. Classification thresholds,
  sizing formulas, admission, and runtime actions are unchanged.
- Refs: `internal/liveness/livenesswatch.go`,
  `internal/liveness/livenesswatch_test.go`, `internal/guard/deathspiral.go`,
  `internal/guard/deathspiral_test.go`.
- Ma'at history prefix verification now rejects physical EOF before the anchored
  boundary, even if the inode is restored before draining. A verification
  deadline with no verified cursor progress returns an error instead of an
  unchanged continuation. Windows keeps the prior bounded reader, including its
  append and cancellation semantics; frozen-prefix verification remains
  Unix-scoped.
- Align the Codex CompassPoint consumer prompt with the Claude dispatcher-binding
  contract. Keep actual-session registration and router/task coordination in
  standalone installed CLI calls outside the compute wrapper, and state that
  Thoth/canon reads use standalone permitted source-read commands outside it. Use
  the existing registered-executor Ma’at wrapper only for payload execution. The
  native cross-host command, proxy, host-pin, and public-key-authentication facts
  remain byte-identical; only “Local work” is narrowed to “Local payload work.”
  No admission or service behavior changed.
- ADR-079 step 1 (Ra first): Ra's lane is now the interactive session.
- ADR-079 (PROPOSED, rev 2): wake lanes are the interactive sessions.
- It also sets out a staged, Ra-first rollout with a pre-registered test, including a close-session negative fixture for the `ConsumerCapable`/`armed` path that D1–D3 do not by themselves resolve. This is design only: no code or registry change is included.

## 2026-10-27 — Full-canon corrective certification

- Expand native-product requirements, stories, design, security, runbook and
  qualification/release/certification traceability within the corrective freeze.
- Add all-deity/module source inventory and detailed process diagrams, owners,
  dependencies and replacement boundaries; independent review determines coverage.
- Preserve actual140 public/wing proof separately from remaining composed141,
  installed and human-publication acceptance; no source-only certificate.
- Replace stale credential-hold instructions with the established delegated route,
  mark changed mirrors stale, and label July planning as historical.

## 2026-10-27 — v0.24.140 release candidate

- Compose the exact normal merged fixes #1233, #1234, #1235 and #1236 from main `be62fe8aea4c9bd2390ca9bc3351e008c71876b4`. This entry prepares version and release notes; it does not publish, install or replace a loaded service.
- Ma’at first-use inspection has visible typed results, strict pre-creation journal readiness, content-independent invalid-row reasons, access to confirmed preservation repair, inherited-root JSON receipts and fresh separate initialization consent. Historical retained-receipt recovery does not open the unrelated journal. Refs: `docs/ADR-004-MAAT-QA-GOVERNANCE.md` and the existing Ma’at System One recipe.
- Legacy relay controller and successor share exact named-account/group membership resolution, including differing primary/effective GIDs. The capability fingerprint binds the factored policy; no-marker startup avoids the lookup. Permissions and custody checks remain. Refs: `docs/stacklab/pantheon-pt/canon/LEGACY_RELAY_APP_OPERATION_FENCE.md`. Source fixtures do not establish installed controller-to-successor adoption.
- Wake-loop consumer declarations refresh only at a joined and scored idle boundary. Preserve the controller identity and failure/quota holds; withdraw capability on invalid replacement. No active child is signaled.
- Router send JSON returns one committed result with resolved recipient and retains the committed ID on output failure without retry. CompassPoint bootstrap instructions and existing Ma’at diagnostics describe the actual registered executor and standalone coordination commands without granting permissions or changing roles/backoff. Refs: `docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md`, `docs/runbooks/CONSUMER_BOOTSTRAP_ACTUAL_EXECUTOR.md`.
- Public asset trust, exact cask readback, installed client/GUI verification, fresh legacy preview/successor readback and the original operational ledger criteria remain separate release/adoption evidence. This release candidate does not assert whole Ma’at/JEV or feature-freeze completion.

## 2026-10-26 — v0.24.139 release candidate

- Recognize the separately inspected 0.24.121 source revision in the existing protected legacy maintenance preview profile and bind the selected revision into the plan digest. This records source-profile support only; it does not perform a rollover or claim the legacy worker is drained or cancel-joined.

- Declare the existing attended RPA Codex session as the metadata-only `codex-sirsinexusapp` lane; no worker, launch agent, or answer capability is configured. Refs: session `01a179d5-340d-7e72-962d-8b828ad7960e`; thread `thr-a74850a2ddb72c1e`.
- Node status now probes process and loop liveness only when both stable machine IDs are present and equal. Foreign or unidentified loop-monitor lanes with pending work are shown as unverified from this node, not falsely armed or dead-stranded. Refs: `internal/router/nodestatus.go`; `internal/router/nodestatus_hostscope_test.go`.
- Maat's create-only write helper now treats an explicit close attempt as consumed even when close reports an error, so deferred cleanup cannot close a potentially reused descriptor a second time. Refs: `internal/maat/memory.go`; `internal/maat/memory_create_or_verify_raw_test.go`.
- Restore the previously qualified Gemma maintenance claim barrier on the current router APIs. Session-bound item claims and task claims share the same lane lock; existing lease renewal and settlement continue during a pause.
- Apply that barrier to fresh task-resume leases while preserving inspection and idempotent replay of an existing lease. Maintenance pauses cannot silently become new recovery claims.
- This source change does not activate a live maintenance pause or replace a running worker. Matching controller, service, and client deployment remains an explicit operational transaction.
- Pass the bounded lane-maintenance controller context through its durable row lock and every SQL statement. Preserve existing ordinary claim semantics and durable owner/capability; cancellation never releases the maintenance pause. Add an isolated PostgreSQL held-lock fixture that requires deadline return before unlock, joins the caller on all exits and verifies unchanged custody and paused claims. The current implementation passed 20 isolated PostgreSQL tests normally and under race, the worker pause fixture in both modes, vet and lint. Live maintenance activation and worker rollout remain separate operational actions.
- Close each joined pause/claim race iteration's fixture store before the next schema reset, retaining parent cleanup as an idempotent failure fallback instead of accumulating sixteen PostgreSQL pools. The fixture server connection cap and production pool/barrier behavior are unchanged.

## 2026-10-26 — v0.24.138 release candidate

- Ma’at bootstrap uses exclusive creation and one identity-checked existing-lock acquisition after concurrent appearance, then post-flock name validation. Deterministic refusal controls and the unchanged concurrent initializer pass focused normal/race and thirty repetitions. Kernel ENOENT cause remains unproven; no store is reset or adopted.
- `sirsi router task why` on an unknown task now reports "not found" instead of an HTTP 500.
- Canonicalize owned Ma’at test fixture roots on macOS before using them as HOME. Production no-follow path checks remain unchanged. A deterministic aliased-TMPDIR regression and the original failed cases pass in normal and race modes; restoring the old helper fails the regression.
- Ask the atomic Ma’at scheduler for an explicit loaded request when the current lookup is not that caller’s valid admission, even when the caller uses its existing registered thread rather than a new executor. A foreign bounded CPU row no longer prevents the request from reaching the scheduler. Scheduler refusals, insufficient shares and foreign grants still prevent child execution; only the caller’s new grant is released.
- Preserve the canonical Fabric host observation and overview headlines while retaining the explicit on-demand memory diagnostics from the integrated fixes. Source composition only; final tests and installed readback remain pending.
- Normal supported Tier1 CLI requests gain local automatic routing with a verified
  direct-child execution fact; fabric/privileged/model authority remains separate.
  Local admission rejects elevation, pins child/group cleanup and retains exact
  uncertainty fences, while create-only phase receipts preserve prior intent.
  Stack Lab gains persisted off-default local preferences, closed provider-kind
  selection, installed-recipe reads and a reachable native root; opening it no
  longer automatically reads the fabric registry. Source-only pending qualification.
- Correct local Stack Lab's release-recovery navigation to the existing
  PantheonReleaseWorkspaceView, shared with the desktop and Control Center.
  Preserve its engine, explicit navigation, labels and normal release workflow.
  The c185 Swift compile failure is retained; its first13 qualified rows are
  unchanged inputs, not a whole-run pass. Strict Swift and remaining gates pending.
- Complete the source-screen fixture family with its required explicit empty
  host_binding in CLI input, shared contract JSON and the native copyable
  example. Preserve strict missing-key and foreign host-scope refusal cases.
  Establish a real private initialized failure-memory store in the inert update
  availability fixture and verify no pending update debt after unavailable
  releases. Production admission and decoder authority are unchanged.
- Honor the existing `router pull --json` flag with one canonical inbox-item array and `[]` for empty results. Keep the existing build filter and human output; machine-mode deferred warnings use stderr. Return reader/output errors. Source candidate with inert Cobra command fixtures; qualification and installed CLI verification remain pending.
- Expose optional exact item id on router_claim through the existing ClaimItem
  selector, preserving ClaimNext when omitted and the15-minute own-instance map.
  Invalid supplied IDs/unknown keys refuse before RPC; exact refusal never claims
  older or foreign work. No durable session-binding change or DC01 closure claim.
- Normalize typed ErrNoWork only for omitted-ID ClaimNext to a friendly empty-inbox
  reply without a session claim; exact unavailable items remain errors. Fixtures
  use chronological ID prefixes matching the store’s ID ordering, so exact-target
  selection is tested against an earlier eligible own item.
- Bind the non-executing release source preflight to the current unified
  app-update dispatch and typed retained-preflight, durable attempt, Installer
  handoff and installed-readback recovery owner instead of removed help prose.
  Add causal missing-control fixtures; source presence does not prove installed
  update/rollback or call ordering. Complete the strict source-screen JSON
  fixture with its required empty host_binding while preserving source/host
  separation and all required-key refusal cases.
- Compose qualified O2/O3, O7 producer/native recovery, private-engine summary and
  explicit diagnostics, exact-item MCP frontend, router JSON and portable stock
  prompt corrections onto published137. Preserve its Mercury factor, fonts and
  all31 Ma'at recipe components and existing owner/receipt-reader seams.
- Join the existing typed O7 attempt namespace to app-update inspection without
  relaxing unknown/corrupt/prepared-WAL refusal; add source-only cross-owner
  regressions. Preserve inherited native private-host/check/dedicated custody
  coverage alongside correlated actual-Go request interop.
- Replace obsolete O7 unrun/lost-ID canon claims with exact bounded Main evidence.
  New integrated-head qualification, installed/export/full-O7 proof remain open;
  O4 target-capability coverage is included below. No author test/build/runtime
  or publication was performed.
- Carry the complete qualified O4 exact-version whole-app rollback candidate,
  signed-target recovery-capability checks and native data-only retained-attempt
  recheck. Main qualified the donor's 11 bounded rows (124 Go named nodes per
  normal/race mode, three native methods and Linux ARM64 compile header only).
  This establishes tested target capability, not an actual installed rollback.
  Preserve unknown handoff debt and never replay Installer automatically.
- Periodic native memory reads now use `vitals --summary`, preserving capacity,
  pressure and swap while avoiding process ranking and emitting `top: []`.
  Explicit CLI vitals retains ranked evidence. The browser Host view offers an
  on-demand Inspect memory read using the same ranked producer, with truthful
  empty, retained/error and retry states, including when router data is unavailable.
- Serialize native managed app update/rollback with the existing legacy Installer
  and root-maintenance owner. Consume review before suspension, refuse stale
  consent after another operation, and retain custody until canceled work joins.
  Preserve separate memory recovery and receipts. Remove obsolete rollback view
  cleanup references; add inert bidirectional overlap regressions.
- Offer existing local memory initialization/recovery inside the native managed
  app-update flow, retain the selected update/rollback through recovery, and
  require verified store readback plus fresh confirmation before the canonical
  request. Reuse engine-owned operation and memory models; no error-text parser,
  store reset, automatic retry or Installer-success inference. Preserve the
  separate labelled legacy app/helper recovery Installer fallback.
- Stage diagnostic-result interruption fixtures at the real post-target,
  pre-commit boundary. Require the exact injected error, canonical retained target
  and governed prepared metadata before testing data-only recovery. This replaces
  early malformed commit directories that strict WAL validation correctly refused
  before target creation. Production constructors leave the private instance hook
  nil; validation and write order remain unchanged.
- Ma'at diagnostic request validation now reads flag presence from the executing
  Cobra command, avoiding a command-initialization cycle. Explicit empty request
  identities and incompatible operation selectors retain the same refusals before
  observation or submission. Request wire formats and local memory policy are
  unchanged.
- Ma’at retains the safe cause class of an uncertain executor registration and
  observes only its generated thread ID within the existing bounded recovery
  deadline. Pending absence no longer discards the original cause or triggers
  another registration. Denial, terminal/runtime mismatch and foreign identity
  checks remain immediate; existing healthy execution leases are unchanged.
- Route native diagnostic recording, including the dedicated fresh-screen action,
  through the existing engine-owned canonical request prepare/record/read/resolve
  flow. Retain uncertain request IDs, typed completed receipts and resolve-first
  debt across refresh/navigation. Discover same-snapshot paginated history without
  a128-row total cap; expose honest partial/restart/continue state. Source-only
  consumer of accepted73d API, pending Main qualification and normal-window proof;
  no installed/full-O7 or authority change claim.
- Send the canonical `--record-request` flag from the native diagnostic adapter.
  Make its inert command fixture use an independent literal flag table; preserve
  existing invocation-count and once-consent assertions. Add literal argv checks
  for all four request operations and bind native interop to actual Go-accepted
  argv. Source-only correction; no test/build/installed execution claimed.
- Ma’at history browsing now recognizes the canonical stale-snapshot refusal, keeps the visible page and query, disables the stale continuation, and offers an explicit restart without its cursor. Nonzero unknown errors, malformed responses, and timeouts remain distinct without displaying raw stderr. Partial history reports the rows and bytes examined by the bounded read. A complete all-history scan under concurrent journal appends remains unresolved.
- Bind local diagnostic records to durable, once-consumed request UUIDs before
  observation. Add exact read-only pending/completed lookup and confirmed,
  writer-serialized request fencing/data-only reconciliation after lost replies;
  never resend or infer safety from absence. Preserve historical uncorrelated
  records and distinguish fenced-not-recorded from never-submitted outcomes.
- Compose a versioned privacy-safe local-host binding with the existing Go/native
  diagnostic consumers. Preserve original canonical finding identities for unknown
  redacted checks without retaining raw check text. Historical observation-v1
  bytes and strict legacy hostname matching remain unchanged. Native correlation
  adapter/refresh integration and actual qualification remain separate work.
- Bind confirmed local Ma'at triage recording to privacy-filtered selected status
  provenance, full scoped failure-memory preflight/retained receipt and durable
  record intent. Reuse journal append-once and exact strict readback; uncertain
  delivery never automatically resends. Add data-only pending inspection and
  reconciliation, keeping pure observation available with memory unknown reported
  separately. Producer text, diagnostic paths, prompts and process arguments are
  excluded from new retained/output payloads. Authorized export, other diagnostic
  callers and installed/full O7 acceptance remain separate. Source fixtures only;
  no tests or host operations were run by the author.
- Clear a prior verified-record association when submitting a new confirmed local
  observation. A later refusal or lost reply retains observation evidence without
  inheriting the older record's success label. No record is resent.
- Retain the last bounded, typed diagnostic completion separately from readiness
  inspection, including exact reconciliation evidence and initialization readback.
  Refresh the existing query-owned System One/Decisions histories from either
  native diagnostic entry without remount, cursor replay, or health inference.
  Unknown-ID correlation remains separately owned and unresolved in this slice.
- Expose case-independent local diagnostic observation and memory readiness in
  Ma'at. Reuse confirmed first-use initialization and exact data-only record
  reconciliation, retain structured non-recorded observations on refusal, and
  consume each confirmation once. No automatic initialization, retry, repair or
  resend follows an uncertain record. Complete-reply loss before its record ID
  is captured remains an explicit protocol recovery limitation; this is not full
  Diagnostics/export or installed qualification.
- Page diagnostic restart discovery across both request and historical-record
  collections with explicit coverage, snapshot/query-bound continuation and
  changed-read restart. Preserve strict whole-store/WAL validation and exact UUID
  lookup; do not truncate or treat the first empty request page as complete.
- Finish exact retained not-submitted result WAL before absent-journal inference,
  then fence normally without observation or append. Reject explicitly empty
  request selectors before they can fall through to legacy confirmed recording;
  omitted selectors retain legacy behavior.
- Preserve critical-first local diagnostic presentation after privacy projection.
  Raw triage screens and native finding details use severity then stable ID;
  canonical System One verdict order and retained hashes remain unchanged.
  Keep the original first-critical fixture assertion and add canonical-equality,
  privacy, guidance and native display-order regressions. Targeted Go qualification
  is recorded separately; no native runtime result is implied by authored fixtures.
- Retain bounded defined scalar fields when an owned Darwin wait result is refused,
  including expected/observed PID, UID, signal, code/status and ABI offsets. Do not
  read or retain pointer/reserved bytes, argv or environment. Preserve all positive
  wait checks and original failure debt. Diagnostic source only: the5b real-true
  failure remains unresolved pending actual field readback, not a repaired lifecycle.
- Bind live ordinary child credentials/start/group to the exact unreaped Popen
  handle before payload release. Interpret Darwin's unfilled waitid UID using that
  custody, never zero alone. Keep foreign UID/group, changed/missing/reaped handle,
  ECHILD and malformed wait refusals; preserve quiescence/reap/absence and debt.
  Adds direct binding/refusal fixtures. Prior failures are retained and the real
  native probe/full local-first and Stack Lab qualification remain pending.
- Local CPU admission: complete verified quiescence after the final SIGKILL wait;
  persist typed recovery intent before the durable execution fence; atomically
  publish and resume exact cleanup resolution through archive and fence failures.
  Retain original debt bytes and refuse conflicting evidence without signal/replay.
  Adds inert boundary fixtures. Source only: native lifecycle, installed offline
  behavior and the remaining original Tier1/Stack Lab obligations are not claimed.
- Local CPU lifecycle: accept macOS's signed UID process-table representation while
  refusing foreign group members and malformed rows. Observe exact owned-child
  termination through public non-reaping libSystem waitid; never infer exit from
  libproc absence. Preserve the pre-release identity, quiescence/reap/absence gate
  and uncertainty debt. Adds inert SDK-ABI, ECHILD, identity and parser controls.
  The original1c native-true failure/debt is retained; native requalification and
  the broader original Tier1/functional Stack Lab obligation remain open.
- The existing Ma'at front door gains explicit `--scope local` for one bounded,
  same-user cooperative CPU-floor job without a router request or fabricated Ra
  session. Private intent/terminal evidence and a retained kernel lock distinguish
  local execution from fabric delivery. Shared/pod bookings and the default fabric
  path remain unchanged; transport errors never trigger local fallback. This is
  source-only partial local-first delivery, not whole offline/fleet qualification.
- Bind the existing knowledge-surface source guard to the canonical local
  refresh owner, separate supported flags and typed receipt, and the current
  bounded MCP archive reader. Check native retained-view failure wording only
  when a view exists, preserving the unread/unverified branch. Add inert
  source-mutation coverage for these routes and no-export/legacy-delegate
  refusals. Production refresh and archive behavior are unchanged.
- Keep standalone Fabric machine output to one JSON value while preserving reader refusals and selected-writer checks.
- Embed and serve the canonical Fabric JavaScript through the existing asset route, and retain a scrollable same-store detail view with Back navigation.
- Give Fabric freshness and lane drill-down their own observation while keeping memory inspection available independently of router data.
- Use the normal local executor for a configured endpoint proven to belong to this Mac and account; preserve strict remote SSH/proxy behavior for remote targets.
- Bound metadata-child and configured-account lookup lifetimes, and keep uncertain owned-child cleanup terminal rather than starting a fallback payload.
- Bound Darwin kernel identity probes to pid_t, compare the full kernel code identity, and expose only allowlisted probe diagnostics.
- Support an exact-version whole-app rollback through the existing signed-PKG, Ma’at attempt and installed app/helper readback owner. Require the selected target recovery capability and retain ambiguous handoffs without replaying Installer.
- Bind rollback fixture URLs to the full selected version and exercise actual Cobra flag parsing while restoring shared fixture state.
- These notes consolidate imported source changes from the feature-freeze branch. Qualification and installed/release status belong to the existing Stack Lab composition record and its evidence; this fragment does not assert installed or commercial release completion.
- Capture a private immutable Fabric generation and derive common task/message
  gauges and observed transitions once. Existing board-serve, dashboard and menu
  read paths consume these facts without child CLI reacquisition or independent
  task-age classification. Preserve registry/ledger lane union, including taskless
  services; missing runtime evidence stays unknown. Inclusive active contains its
  blocked subset.
- Keep board routes, router-board.v1/full task and phase details, Horus
  router-surface.v1, standalone/once, no-store/CORS/method restrictions and failed
  source/SSE invalidation. The read-only route set excludes the existing arm
  mutation. Canonical Fabric task privacy/paging and semantic colors remain intact.
- Source and inert fixtures only; admitted qualification and actual existing
  consumer readback remain required. No listener retirement or installed/release
  completion is claimed.
- Complete original Fabric R1/R2 source: bounded canonical open-task rows and
  clicked-observation detail/provenance on the existing web board; digest-bound
  continuation and explicit refresh on drift; private payload/reference exclusions.
  Share producer-assigned state roles through existing native/web brand tokens.
  Adds inert privacy/paging/interop/role regressions. Source-only, not executed;
  installed adoption and Nexus/Horus convergence/conditional8734 retirement remain
  open and are not inferred from completion mail or prior ce8 qualification.
- Complete existing FabricBoard joins for canonical leased runtime, measured host
  facts and real FleetTracker status transitions. Current web and native headline
  projections consume the same stream-separated producer. Unknown observations
  remain unavailable, known zeros remain values, and one-shot/first-read activity
  is explicitly unseeded. Source-only candidate; independent/native qualification
  and foreign consumer mapping remain open. No new router store, service or policy.
- Commit authenticated inbox claims and their session ownership in the same
  store transaction (DC01). A failed owner-binding write rolls back the item
  lease and claim counter instead of acknowledging a usable unbound claim.
  Existing local/unclaimed and delegated close compatibility is unchanged.
  Source qualification and installed backend adoption are separate evidence.
- Refs: docs/ADR-068-ROUTER-A2A-MCP-FRONT-END.md,
  internal/routerstore/README.md.
- Preserve the existing no-complete-commercial-release update/recheck promise
  when composing the additive whole-app rollback recipe. Keep its existing
  installed-product preservation behavior, source guard and all rollback outputs.
  This corrects recipe metadata; no update, Installer or runtime behavior changes.
- Remove personal identity, private portfolio, retired agent lanes, and aspirational
  service dependencies from the native Ask Sirsi stock prompt. Clarify Ra/Horus,
  Hermes protocol/Mercury transport, Ma'at/Seshat, and evidence-bound optional model
  roles. Execution, routing, permissions, schemas, and root lookup are unchanged.
  Source-only candidate; no model invocation or compile qualification claimed.

## 2026-10-25 — v0.24.137 release candidate

- Preserve paragraph-form notes, complete-entry duplicate identity and unchanged
  versioned history through release preparation; regression fails before the fix.

- Each in-process Stack Lab accessibility fixture now first reads independent
  public SwiftUI Text/Button controls and presses the actual control once. If that
  independent oracle is unavailable, the fixture reports an explicit diagnostic
  skip before inspecting product content. With a working control, all original
  content, handoff and scrolling assertions remain failures when unmet.
- No product view, recipe content or accessibility representation is replaced.
  Non-AX semantic tests remain active. Skips do not establish accessibility
  completion: exact-source external evidence is separately required for all29
  Ma'at components and scrolling/Apollo/Ma'at handoffs, release handoff, short wing
  and full component fields. Existing finite36e9 external receipts and prior
  644/239 failures retain their original scopes; no new runtime proof is claimed.
- Preserve Mercury's offline/invalid/partial read states and individually fresh partial observations, while retaining unknown aggregates and independent local aging. Manual and periodic refreshes now share one visibility-bound owned task; superseded/cancelled native reads cannot publish a late result. Add an actual Go mixed-freshness export for native/web parity qualification.
- Restore the retained read-only Mercury web and native hardware/cable presentation over the canonical Go snapshot: shared headline, partial eligibility, local expiry, run/calibration/provenance detail and explicit unknowns. Preserve strict same-origin web assets, owned read cancellation, reduced motion, separate Ra/transport evidence and Power Unknown. Map all four existing consumer components and correct stale native-endpoint canon; visual/installed parity remains unqualified.
- The Mercury web renderer no longer retains a prior read's activity lamps when
  the current Go projection supplies an empty/null lamp vector. A fresh idle null
  vector clears prior lamps; a missing vector is explicitly unavailable rather
  than inferred off. Current arrays and existing aggregate eligibility remain
  authoritative.
- An actual embedded-renderer active-to-idle regression covers null, missing and
  empty vectors, zero active cables, idle context, withheld hero cells and stopped
  motion without a clock-triggered fetch. Both existing DOM fixtures now implement
  the production mount's appendChild call with node ownership/return semantics;
  their original cancellation/expiry assertions are retained. The frozen5d53
  attempt's four passing Node cases and two pre-render fixture failures are not
  reclassified. No new execution, Swift change or whole G1–G5 completion claimed.
- Mercury's web activity lamps, active-cable count and context now use the same
  existing aggregate eligibility as its headline measurements. Direction expiry,
  partial reads and envelope expiry withhold current aggregate claims while
  individually eligible directions remain visible. The local aging clock does not
  fetch a new snapshot.
- Native workspace reads now bind loading cleanup and evidence publication to
  their owning refresh invocation. A canceled older read joining its children
  cannot clear a newer refresh's loading state or replace its evidence/errors.
  Canonical monitor generation and structured child cancellation remain intact.
- Direct embedded-renderer and workspace-owner regressions are authored only.
  This source successor preserves the original G1–G5 scope; qualification, visual
  fidelity/accessibility, configured recovery and installed/per-Mac obligations
  remain separately open. No transport/reader/schema or service policy changes.
- Expose Local memory recovery with an always-visible Inspect control at the
  ordinary Ma'at workspace root, outside Casebook loading, empty and error states.
  Reuse the existing engine-owned prepared-receipt inspector, exact confirmation
  and recovery refresh callbacks. No selected case, synthetic journal row or
  manual digest is required. Add production-root entry/callback fixtures with
  no MaatCase, preserving prior component tests and private custody policy.
  Source-only pending qualification and separate visible-window proof.
- Retain and verify complete Ma'at preflight receipts before Casebook projection and managed-watch admission, without receipt bookkeeping staling its own semantic registry snapshot. Native historical receipt inspection preserves prior evidence on unavailable, mismatched or cancelled reads; historical results never authorize a new action.
- Resume only exact interrupted Ma’at receipt writes before reassessing eligibility, and expose separately confirmed historical recovery for complete retained targets. Verify private current-owner custody on receipt and WAL reads without changing modes or granting an action.
- Fix recovery reachability when the first preflight receipt is fully retained
  but its write commit fails before Casebook projection. The existing memory
  inspector now discovers and displays verified complete historical bytes and
  their exact intent/store binding. Native liveness setup offers separately
  confirmed recovery through the canonical receipt command without a Casebook
  receipt row or manual digest lookup. Missing, changed and unrelated debt stays
  unavailable. Recovery creates no decision, attempt or installation and requires
  fresh ordinary assessment and consent afterward. Source fixtures are authored;
  qualification and installed workflow evidence remain pending.
- Own-lane cause-fixed recovery accepts an inactive blocked original with
  ordinary attempts remaining. It consumes the next attempt with the existing
  authenticated transaction, evidence audit and row-version fence; it never
  resets history or marks the task complete. Pending/in-progress below-ceiling
  tasks retain ordinary claim semantics. Focused qualification passed; protected
  integration, independent review, release and real-row deployment remain open.
- Refs: docs/stacklab/maat/canon/OWN_BLOCKED_TASK_RECOVERY_PLAN.md;
  docs/ADR-061-DURABLE-CONTINUOUS-EXECUTION-ENFORCEMENT.md.
- Complete the local managed-watch failure-memory loop with typed direct-attempt intake, stable-key recurrence prevention and exact local owner disposition. Native Casebook reviews full retained evidence, confirms “Accepted — not repaired,” reconciles interrupted data-only phases and returns fresh observations to the existing controlled resolver. Unknown actions stay pending and installers never replay during reconciliation. Source candidate; qualification and remaining operational rows stay explicit.
- The optional legacy root-relay maintenance app path now binds each reviewed
  operation to a controller-issued durable ticket and monotonic generation under
  the existing service lock. Explicit resolution records a matching result or
  fences delayed arrival before offering fresh consent. Old or empty status never
  clears a newer unknown receipt. Cancellation preserves uncertain outcomes;
  recovery, abort and replacement restoration require their own captured tickets.
- Protected-engine preflight is bounded and checks the installed helper's native
  protocol/release against the signed app before authorization. A reachable app
  action prepares and rechecks the exact running release's normal PKG, including
  published SHA256, package trust, replacement metadata, payload and helper
  compatibility, before opening macOS Installer. Installation and fresh installed
  pair verification remain separate; a DMG handoff or an older incompatible PKG
  is not substituted.
- This is an unqualified source successor to the retained 54d bridge review and
  failed fixture-compile attempt. Authored inert fixtures are not execution or
  installed-recovery evidence. Existing modern service/agent authorization and
  producer-covered Studio maintenance remain unchanged; this fallback adds no
  Studio rollout gate or automatic service action.
- Add a narrow one-shot macOS-authorized app route for legacy root-relay
  maintenance. Keep the GUI unprivileged and execute only the qualified protected
  installed engine with closed public request data and a minimal environment.
  Preserve existing registered-agent authorization, controller/journal fences,
  LR01–03 recovery, captured restore bytes and unknown-outcome debt. Retain model
  state across workspace remounts. Missing or drifted protected installation stays
  unsupported with an in-app normal signed-PKG prerequisite; no bundle/PATH root
  fallback, daemon, router DB or credential forwarding is introduced. Inert
  quoting, denial, frame, identity and lifecycle fixtures accompany the source;
  actual administrator/service execution is not claimed.
- The legacy relay panel now offers authoritative public-binding inspection and
  explicit confirmed reconciliation when its saved public receipt is unreadable.
  It recovers an exact controller binding or obtains a new serialized preview
  reservation for the selected retained payload. The public binding is stored and
  read back, then the existing matching-result/fence control is required before a
  fresh preview and new service consent. Empty status never resets uncertainty.
  Unreadable-byte count and bounded-prefix digest remain labelled as unknown past
  outcome; no manual preferences deletion or service replay is requested.
- Installer preparation and final verification now share the bridge's bounded
  preflight mechanism. Signed-app and bundled-engine identity checks run off the
  UI actor; deadline, cancellation, generation and consumed consent are checked
  before command submission and before opening normal Installer. Late read-only
  probe completion cannot revive an expired operation.
- Direct inert fixtures include the actual controller's empty wire shape and
  late-ticket refusal, public persistence/readback failure, changed bindings and
  stalled Installer identity. This source successor preserves6f40's separately
  qualified203+203 Go events and21 Swift methods without treating them as proof
  of these new paths. Real OS authorization, Installer, native image/service and
  installed recovery remain separately unproved. No Studio rollout gate added.
- Add an exact root-relay legacy maintenance transaction and startup-held producer
  protocol, separate from ordinary/producer-covered refresh. Private durable phases,
  selected instance/artifact bindings, positive retirement checks and quarantined
  unknown envelopes support explicit transaction-bound recovery without replay or
  old-work drain claims. Add inert controller, command, journal, custody, startup,
  wire and physical admission fixtures. Native loaded-image binding, application
  root-host integration and installed qualification remain open; this fallback is
  not an additional gate on the supported Studio route or published135.
- Route legacy maintenance authorization through the selected protected relay's
  existing direct canonical configuration, in memory only, so a pending spool hold
  does not block fresh owner/grant verification. Preserve the registered actor,
  thread, native runtime and exact lifecycle-service grant contract; retain ordinary
  refresh authority behavior. Add inert protected-configuration, real owned HTTP
  session and current-runtime/grant fixtures. Privileged native app-host execution
  remains absent in the baseline; no administrator prompt, daemon or fake GUI
  identity is substituted. Add shared global custody dimensions, durable atomic
  prepare-before-journal startup holds, marker-cleanup generation recovery,
  pre-retirement abort, and exact replacement restoration with retained backup/stage
  debt. Casebook consent binds captured plans and exact transaction identity; the
  host refuses ordinary user-process operation rather than acquiring privileges.
  Source candidate with initial compiler feedback, not installed qualification.

## 2026-10-24 — v0.24.136 release candidate

- Return the existing typed lane-scope authorization error before task recovery
  validation or transaction entry. The actual private4ab cloud canary refused
  foreign authority with HTTP500; authenticated scoped/operator inspection and
  claim controls now require403 and unchanged own/foreign task rows and audit.
  Preserve that failed canary and its signed artifacts; no public release or
  host adoption is inferred from the source correction.

- Retain the concurrently merged bounded PostgreSQL pool configuration:
  default4, explicit1–64, invalid values fall back4. Pool sizing is not evidence
  of deployed capacity, outage recovery or additional database authority.

- Establish private0700 positive failure-memory fixtures explicitly under public
  test umasks; preserve production policy and a public0755 refusal regression.

- Canonicalize positive archive/CLI fixture temp roots only; preserve the product
  no-follow boundary and explicit symlink-home refusal. Retain the failed normal
  protected push and aliased-versus-physical causal control as separate evidence.

- Prevent relay forwards from automatically following redirects, so a later redirected TLS/dial failure cannot replay an original POST already received by the canonical service. Preserve the shared transport, pins, timeout and client policy; add actual307/308 no-replay controls and join owned stalled-handshake fixture cleanup.
- Reconcile the cumulative commercial release source verifier with the explicit private-draft POST publisher and retained creation identity, preserving tag/source binding, paired readback, Apple trust and no-clobber checks; add inert full-verifier mutation controls for the executing creation invariants.
- Retain the controlled diagnostic workflow in its existing navigation frame so Back preserves pending/unknown re-screen receipts and once-only write custody; keep disappearance cancellation and fresh-read checks unchanged.
- Remove an unused private history reader wrapper; retain the counted reader and all history bounds unchanged.
- Open canonical local System One findings in Pantheon's existing controlled resolver after a fresh identity-bound diagnostic read. Preserve the original case, dedicated repair custody, separate repair consent, and a once-only confirmed fresh-screen return path; never execute retained recovery hints or infer resolution from re-observation.
- Compose the independently qualified archive, operational watch, credential observation, native partial-receipt, model-routing, original-task recovery and release-publication deltas on released 134 plus Ra's merged fleet-check. Preserve current package modes and normal release custody. Combined tests, independent acceptance and commercial release are not inferred from donor qualification; original ledger obligations remain open until their full proof is satisfied.
- Recognize the exact canonical relay health summary as validated root metadata
  during supported root-relay refresh. Preserve real queue checks and unknown
  entry refusal; allow validated atomic summary replacement between bounded
  namespace observations, while retaining publication staging as busy/debt.
  This source candidate has no installed-success claim. Main retained the
  deployed-layout and actual-publisher ENOTDIR regression on test-only `9238be90`.
- Relay: a stalled TLS handshake is recognised by net/http's own error, not by its text.
- Retain the exact GitHub draft ID returned by one authenticated creation,
  then verify that selected draft directly instead of rediscovering it through
  changing release-list pages. Preserve full bounded absence proof before
  creation, recheck the remote tag, require HTTP201 and exact private ID/tag
  fields, and retain unknown creation outcomes without another create/upload.
  Keep private paired-byte readback, Apple verification, publish-last ordering,
  public-byte readback and no-overwrite behavior. Inert regressions cover the
  observed post-create ambiguity class and malformed/unknown/drifting identity;
  actual service acceptance remains proof for the next normal release.
- Correct the a622 source-review findings: map optional `json_object` from the
  existing selected Pantheon profile to three-state capability evidence for
  that exact endpoint/model, and preserve `--route` consent when measured
  alarms stop model inference. Format/determinism flags alone do not construct
  the provider ladder or bypass the heuristic stop. Inert fixtures cover the
  real profile/resolver/Cobra/HTTP path and selection isolation. No installed
  profile, SNE schema/service, credential or deterministic wire mode changes;
  qualification remains unrun at this source checkpoint.
- Restore original optional model-router JSON-generation and determinism inputs
  with explicit unknown/unsupported capability refusals, shared effective
  requirements across routing/override/fallback, direct-provider checks, and
  redacted requested/effective mode evidence. `ask --response-format=json-object`
  is distinct from the unchanged `--json` envelope. JSON+stream is refused;
  malformed/incomplete JSON never causes replay. Existing configured backends
  gain no inferred capability or invented determinism wire mode. Source-only
  fixtures and qualification preparation do not establish installed completion.
- Put the inert ask-generation fixture helper's error return last and adjust
  its callers to satisfy ST1008. No production code, test inputs or assertions
  change. The prior b3 qualification remains retained as failed at lint; this
  source-only correction does not claim a new qualification result.
- Preserve context-window qualification across local, remote-escalation and
  judgment routes, including malformed-class and negative-context refusal.
- Preserve Cobra-selected human/JSON writers and themed output while adding
  the new generation and streaming paths.
- Surface synthesized stream EOF/cancellation once after partial output,
  retaining decision-journal failures without fallback or replay. Combined
  release qualification remains separate from the donor's finite evidence.
- Execute the closed typed read-only `maat.active-incident/v1` recurrence guard
  only for verified active exact-scope incidents. Bind evaluated guard identity
  to embedded implementation/dispatch source, not a hash of a caller's label.
- Unsupported matching IDs/versions return unverifiable. Terminal/out-of-scope
  incidents do not execute guards or appear as measured checks; mixed outcomes
  retain actual checks without claiming complete evaluation. No incident rewrite,
  imported command, host probe, new service or authorization is introduced.
- Open catalog leaves nonblocking before retained-FD regular-file and bounded-read
  checks, refusing FIFOs without waiting for a peer.
- Author dispatch/scope/digest, FIFO/size, reopen/failed-write debt, independent
  concurrency and journal-failure regressions; update the StackLab component and
  upgrade contract. Tests/builds have not been executed by this source producer.
  Historical342 receipt custody, all eight authoritative operation integrations,
  wider surface convergence and installed proof remain separate/open.
- Bind the existing closed Ma'at repair to the canonical running engine and
  ordinary HOME through the shared local plist, installer and inspector APIs;
  remove its developer-checkout dependency without changing legacy routed run.
- Preserve ordinary owned 0755 `.sirsi`/`maat` ancestors without chmod or
  sentinel changes, while keeping the actual failure-memory root private;
  recheck the complete EDA snapshot under the attempt-admission lock.
- Route repair review through the bounded local inspector, including exact
  legacy/unloaded metadata findings while refusing disabled or unknown state;
  retain historical projection separately from a fresh current observation.
- Make `liveness-watch status` require the exact local configuration and loaded
  state rather than plist-file presence alone. Source-only; qualification and
  installed behavior remain unclaimed, and the other seven Ma'at operational
  rows remain open.
- Keep standalone persistent installation on the same packaged-engine
  resolver/verifier, and accept bounded signed `launchctl list` status values
  while continuing to refuse malformed tables.
- Correct the default-store existence probe to use the actual one-result
  `unix.Fstatat` contract without changing its ENOENT/refusal checks.
- Explicitly set liveness `OpenStore` test roots to 0700; preserve the
  production private-root validator unchanged.
- Assert the native read-only probe sequence including both independent
  `launchctl print-disabled` observations; forbidden operations still fail.
- Validate HOME ownership from a no-follow native directory descriptor rather
  than asserting an `os.Lstat` platform `Sys` value is `unix.Stat_t`.
- Bind the existing managed liveness-watch repair to the fixed per-user Ma'at
  failure-memory store, exact reviewed action manifest, unchanged exact-scope
  preflight, durable attempt, and fresh exact post-action observation.
- Add explicit no-import first-use initialization and fail-closed inspection of
  interrupted, missing, unbound, or corrupt store state. Native Casebook presents
  confirmed initialization and safe inspect/re-observe controls through fixed
  canonical-engine arguments; it does not direct the operator to Terminal.
- No SNE source authority, shared interchange schema, other operational row, or
  model/credential behavior changes. This is source-only and unqualified; the
  other seven integrations and installed proof remain open.
- Fence both native Ma'at history loaders by refresh generation. Delayed or
  cancelled responses cannot replace a newer page or query; current failures
  retain the latest committed projection and its matching continuation.
- Keep Ma'at history filters ahead of bounded page selection, preserve explicit
  empty-array and query-versus-after-cursor provenance, and continue exact native
  action reads only across the same query and snapshot. Owner acceptance can
  locate an old exact review through a separate bounded strict journal scan;
  tolerant history cursors never authorize mutation.
- Retain exact native read progress across explicitly continued interactions,
  bind it to the selected action generation, and keep raw evidence multiplicity
  separate from hidden relationship rows. Charge selected-record rereads and
  limit finalization to the remaining budget or one bounded dependency bundle;
  empty, incomplete, after-cursor and failed-refresh states remain distinct.
- Project binary updater outcomes and unresolved attempts through the same
  Casebook overlay before history status/text filtering and page selection.
  Preserve binary-only repair success separately from other findings and failed
  floors, and retain typed inspect/re-screen routes and receipt search.
- Owner acceptance keeps its strict journal mutation path. Source fixtures and
  static inspection do not qualify installed behavior or execute an updater.
- Carry the merged Ra TLS-handshake retry/outbox correction into the full
  corrective candidate. Keep its complete seven-input scope and unresolved
  runtime obligations active while SSA publishes the separately ready fixes
  through one normal commercial release train. The next released baseline is
  the starting point for subsequent integration, not permission to discard
  unfinished application work or relabel diagnostic passes as repairs.

## 2026-10-24 — v0.24.135 release candidate

Ready135 qualifies the merged TLS/fleet corrections, bounded release helpers,
signer-alias defaults and explicit public-mode fixture setup. The assembled
older fragments below retain their historical source-only or partial-evidence
limits; this consolidation does not newly qualify every feature or complete
the larger seven-donor Ma'at composition, which remains active separately.

- Use the existing pinned `sirsi-m5` and `sirsi-m1` SSH aliases as ordered signing
  client defaults instead of DHCP addresses. Preserve explicit host overrides,
  strict noninteractive transport, enrolled-service checks and signature checks;
  do not enroll hosts, change trust or launch signing services. Denial-only
  causal fixtures cover unset/empty/default/override selection and reject the
  former DHCP defaults without contacting any signer.
- Run router package setup/tests in a returning helper, then exit outside it,
  allowing both owned temporary-root cleanups to run after passing/failing tests.
- Register cleanup immediately after each creation, retain directory identity,
  refuse substituted paths and report cleanup debt. Preserve nonzero test exit
  codes; cleanup failure turns success into failure. No atomic same-UID race or
  abrupt-process-termination cleanup guarantee is claimed.
- Add actual-test-binary subprocess fixtures under private TMPDIR, plus inert
  setup/removal failure callbacks. Reaper/grant stubs, DB isolation and dispatch
  override stay unchanged; no dispatch fallback or runtime API change.
- Move the existing router A2A MCP implementation into one `internal/routermcp` library, exposed through canonical `sirsi router-mcp` and a thin legacy launcher. Preserve bare tools/schemas/resource, strict completion and lease-expiry/fencing; isolate local registration/claims per instance and join heartbeat cleanup on EOF/cancellation without library process exit. Generic `mcp` is unchanged. Add actual protocol manifest and inert lifecycle/entrypoint fixture source, transferring the real completion-helper matrix. Managed-client config migration, explicit RPC-audience binding and installed-caller proof remain open; no second packaged engine or full MCP rollout claim.
- Add a separate macOS router MCP configuration plan/apply command for one explicitly selected existing Claude Code top/project or Cursor stdio entry. Only the exact owner-local standalone Go payload with empty argv can migrate to the existing qualified signed installed `sirsi router-mcp`; generic MCP, env/cwd/settings, credentials and server authority remain unchanged.
- Bind confirmation to raw bytes, selection and source/target identity; preserve unedited bytes, redact preview values, and reuse retained nofollow/create-only backup/staging publication with durability/readback and explicit recovery debt. No client restart, automatic restore or live configuration action. Source fixtures are authored, not executed; actual client selection, signed publication and reconnect/caller proof remain open.
- Bind each router MCP instance's tools and post-registration heartbeat/close to its actual registered agent/thread using the existing authenticated MintSessionForThread route. Explicit callers never borrow ambient identity or disk session caches; canonical marker recovery no longer exports process environment. Supply a unique real registration ID per instance without changing ordinary registry reuse policy.
- Unwind the router/context stdio lifetime on malformed/read errors, failed response writes and short writes, before another request executes. Preserve generic MCP framing behavior and existing thread/lease/completion authority. Add owned remote audience/same-PID, mismatch and terminal-I/O regression fixture source. Managed-config migration and installed-client qualification remain outstanding; no tests or runtime actions are claimed by this source correction.
- Route the actual router MCP work-board handler's durable item and thread reads through its instance-bound store and the existing shared projection/loaders. Preserve public board shape, pace calculations, best-effort peer loading and legacy file-mode behavior.
- Keep post-registration heartbeat/close on the registry mode selected for the connection: explicit StoreWake=0 remains the existing JSON compatibility lifecycle with exact owned-target fencing, not forced durable resolution or authenticated RPC isolation. Add actual board-handler audience assertions and real owned JSON registration/heartbeat/EOF-close/sibling-preservation fixture source. No tests, build, runtime cutover or installed completion is claimed.
- Accept only the two observed literal six-argument profiles ending with
  `/var/sirsipantheon/relay` or `/private/var/sirsipantheon/relay`.
- Do not normalize paths, resolve aliases, rewrite plists, or change flags,
  authorization, root/artifact/instance bindings or the retained physical-spool
  no-follow/quiescence probe.
- Add explicit positive profile and lookalike/escape/alias refusal fixtures using
  existing native doubles. Source-only; main owns admitted qualification.
- Align Ma'at's release-source preflight with the released130 shared notarization helper, selected signing keychain, and enrolled signing-client delegation instead of obsolete inline-command and temporary-keychain prose. Explicit artifact modes, direct signing identity/credential alternatives, awaited fail-closed notarization, and returned-artifact verification remain observed controls.
- Source repair guidance no longer infers missing owner certificates from missing source text. Public local certificate readiness and actual release/signing/notary/publication proof remain separate; no packaging, credentials, or release policy is changed.
- Replace miniature source stubs with owned copies of the hash-pinned published130 release-route files; add causal missing-control and Casebook recovery regressions. These fixtures observe source only and execute no signing, notarization, service, or network command.
- Recognize the selected-keychain file check's actual backslash-newline continuation together with its fail-closed absence branch; removing either control remains a causal source refusal.
- Stage the commercial DMG/PKG pair in a private release draft, reverify the
  existing Developer ID/staple boundaries and exact remote SHA256 bytes, then
  publish. Published retries are read-only exact-byte checks; partial or
  mismatched public records refuse without asset overwrite. Preserve canonical
  Go cask/build/signing authority and always-run keychain cleanup. Add inert
  fake-gh regressions and a retained per-attempt verification receipt.
- Use codesign's required `=anchor` inline-expression argv and keep publication
  state unknown/null until a remote state is actually observed, including
  durable receipts for early verifier or lookup failure.
- Source-only corrective checkpoint; no actual release, signing, notary,
  installation, tests or build execution is asserted by this fragment.
- Discover private release drafts with an exact id/tag_name/draft projection on authenticated100-record list pages, preserving the ten-page/1000-record coverage and one-MiB projected-response limits. Selected-ID/tag metadata and assets remain full; complete absence, exact draft identity, publish-last readback and no-overwrite rules stay unchanged. Incomplete or oversized discovery still refuses.
- Invoke official package-mode, PackageInfo and publication Python helpers with explicit `-B`, preventing imported helper bytecode from dirtying release source before canonical Go cask checks.
- Add inert heavy-history/discovery refusal coverage and a real copied-helper fixture proving no bytecode side effects without an ambient environment bypass. Source fixtures are not live publication proof; SSA's existing134 recovery remains separate.
- Relay: a stalled TLS handshake is retried and queued, not reported as an unknown outcome.
- Align the node-status held-outbox fixture with the existing private relay observation contract: explicitly owned0700 root/lane/outbox,0600 inert record and valid root-bound metadata summary. Preserve the no-health-error, held-count and read-only assertions; pin store-wake off and trust-group empty so fixture collection cannot use a live pending-store client. Add explicit missing-publisher/direct-coverage and nonprivate-root refusal controls. Production observation, privacy, no-follow and ACL policy are unchanged.
- Separate GUI filesystem access from relay-owned retry observations. The existing relay loop publishes bounded, versioned, per-lane name/count metadata under independently validated producer/root policy and the exact declared reader group; private outboxes and request bodies remain untouched. Missing, stale, malformed or partial evidence never becomes zero or a complete aggregate, and metadata failure does not stop transport.
- Ra shows fresh service-managed private outbox counts without offering an unsupported local repair. Refresh revalidates producer time; eligible same-user repair uses typed command results followed by separate forced-board verification. Missing publishers require an owner-managed update, not automatic restart or permission changes.
- Add owned/inert Go and native regression fixtures plus the existing Ra/Horus Stack Lab recipe inventory. Source only pending Main qualification; no installed or all-host delivery claim.
- Retain expired direct-readable retry rows as unknown evidence, and track incomplete inventory independently of optional publisher availability. Freeze repair confirmation to agent/canonical-spool/root identity; changed offers launch nothing, and other-root readback cannot verify an approved repair. Add direct R1/R2 regressions without changing the Go repair authority.
- Carry native consent's root device/inode into the Go retained-descriptor mutation boundary. Refuse same-path valid-root substitution before chmod; preserve legacy unpinned CLI compatibility and existing ownership policy. This remains a cooperative check, not hostile same-UID atomicity.
- Inspect Darwin ACLs through the supported libSystem `fgetattrlist` SDK bridge, not a direct syscall. Darwin without cgo fails closed; owned native fixtures cover nonempty ACL refusal and retained descriptor binding.
- Preserve the RDMA legacy sysctl command status rather than treating nonempty
  failure diagnostics as loaded-family evidence. Trust only successful output
  matching the retained historical date/time and RDMA_family version shape;
  unfamiliar output falls back to the validated kmutil inventory. This is a
  conservative compatibility recognizer, not a newly verified native format.
  Shared command handling, NVRAM reporting and device qualification are unchanged.
- Validate the observed kmutil loaded-kext table header and every row before
  reporting RDMA-family presence or absence. Match the exact family bundle ID;
  malformed successful output and command failures remain unknown with a reason.
  Permit only the exact observed release-variant notice before the table.
  This read-only telemetry correction changes no NVRAM, enablement, hardware
  support, or transfer qualification. Fixtures preserve observed native table
  shape with live load addresses replaced by representative constants.
- A cancelled Ra board refresh no longer publishes a bundled-reader launch error or a late board after navigation. The previous board, observation time, and error remain unchanged; loading is released and a fresh retry can read normally. Real uncancelled launch, timeout, exit, and decode failures retain their recovery behavior.
- Add actual `loadRouterBoard` entry fixtures for cancelled capture mapping, non-cooperative late success, already-cancelled refusal, and successful retry. These use in-process held reads only, not a router, service, or model. This source correction does not itself establish the exact runtime cause or installed successor qualification.
- Correct the cancellation fixture's failure-message spelling to satisfy the repository lint contract; assertions and provider behavior are unchanged.
- Validate the bounded JSON completion envelope returned by the existing one-token readiness probe. HTTP 200 alone no longer marks a provider ready; malformed, error, empty, unterminated, trailing-data, oversized, cancelled, or failed completion responses remain unavailable. Valid one-token `length` and reasoning-only terminal responses are accepted.
- Add inert HTTP fixtures that exercise served-model discovery and the real readiness POST together. These fixtures are authored evidence and remain unqualified until the repository owner runs them.
- Keep the bounded response read compiling, and make the cancellation fixture prove POST entry, cancellation observation, and bounded cleanup of its coordinator.
- Add a finite own-lane task evidence relocation operation for already-preserved
  local artifacts, without generic task-update widening or task lifecycle,
  timestamp, accounting, history, scope or lease changes. Exact public-row CAS,
  transactional provenance and exact-manifest/after-state replay refuse drift.
- Default CLI planning checks a nofollow preservation map and replacement hashes
  offline; explicit inspection/application uses the existing configured canonical
  service or relay, including localhost, never an alternate local database.
  Review references and artifact hashes are authenticated actor attestations,
  not server-certified review/filesystem proof. Source fixtures and recipe added;
  execution, publication and any reviewed live repair remain separately admitted.
- Preserve relocated references across ordinary legacy task updates: capture
  raw links with the decoded row, CAS both writers, and boundedly reload/remerge
  reference-only conflicts server-side without new request fields or duplicate
  accounting. Retain status/lease refusal fences, including concurrent renewal.
  Relocation refuses all retained ownership, including expired custody, without
  clearing it: a prior-live delayed completion can otherwise still land. Canonical
  server-writer deployment/compatibility must precede future application; ordinary
  older clients are not gated or required to adopt new flags/roles.
- Bind confirmation to current semantic diagnostic evidence, exact argv and repo,
  including the closed legacy repair path; revalidate immediately before launch.
- Capture each ResultView invocation once; retain non-JSON/error output instead
  of running the command a second time. Refresh/recheck does not replay mutation.
- Share a 4 MiB stdout/stderr budget with nonblocking bounded stdin and monotonic
  capture deadline. Partial output never decodes as success; complete nonzero
  typed reports retain their existing consumer semantics.
- Report owned-child exit unknown after bounded TERM grace without claiming
  descendant cleanup; consume the particular fresh diagnostic read for current
  health, never infer causal repair from stale shared state.
- Add owned inert fixtures and the Stack Lab remediation execution contract.
  Tests/builds and installed UX qualification are unrun; no rollout/completion
  claim. Native visual identity, typed mappings and Go authority are unchanged.
- Independent-review corrections bind offered follow-ups to the report-producing
  directory before consent and fence verification publication by generation.
  Two deterministic regressions added; corrected bytes remain unqualified.
- Install a standard AppKit application menu before the programmatic event loop,
  with Quit Pantheon and Command-Q targeting NSApplication.terminate.
- Keep window-close/menu-bar companion behavior, branding, layout and typed
  engine operations unchanged. No new preferences, settings or activation path.
- Add factory menu/shortcut/target tests, fake-target action invocation and launch
  wiring regression coverage. No real app termination or event posting in tests.
- Admit the exact regular `StackLab/model-router-v1-recipe-v1.json` leaf already copied by the app builders. Update both complete inert package fixtures to the 26-entry unsigned namespace and retain exact path/type/byte bindings, required-leaf refusal, and rejection of unexpected recipes. Symlink and wrong-type controls remain enforced; no wildcard payload admission or model-router policy change.
- Correct model-router v1 completion: `sirsi ask` now uses the router's
  once-only execution path, which may fall down once to a qualified local
  provider for structured remote rate or recognized quota exhaustion. Add
  privacy-dominant per-request lane overrides, an explicit `--route` opt-in
  that leaves Doctor alarms visible, and a bounded private redacted decision
  journal. Unknown streaming/determinism/JSON capabilities and the separate
  provider-readiness correction remain unqualified. Refs: ADR-054,
  `docs/stacklab/MODEL_ROUTER_V1_RECIPE.md`,
  `docs/stacklab/pantheon-pt/canon/TRACEABILITY_MATRIX.md`.
- Migrate the existing native file picker to explicit ADR070 v2: editable
  independent expected head, copyable typed format/example, read-only Go
  validation preview, then frozen file/head/raw-digest confirmation. The Go
  importer rechecks the same bounded bytes before writing; drift requires review.
- Use existing bounded capture, check completion/exit plus exact returned
  contract/version/head and unqualified state (never provider-name trust), and
  consume confirmation once before await. No decode/error/readback refresh can
  replay an import. Keep selected inputs editable after failure and retain the
  original operation receipt if the separate Casebook refresh fails.
- CLI and native are the only existing public source-import writers. MCP,
  terminal and dashboard remain read-only projections; deterministic host and
  release/credential preflight writers and historical v1 reads remain unchanged.
  No v2 downgrade, native exemption, model/service operation or gate activation.
  Authenticated calibration lifecycle remains OPEN. Fixtures are source-only,
  unrun; no installed or visual qualification claim.
- Ma’at’s Claude admission classifier accepts terminal shell whitespace on
  foreground supervised runs, registration and source reads. Previously a
  trailing newline was classified as a forbidden extra command. Interior
  commands, background runs, expansions and direct unadmitted workloads remain
  checked; parser regression tests never execute their command text.
- Source/control reads may suppress stderr to the fixed `/dev/null` device.
  Arbitrary file targets, append/descriptor duplication, supervised-run
  redirection and direct workloads remain refused. This separately addresses
  the exact CompassPoint source-read payload, which contained no newline.
- Null-stderr recognition retains shell quote/escape and IO-number adjacency,
  so executable `2 > ...` cannot be mistaken for descriptor `2> ...`.
- Unquoted carriage returns are refused rather than stripped into a different
  executable word; quoted carriage-return data is preserved.
- Separate explicit `maat.adr070.source-screen`, schema v2, from historical v1
  and the free deterministic host/preflight policy. Source imports require a
  separate expected head and exact required JSON keys; duplicate, unknown,
  case-alias, null, malformed and oversized packets reject before journal writes.
- Retain per-finding evidence identity and declared evidence recipe/calibration
  identities. Floor evidence is explicitly declared-only, not executed proof.
  Failed/incomplete floor blocks first; valid unqualified imports escalate.
  Imported qualification claims reject, never silently downgrade or authorize.
- Exact R0–R8 policy fixtures use package-private inert qualified context only.
  No production qualification writer, gate activation, model/service call or
  binding approval is added. Authenticated calibration, independent outcome,
  drift and requalification lifecycle remain OPEN; this is not full ADR070 or
  Ma'at completion. Legacy v1 journal reads and host repair/preflight semantics
  remain unchanged. Source fixtures are authored, not executed at checkpoint.
- Accept the historical `sirsi-horus-ssa-20261012` signing identifier only for
  the selected shipped legacy wrapper at its exact OS account-owner home path.
  Retain strict Apple generic anchor and Team `9D382WV988` verification.
- Keep canonical identifier `sirsi` valid for existing legacy payloads, and
  mandatory for every protected replacement. No dynamic identifier trust,
  artifact/hash/plist/instance-pin change, service action or new authority.
- Add per-instance signature-argument, conversion/readback and refusal fixtures
  for wrong path/identifier/team, unsigned/tampered artifacts and plan drift.
  These are source fixtures; main owns actual admitted qualification.
- Horus lane-delivery alerts no longer invent `wake:none`, an empty thread
  registry or a unique repair from an unavailable delivery path. Single-lane
  and fleet notices distinguish the observed lack of a fresh usable thread
  from unknown configuration, stale registrations and actual queue delivery.
  Backlog totals, classification, active-thread suppression and stable dedup
  titles are unchanged. Regression fixtures cover both sides of the rollup
  threshold and demonstrate the old producer's semantic failure.
- Ordinary native Gemma workers now consume the existing lead-owned answering
  grant before provider preflight and stamp/read back that grant on their own
  registered thread before claiming or generating, matching the tool-turn path.
  Missing or unreadable declarations fail closed; no registry, service policy,
  role authority or model lifecycle is changed.
- An answering-authority refusal after generation now fenced-blocks the same
  original with its exact draft for lead review instead of requeueing inference
  until dead-letter. Already-published nonbinding replies still require explicit
  correlation/reconciliation. Block failure reports both errors and the draft.
  Existing dead letters are not reopened or falsely declared completed.
- Added isolated startup-grant/stamping and authority-refusal regression fixtures.
  Source fixtures are not installed worker, model, hosted/all-lane or delivery
  qualification; normal verification and release integration remain separate.
- Stop the optional legacy model resolver at detected WEDGE, preserving its accepted exit-0 conf/sentinel behavior without reaching downloader or empirical probe. HF prefetch now defaults off and requires literal `GEMMA_RESOLVER_PREFETCH=1` for an already-cached non-WEDGE serving model; it never restores missing selected weights implicitly. Keep the still-installable compatibility path distinct from the native worker/SNE, and wire a whole-program inert lifecycle regression into the normal resolver CI guards. Non-WEDGE empirical probe/swap behavior is unchanged; this is not a blanket no-side-effects/offline claim or a broader Gemma completion receipt.
- Attribute the retained `sirsi-gemma-worker.sh` census matcher to the declared
  `gemma-pantheon` worker lane, matching the published native compatibility entrypoint.
- Pin that identity in the existing already-tracked-worker census fixture.
  GPU-server/triage matchers, process matching, registration mechanics, native
  worker ownership and draft-only policy are unchanged. No shell worker logic
  is restored; no claim is made that the exec wrapper remains resident.
- Extracted from the preserved primary checkout. Focused normal/race census
  fixtures pass; restoring the released matcher fails the new identity assertion.
  Installed qualification and release integration remain separate; no service,
  registry or primary-checkout changes were performed.
- E2E TestMain now returns through its owned temporary-binary lifecycle before
  calling `os.Exit`, including build failures and nonzero test exits. Build/test
  nonzero exit status is preserved. Cleanup failure changes an otherwise
  successful exit to1 and reports the exact root and captured identity as debt,
  not a zero-residue claim.
- Recursive cleanup is confined to the retained root; a changed or unknown named
  root is refused, not passed to path-based `RemoveAll`. Empty-leaf removal is
  cooperative, not an atomic hostile-writer identity guarantee. No shared cache,
  pre-existing residue, production state or unrelated TestMain is cleaned.
- Added child-process fixtures for success, test failure, build failure and root
  substitution after both successful and failed test runs. Fixtures use fake
  build/run callbacks through the same lifecycle
  helper; normal outer TestMain still builds the real CLI. No runtime product or
  current-release behavior changes.
- Add the previously named but absent `TestRouterCloseCompletionAuthorization` and `TestHandleCloseCompletionAuthorization` matrices. Each invokes the shipped command/handler and shared completion-proof gate against an owned fixture store: completed evidence commits the actual close/completion; draft, blocked, ready-for-review, missing/malformed status, blockers, failed verification, and malformed JSON refuse without changing the item or consuming the MCP claim.
- Exercise the actual portfolio validator retained byte-for-byte at SHA256 `a4953e61937d8bf03dfe9fbbcd6a0decb3fa44ad56fd4550fab0b0444cbf8ab9`, using a complete owned contract/canon/proof scaffold adapted from its existing final-status qualification fixture. Test-only instrumentation forwards unchanged argv/stdin and preserves the validator's exit status; pathname replacement checks captured-proof behavior without replacing policy. This is a pinned helper/entry regression, not CompassPoint's full workflow, live authority, or installed qualification. No production gate policy changes.
- Add explicit `thread heartbeat --ensure` for the existing registered Codex
  attended automation boundary: strict current durable-host generation proof,
  normal own-scope successor registration/readback and persisted binding before
  fenced heartbeat. Ordinary heartbeat and terminal/foreign identity fences are
  unchanged. Inert source fixtures cover A-to-B ordering and conservative refusal.
  No automation installation, service action, model invocation or installed
  restart-survival qualification is claimed.
- Guard the attended generation successor in the normal registration retry path:
  occupied conflicting/retired IDs refuse without overwrite; exact live duplicate
  transitions reuse readback, and absent targets use insert-only CAS. The existing
  RPC carries a versioned restrictive argument that old decoders refuse, with no
  permission or ordinary-upsert fallback.
- Apply explicit own-session ensure at both heartbeat and wait entry. Add private
  real-Cobra/scoped-handler fixtures for generation transition, registration and
  wait ordering, conflicts/races, real markers, terminal preservation and explicit
  environment binding consumption. No tests/builds, deployment, installed
  automation adoption or original restart-survival completion claimed.
- Align both ADR-055 index entries with the already-accepted licensing ADR. Remove the obsolete pre-merge blessing status without changing licensing policy, ratifying separate claims, or granting runtime or publication authority.
- Mark the resolved PR #465 licensing wait as historical in the companion
  ledger contract, matching accepted ADR-055 and the corrected ADR index.
  Preserve the disclosure boundary and evidence requirements for outward claims.
- NEXT corrective source, not a v0.24.124 release gate: preserve bulk thread-store
  API compatibility while adding an AST guard against fence-silent bulk upserts
  in router production code, with deliberate regression fixtures for both APIs.
- Centralize lifecycle timestamp encoding as UTC with nine fractional digits;
  add pure fixtures for offsets, exact width, subsecond ordering and record use.
  Lifecycle CAS behavior, pruning, storage schema and service controls are unchanged.
- Honor explicitly zero Thoth compact retention limits without applying the
  implicit keep-20 journal policy. Omitted limits retain the legacy default;
  positive count limits retain their existing behavior. Explicit zero/zero uses the
  Go implementation because npm delegation cannot preserve that intent.
- Compare journal retention by local civil calendar dates, retaining the exact
  N-day cutoff. Fresh entries no longer expire across UTC midnight or a DST
  boundary because their date-only headers were interpreted as UTC instants.
- Route positive-age compact policies through the corrected Go writer even
  when an external npm writer is installed. Implicit-default and count-only
  delegation remain unchanged. These policies govern journal retention, not
  the separate memory.yaml session-decisions cap.
- Cover truncated OpenAI-compatible SSE through the real HTTP provider and engine
  connector: a model-bound partial delta followed by EOF must end in one error,
  never a completion or receipt. Expand non-finite streaming-request regressions
  to Temperature and TopP with NaN and both infinities, requiring request-validation
  refusal before HTTP transport. Fixtures use only owned loopback HTTP servers;
  production guards and model/service lifecycle remain unchanged.
- Require the existing canonical actor/thread and exact-service grant check before
  inspecting the root router relay's read-only lifecycle plan. Keep apply
  authorization in the existing service controller and preserve read-only behavior
  for the five ordinary maintenance profiles. Command-local backend/authorizer
  injection covers allowed, denied and canceled preflight without live launchd.
- Passive managed LaunchAgent recovery preserves this host's OS-disabled labels,
  whether loaded or unloaded. Missing, failed, or malformed disabled-state probes
  refuse recovery before enable/bootstrap. Enabled unloaded jobs retain recovery.
- Broker liveness observes the same disabled intent before model probing or
  start/restart. Existing quarantine precedence and confirmed, target-scoped
  disabled-service repair remain intact. No historical machine-specific preference
  or owner-reversal gate is imposed.
- Added injected fixtures for passive refusal, enabled recovery, confirmed repair,
  malformed native output, and broker refusal without model/service calls.
- Corrected the disabled-label diagnostic: intentional stops remain unchanged;
  deliberate restoration uses the existing confirmed Ma'at repair and verification.
- Native release builds use the installed Ma'at supervisor and CLI as one
  compatible bootstrap pair, not a future workspace supervisor that may require
  flags the installed CLI cannot parse. Missing supervision fails before either
  payload runs; registration, admission, renewal, bounded CPU/job settings and
  cleanup remain mandatory. A legacy installed pair can conservatively obtain a
  full build grant until upgraded; this is not proof of finite CPU/model sharing.
  No security, signing, foreign-job or ordinary lane admission rule is bypassed.
- Selectively port reviewed 3fc33193 declarations to the twelve existing named
  restricted consumers: add only the exact Ma’at decision journal, mutation lock
  and supervisor evidence directory beside the existing token-free relay. Keep
  current identity, grants and network restrictions unchanged. Cover every named
  declaration and exact home rebasing; broad/sibling filesystem declarations fail
  the source regression. No live worker mask or policy is changed. Parents remain
  custodian-provisioned; actual future-worker append/evidence and sibling-denial
  qualification remains separate from source tests.
- Extend existing selected-service maintenance only to the native GUI-owner
  `ai.sirsi.horus.agent-router`, with exact SSA/SHA grants and unchanged canonical
  actor/thread/runtime authorization. Default planning remains non-mutating.
- Recognize the installed legacy login-shell form as data and bind its payload,
  launcher, instance and original plist to the signed protected CLI and converted
  configuration. Existing `--apply --drained` plus complete identity pins authorize
  this exact transition, not a general plist editor or another permission gate.
- Preserve unrelated configuration and private create-only original backups;
  retain staging descriptors, identity-checked atomic publication, bounded
  independent recovery and explicit substitution/retirement/cleanup debt.
- Refuse unknown intent, quarantine, disabled jobs, children and instance drift.
  The five original profiles and root-relay behavior retain their existing paths.
- Add per-instance native-double and tempfile source fixtures. Main owns test
  execution/review; no fixture or source claim qualifies installed registration,
  application drain, supervisor success or the actual SSA/SHA rollout.
- Describe Fleet as worker lanes, task progress, and supervision states rather
  than connected-machine inventory. The shared workspace detail corrects the
  heading and sidebar accessibility copy without changing navigation, styling,
  the canonical producer, or state mappings. Add enum-API metadata and search
  regression coverage; no additional installed-state qualification is claimed.
- Retain the original native-fleet-state-210624 uppercase decoded/rendering
  regression against the real Fleet row. Extract the existing row unchanged
  so fixture rendering does not mount Fleet's live CLI task. Cover all six
  canonical states plus unknown as synthetic data only; no appearance,
  producer, state-mapping, or installed all-state qualification change.
- Carry the native launcher's finite CPU request into `sirsi maat reserve --cores`
  and the canonical reservation. A first-arriving bounded CPU-only build no
  longer owns the model slot merely because its complete request was granted.
- Preserve quiet/loaded, unknown-share, unbounded, oversized and memory-request
  conflict behavior. No existing reservation, foreign process or workload is
  stopped or rewritten. CPU environment masks remain cooperative, not kernel
  CPU-affinity enforcement.
- When a finite CPU ask and a model coexist, current-holder/conflict projections
  select the actual full model/measurement owner instead of hiding it behind
  the first CPU row. Both original reservations remain intact.
- Normal bind now scopes router clearance to the selected repository and current
  full head SHA. Later positive titles or incidental SHA mentions cannot clear
  rejection. Every exact rejection requires explicit resolution from the same
  canonical sender in one documented closed declaration in the existing body.
- Preserve all unresolved reviewers' findings, conservative historical holds,
  known unrelated-repository exclusion, the existing explicit owner override,
  request-changes behavior and the posted review's exact commit pin.
- Add pure guard fixtures and a normal-binder fixture using only isolated fake
  gh/sirsi/openssl commands and plaintext fake ID/key files. The optional selected
  script path exists only in the test runner for independent guard-omission proof.
  No database/router protocol, credential authority or production bypass added.

## 2026-10-24 — Model-router v1 R1/R2/R4 source correction

- Route the actual `sirsi ask` completion through the single model-router
  execution path, with one qualified-local fall-down for structured remote
  rate/recognized quota exhaustion, privacy-dominant lane overrides, and a
  private bounded decision record. `--route` explicitly opts into routing
  while Doctor findings remain visible; default heuristic-only alarm behavior
  is unchanged. See `MODEL_ROUTER_V1_RECIPE.md` and the traceability matrix.
- Source candidate only: Main qualification and a real harmless local routed
  answer remain pending. R5 readiness and unknown R3 capability dimensions are
  not asserted.
## 2026-10-24 — Native Mercury retained-sample freshness correction

- Keep the native Mercury view on the canonical dashboard reader and age each
  retained node and link observation from successful read completion using a
  monotonic clock. Expired or future samples and failed reads render unknown;
  no second sampler or network polling path is introduced.
- Dashboard v1 does not expose power telemetry. The native view labels it
  unknown, and the broader native telemetry obligation remains open. This
  source correction does not claim historical web/native scene parity.

## 2026-10-24 — v0.24.130 corrective release candidate

- Start from actual released129 source0fd84630/tree6cce, not an unpublished fork.
- Compose qualified selected-outbox guide2de, native Ra read-budget fixcc5 and
  legacy resolver lifecycle fixe184. Preserve all three component/traceability
  records and exact existing Go authority, repair confirmation and deadline.
- Keep unavailable data distinct from an empty fabric, age evidence without
  polling and never treat a sentinel as restored model weights.
- Individual-source tests and semantic negatives are retained; combined source
  qualification and normal signed publication/installed proof remain separate.
  Unrun Ma'at216a and later MCP work are not included or new release gates.

## 2026-10-24 — v0.24.129 corrective release candidate

- Build from the actual released v0.24.128 baseline, retaining all prior fixes.
- Integrate the reviewed bounded Trash workflow, relay observation and repair
  identity, observational Horus explanations, completion entry-point fixtures,
  ADR-055 status correction and final command-identity-preserving classifier.
- Combined qualification covers 305 Go normal/race/no-cgo test/subtest pass events and
  57 Swift tests; final classifier and stop-ownership suites pass 14 and 10 tests.
- Preserve the Python-free Mac package boundary: the optional Claude hook is a
  separately installed source component. Signed publication, installed services,
  per-host hook adoption and autonomous queue work require their own receipts.

## 2026-10-23 — v0.24.126 corrective candidate

- Scope the historical Horus signing alias to the selected owner deployment;
  keep the protected replacement's canonical signature requirement and lifecycle
  pins. Actual loaded conversion still requires the supported drain/readback.
- Recognize both exact observed root-relay spool spellings on M5 and Studio,
  without normalizing or accepting arbitrary paths; physical retained no-follow
  inspection and every other selected-service boundary remain mandatory.
- Preserve explicit zero Thoth retention and local civil-date cutoff semantics.
- Correct Fleet copy and retain decoded actual-row state regressions.
- Require exact current-head, same-sender, per-rejection bind clearance.
- Build from the actually published signed/notarized v0.24.125 source08e71201.
  Normal protected candidate/publication and installation remain distinct proofs;
  no parent tag rewrite or new feature is authorized by this corrective batch.

## 2026-10-23 — v0.24.124 release candidate

- Include canonical main PR1194 service-mail custody and preserve its `mail_to` field in the cloud registry projection; no service is staffed as an LLM lane or declared healthy by mailbox routing.
- Refuse FIFO proof input before a blocking open; preserve bounded single-document completion authority and resolved caller-alias compatibility, with isolated red/green watchdog evidence.
- Retain PR1060 host-pressure correction: bounded aggregate commands, shared known/unknown cache, cross-process and crash-safe lock controls; native sample and loaded-consumer evidence retain their actual host scope.
- Finite canonical delegation and opt-in native Ma’at mutual-TLS booking, signed expiring caches, durable nonce receipts and partition/restart catch-up. The canonical task/message router is not duplicated; installed identity/delegation onboarding remains a separate explicit setup operation.
- Bounded own-thread reads with legacy RPC compatibility and preserved foreign-lane refusal.
- Finite historical-notice operator confinement: memory-only derived sessions, child-only gcloud logging controls and terminal serving-generation check; no general foreign mailbox access or supervisor-repair claim.
- Make the transient registry-read observer fixture deterministic by isolating it on legacy storage and holding its owned root read-only while malformed bytes are written through the existing registry file descriptor. The fixture distinguishes a permission-denied heartbeat write from an observed JSON parse failure and restores the original snapshot before releasing the barrier.
- Run the terminal wake observer lifecycle assertion against an initialized, retained canonical SQLite store, with retryable terminal transitions and coverage that stale heartbeat snapshots cannot overwrite committed terminal state. Legacy JSON snapshots remain unfenced compatibility data; this fixture does not change their behavior.
- Add a read-only-by-default, explicitly granted single-service launchd lifecycle
  path with pinned runtime/artifact identity and honest restart readback. This
  avoids using a bulk fabric refresh for one Apollo or Mercury helper. No
  automatic elevation, global stop-guard relaxation or live service mutation.
- Preserve the confirmed native Pantheon lead during long builds; revoke the
  competing background answering grant without restricting other lanes' CPU.
- Bind cloud images to clean committed source and a minimal recipient policy;
  exclude Mac commands, credentials and live stores.
- Classify documentation-only changes from the complete path set. Mixed
  code/documentation PRs must not emit successful heavy-test exemption checks.
- Rebuild the native Pantheon workspace around the Apollo/Mercury visual language, searchable persistent navigation, and clear Apollo, Mercury, Ra and Ma’at responsibilities.
- Open Apollo telemetry through the actual native navigation owner, preserve a plan when revising it, and carry its selected resource context into Ma’at guidance.
- Refresh workspace observations without initiating a storage scan; distinguish unread health from observed state.
- Preserve independent workspace drill-downs without hidden polling, including focused restore, stack isolation and header-update regression tests reconciled from the headless worker's preserved navigation checkpoint.
- Resolve only owned temporary fixture roots to their canonical macOS path before journal/cache tests; keep production no-follow traversal unchanged. Add a real canonical-parent success control and a symlink-ancestor refusal fixture so rejection cannot pass merely because `/var` aliases `/private/var` on a developer Mac.
- Require Mercury's published live state, a successful read and a fresh sample before presenting current machine utilization. Age retained samples while the workspace is visible, including during an in-flight read, without adding network polling or changing the existing interface design.
- Label the published gpu_busy percentage as GPU utilization, not memory residency.
- Share a bounded, read-only Mercury dashboard consumer across the canonical CLI and MCP, retaining producer units, freshness and unknown values without adding a sampler, run control or service action. Preserve the current native hardware workspace and record the separate historical web/native parity obligations.
- Assess Mercury sample eligibility once after response completion across totals, headlines and scene directions; retain partial observations without presenting expired or future samples as live traffic. Bound response headers separately from the body.
- Compose the finite pod-authority candidate with the deployed canonical router protections, preserving both delegation and mailbox authority namespace guards. Retain the canonical terminal-observer CAS fixture and the independently corrected transient-read fixture together. Integrated release qualification and signed distribution remain required.
- Prepare a private dormant launch recipe for the package-installed Ma'at native authority, with explicit startup/login consent boundaries; preparing configuration does not activate or qualify the service.
- Add a separate finite, operator-approved service-notice reconciliation API and read-only-by-default CLI. Coordination acknowledgments preserve source/history and publish their audit atomically, without granting general foreign-inbox access or pretending a service is an agent consumer.
- Include the exact native-workspace contract copied by both app builders in the strict package policy. Compare the real source Stack Lab directory to that policy in tests, in both directions, so hand-built fixtures cannot conceal a missing or unexpected shipped recipe. The combined unsigned fixture includes24 entries, with no wildcard allowance.
- Own successful native admission before rank binding and fenced-plan encoding, and release it exactly once on early errors, cancellation, normal completion, or panic with an independent fifteen-second cleanup context. Preserve both work and release errors.
- Reject shorter or longer admission rank lists before indexing. Read measured metrics before release and publish them only after work and release both succeed; panic cleanup never publishes success metrics.
- Add callback-only lifecycle regressions without tokenizer, model, backend, network, or GPU execution. Runtime proof is performed separately by the release owner.
- Router send quota no longer blocks broadcasts:
- Use one native endpoint selector for admitted fabric transport and rendered SSH profiles: surveyed Thunderbolt links and the existing authenticated Studio forwarding path precede classified LAN and Tailscale. Preserve runtime proxy constraints, logical host pins, destination admission and existing sessions; fail rather than reroute after identity/authentication rejection.

## 2026-10-22 — v0.24.123 release candidate

The completion snapshot fix is new in this candidate. Other entries below consolidate previously shipped source fragments; they are not new functionality first delivered by v0.24.123.

The release also repairs inherited pre-push Git environment contamination in test children. The parent hook, source worktrees and normal verification flags are preserved; a retained RED/GREEN fixture and protected CI guard cover the repair.

- Completion proof authority:
- Router completion-proof validation now binds evidence to the Git worktree that
  invoked the close while dispatch continues to use the canonical router
  service. CLI and router-MCP closes reject unknown callers and proofs from a
  different repository instead of borrowing Pantheon's contract.
- Ma'at ordinary launches default to shared CPU build work rather than an
  implicit loaded/full-share model request. A cooperative one-CPU default can
  be increased explicitly. Quiet measurements and loaded/model work remain
  explicit, and existing jobs are not stopped or relabeled.
- Raw CLI reservations default to build rather than quiet. This retains the
  existing client/server schema and lease/ownership checks.
- Explicit native quiet qualification:
- Stop-ownership guard ordering:
- Direct task delivery:
- Restore the accepted sleep transaction and add a canonical online sleep-only issuer, management-only finite delegation, exact authenticated participant binding, atomic Ma'at/consumption host fence, native identity/inventory/full-wake adapters, independent M1 observer and desktop-sleep CLI. Retain nonce and unknown-outcome history; explicit reconciliation never retries power. Remove the parallel signature prototype. Preserve schema25, current guards and existing transport/keys. Source qualification is separate from normal release and fresh native power qualification. Refs: ADR-119, docs/user-guides/governed-sleep.md.
- Completed task wake residue:
- fix(router):

## 2026-10-20 — v0.24.122 release candidate

- Release safety:
- Relay polling:
- Provider quota retry hold:
- Bind the native release build to its actual runner executor and a maintained
  canonical Ma'at CPU grant before compiling, signing or notarizing. Keep Go
  and Swift at the declared single-core cooperative build mask; retain failed
  admission and cleanup receipts instead of treating the legacy rail-lock hook
  as a grant. Default Swift job arguments are valid under macOS Bash 3.2 with
  nounset, without an empty-array expansion. Refs: scripts/maat/README.md.
- Current lane failures:
- `sirsi gemma tool-turn` provides an opt-in Apollo 2.1 structured-tool path
  for an explicitly reviewed local profile. It accepts only named registered
  observe tools, rejects model arguments and additional calls, and returns one
  factual tool-result follow-up answer without creating a shell executor or a
  resident model worker.
- The existing fenced Gemma router worker can opt into the same read-only,
  single-tool contract with `--apollo-tool-turn`, preserving its claim and
  reply-readback completion fence.

## 2026-10-20 — bounded Apollo worker source successor

- Fence a bounded Apollo tool turn to one explicit router item rather than the
  oldest eligible inbox item.
- Require and read back the lead-owned Gemma worker answer-role declaration
  before the bounded worker may claim or complete that item; ordinary Gemma
  drafting remains unprivileged.
- Extend the router service/client contract additively with `ClaimItem` while
  preserving existing `ClaimNext` clients. Remote rollout and a fresh actual
  qualification remain required.
- Stack Lab recipe: `stacklab.recipe.apollo-2.1-bounded-tool-turn`; diagram:
  `APOLLO-P01-exact-item-worker`.
## 2026-10-19 — v0.24.121 release candidate

- Allow independent IDE sessions to use `sirsi mcp` concurrently instead of
  exiting behind a machine-wide singleton. Keep legacy `sirsi seshat mcp` on
  the same clean JSON-RPC transport and preserve shared-store locking.

- Verify M5 fabric transport against its existing `sirsi-m5` Ed25519 pin in
  the dedicated known-hosts file. Preserve strict checking, public-key-only
  authentication and runtime-required proxy routing; do not create or copy keys.

- Preserve explicitly configured, token-scoped logical cloud executor identity
  in client sessions and thread registration, heartbeat, save, and close paths.
  Reject malformed names or conflicting physical-machine identity before HTTP;
  keep server host-token and lane-scope authorization unchanged. Native Mac
  host behavior and resident-worker protection are unchanged.

- Include the CLI's routerstore import so the registration command compiles;
  package-only router tests do not qualify the command entry point.

- Preserve complete release notes and continuation lines in the Stack Lab
  changelog instead of cutting ordinary entries off at ninety characters.

## 2026-10-19 — v0.24.120 release candidate

- Distinguish bounded executor cleanup from published resident-observer protection.
- Persist canonical installed executable paths in wake service definitions.

## 2026-10-19 — v0.24.119 release candidate

- Retain the already shipped v0.24.118 semantic thread-save correction.
- Preserve Ra's own-lane session identity fix through true merge history.
- Isolate private civic coordination from independent project records and policy.
- Adopt atomic executable replacements at consumer boundaries without signals.
- Use the kernel's loaded image identity, including pre-capture upgrade races.
- Verify the persisted native observer generation before new dispatch.
- Hold new dispatch on heartbeat failures and preserve terminal evidence.
- Restore Ra's existing answer grant; preserve Mercury's busy attended owner.
- Retain scoped SOCKS by default and permit only explicit authorized direct
  transport, with strict pins, literal argv and both native supervisors.
- These are candidate notes, not signed-publication or fleet-queue receipts.

## 2026-10-19 — v0.24.118 registration-control release candidate

- Integrate Ra #1156's single save-time decoded-schema comparison and retain
  SSA's real-store regression; remove the duplicate load-time normalization.
  Compare thread payloads in one decoded schema, leaving
  unrelated service rows byte-exact while retaining all actual lifecycle and
  host fences. Qualification and signed deployment are required separately.

## 2026-10-19 — v0.24.117 release candidate

- A wake loop whose lane has not granted its worker the answering role (registry `worker_a
- The router service is built locally and deployed staged: `scripts/router-service/stage.s
- The router service gzips responses for clients that ask (every Go client and relay does,
- Isolate native executor CLI control calls from inherited IDE provider-session identifier
- Work board no longer pulls ~19 MB of item bodies every refresh: new `ListSinceHeaders` r
- A process running a binary older than `answer_role` can no longer erase a worker's answe
- Ma’at loaded/model admission no longer depends on whether a bounded,
  CPU-only build fl
- Ma’at distinguishes configured execution budgets from renewable admission
  deadlines an
- Destination-local Ma’at executors always obtain their own canonical grant,
  including l
- Resolve a partially committed registration after an unrelated terminal-prune
  lifecycle

## 2026-10-18 — v0.24.116 release candidate

- Headless workers are subordinate to lead lanes (owner 2026-10-18): the router service re
- Native Codex workers use a proxy-enforced exact enrolled-host allowlist instead of silen
- Native Ma’at supervision retains only already-proven lease time during transient heartbe
- Bound healthy reservation inventory reads/renewal to a30-second cadence shortened by rem

## 2026-10-18 — v0.24.115 release candidate

- Canonical transactional reservation decisions, heartbeat/release and expiry.
- Correct actual runtime classification and destination-local executor binding.
- Preserve the owner's attended-only Mercury consumer policy.
- Refuse known-incompatible and non-newer unified app/CLI update installers.
- Read supervisor ancestry/start identity through Darwin kernel APIs, not ps.

## 2026-10-18 — v0.24.114 release candidate

- Release DMG/PKG build no longer dies when no private Apollo profile is supplied: macOS b

## 2026-10-18 — v0.24.113 release candidate

- Release workflow builds with the read-only private SDK credentials, like CI (#1109 wrapp

## 2026-10-18 — v0.24.112 release candidate

- Trusted Pantheon CI builds can read the two private Apollo SDK repositories using separa
- Document two Linux-only static-analysis false positives at Darwin capability fallback br
- `sirsi maat conflict-check` classifies a checker failure (e.g. the router store/ledger u
- Apollo native packaging (rebased from #1106/#1108/#1109): package the direct Apollo nati
- Preserve alias-owned task history in the fleet dashboard instead of silently dropping re
- Normalize both public executable modes before application signing so a restrictive build
- Use the measured Studio-to-M5 placement for the local fleet's31B Q8 profile.
  Moving th
- Apollo's installed native profile can admit one local whole-model rank through
  the sam
- Local profiles refuse coordinator, transport-edge, or raw-rank residue. The
  native SDK

## 2026-10-16 — v0.24.111 release candidate

- The spool relay keeps up to 8 forwards per lane in flight continuously: a request arrivi

## 2026-10-16 — v0.24.110 release candidate

- The spool relay forwards up to 8 requests at once within one lane instead of strictly on

## 2026-10-16 — v0.24.109 release candidate

- macOS Tailscale backend check runs the CLI with the vendor's explicit selector (`/usr/bi

## 2026-10-16 — v0.24.108 release candidate

- The wake-loop progress gate counts a consumer run as progress when it made a durable rou

## 2026-10-16 — v0.24.105 release candidate

- Add the machine registry (owner 2026-10-16: machines register with Ra like threads): `.a
- Correct the claude-apollo-m5-rail consumer launch prompt: owner 2026-10-16 made M5Rail t
- Fix a golangci-lint errcheck on `thread watch`'s watcher-error receive that failed Lint 
- Declared attended lanes (owner 2026-10-16: secondary consumers never override the attend
- Lane state reports a declared attended lane's `attended` hold ahead of transient measure
- Repair the two CompassPoint attended-only lane declarations with guarded own-queue consu
## 2026-10-15 — v0.24.105 release candidate

- Preserve alias-owned task history and complete CLI/web fleet totals. Keep
  equal task IDs under different original owners distinct. Normalize public
  executable permissions before signing, independently of the builder umask.

## 2026-10-15 — v0.24.104 release candidate

- feat(router):
- feat(router):
- Router sessions with a registered thread now read, publish and invalidate only their own
- fix(guard):
- fix(signing):
- fix(router):
- fix(router):
- fix(router):
- Native Codex sessions now key router registration and Ma'at Phase-1 attribution on `CODE
- fix(router):
- Add `sirsi gemma shared` for registered M1/M5 lanes through the existing canonical route
- Router relay clients now distinguish denied or failed slot creation from actual request 
- Stale slot recovery now returns removal errors and performs only one bounded reacquisiti
- Added a restricted Codex relay qualification recipe using a named permission profile, th
- feat(router):
- fix(router):
- fix(router):
- fix(router):
- fix(router):
- fix(router):
- fix(router):
- fix(router):

## 2026-10-12 — v0.24.101 release candidate

- docs(router):
- docs(router):
- fix(router):

## 2026-10-11 — v0.24.100 release candidate

- Router queue drill-down:
- Replace the disconnected duplicate `/router` mock with the shared embedded Horus operato
- Preserve queued recipients missing from the lane projection instead of hiding their work
- Retired direct-file board entry points open the running loopback console instead of disp
- Return listener bind failure before claiming the dashboard is running. Source/build prov
- Add shared-page, explicit CORS and occupied-port startup regressions. Documentation dist
- fix(maat):
- fix(router):
- docs(portfolio-standard):

## 2026-10-09 — v0.24.99 release candidate

- Revises ADR-072 (universal thread naming) C2/C4/C5 and the phase order per
  SSA round-1
- Closes codex-pantheon's successor CHANGES_REQUESTED on PR #1042 (head
  `0b1184c8`): `Bo

## 2026-10-09 — v0.24.98 release candidate

- `relieve --memory` no longer raises an admin-password dialog when run unattended.

## 2026-10-08 — v0.24.97 release candidate

- Wake loops share one CPU-headroom probe per host.
- Refuses implicit production use of `~/.sirsi/router.db`; service resolution is
  fail-cl
- Makes Ma'at's test ledger binding explicit so tests cannot inherit the live
  router aut
- Publishes the complete Ra router architecture, release contract, traceability
  matrix, 
- Adds a hermetic one-authority negative control and preserves the existing
  routerstore,
- Classification: platform-foundation/pilot. Fresh cloud readback, third-machine
  rehears
- `knownfail.ciRunsExactPath` now parses the CI workflow as real YAML and
  requires the g
- `docs/sprints/SPRINT-ADR065-ROUTER-INFORMER-PHASE1.md` — the Rule-17 sprint
  plan SSA's
- `.agents/completion.contract.json` — `canon_documents[4].path` (portfolio
  manifesto) c
- `docs/sprints/SPRINT-ADR065-ROUTER-INFORMER-PHASE1.md` — third-round
  correction per SS
- `docs/sprints/SPRINT-ADR065-ROUTER-INFORMER-PHASE1.md` — second-round
  correction per S
- `.agents/completion.contract.json` — added (new file); sirsi-pantheon had
  no completio
- Router: refuse the retired implicit local ledger
- `claude-pantheon` shares the reserved consumer slot.

## 2026-10-06 — v0.24.96 release candidate

- `sirsi router task-lease-audit [task-id]` — a read-only audit of task-lease
  ownership 
- The router client can enforce the published TLS key pin (opt-in).
- The TLS pin now binds the per-host relay, the process that holds the host token.
- Ma'at consults the known-failure catalog on every failing gate step, in the pre-push hook, in CI and in the release train.
- Sending to a lane now validates against the pinned registry.
- `claude-m5-compasspoint` is a declared router lane.
- CI + pre-push gate refuse a non-release/* branch that edits `CHANGELOG.md`
  directly; t

## 2026-10-06 — v0.24.95 release candidate

- `sirsi router snapshot`: the router snapshot as JSON, from the same producer as the Horus dashboard.
- The release train clears the abandoned branch a stopped run leaves behind, and refuses to touch real history.
- The Ma'at pre-push gate queues behind another gate on the same Mac, and shows the linter's real error.
- The Horus dashboard is redesigned
- `TestSenderFloodRejected` no longer fails at the top of the hour.
- `/api/router` sends an empty list, not `null`, for a release section with no entries.

## 2026-10-06 — v0.24.94 release candidate

- Reviewer lanes get a reserved consumer slot.
- The release train treats the M5 as best-effort and reports it honestly.
- The changelog now says what is unreleased, and the release script cuts all of it.
- `/api/router` carries what a richer dashboard needs, additively.

## 2026-10-05 — v0.24.93 release candidate

- Router: add the task retry-ceiling operator verb the breaker verbs already established the shape for
- Development candidate: bounded mobile desktop recovery transplanted onto current release
- feat(routerstore): migration gate — a build with uncommitted changes may not
  apply a s
- feat(menubar): decode node-status's `outbox[]` (ADR-069, PR #931) into
  `RBOutbox` and 
- test(menubar): `OutboxReachabilityTests` — the new `macapp` test target
  proving the de
- feat(board): `sirsi board-serve` — the Go router board, replacing the
  out-of-repo Pyth
- fix(menubar): reads `board-serve --once --shape fleet` — a PROJECTION of the
  board's o
- chore: retire the 9119 Horus dashboard (duplicated the menubar) and the
  token-burning 
- Add `sirsi maat submit --kind tag|release|release-edit|merge --repo OWNER/REPO --ref REF
- Router: `setThreadConsumerCapable` no longer silently drops its write — two independent gaps closed, not one
- fix(board,menubar): rename the "touched" column to "last ledger update". It
  measures t
- fix(supervision): `supervision.Escalates()` had no caller — lanes no wake could
  reach 
- fix(dashboard): `fleet.go` hardcoded `Routable: true`, making `UNROUTABLE`
  unreachable
- fix(routerstore): recognize schema v8–v14, already deployed to the live store
  by an ou
- Hooks: the SessionStart inbox counter now warns loudly on a schema drift instead of silently reporting a healthy empty inbox
- fix(router): gemma was unreachable from the router in two independent ways —
  the worke
- fix(router): the wake loop now logs a bounded tail of a failed consumer's
  output. `dis
- fix(routerstore): read-compatibility with a store newer than the binary. The
  write gua
- fix(dashboard): 8734 is now served by the SAME process and handler as 9119.
  It was a s
- fix(board): emit `ledger` alongside `board` in the router-board payload.
  index.html re
- Made CTR thread registration, heartbeat/current-item, close, suspend, and resume SQLite-
- Router: restore the ledger header items/tasks split that PR #668 silently reverted
- A lane can no longer disarm another lane's wake loop.
- Process diagrams for the router wing (SL-DIAGRAM-001).
- Router readiness audit (G1 to G12) and the docs it was missing.
- Exactly-once claim test over 1,000 contended rounds
- Per-deploy audit receipt.
- The release train assembles `changelog.d/` before it cuts a version.
- `cmd/sirsi/threadcmd.go` `thread register` derived the router filesystem root directly f
- Fixed: `SpoolOutboxHealth` used `filepath.Glob`, which silently swallows directory-read 
- `router.NodeStatus` (`sirsi router node-status --json`, GET /api/node-status) gains `out
- Forward correction to the previous append-error propagation fix: PR #929's `appendCedeDe
- Document Pantheon's Ma'at failure-memory contract and eight-domain operational preflight
- liveness-watch re-alarmed on a menubar the owner had just quarantined, and a live agent auto-relaunched it
- fix(router): stray-reap salvage is inscribed only after the save persists

## 2026-10-02 — v0.24.66 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-02 — v0.24.67 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-05 — v0.24.68 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-05 — v0.24.69 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-05 — v0.24.90 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-05 — v0.24.91 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-05 — v0.24.92 release candidate

- Records the lease/session-identity fixes (per-thread session cache, dispatch-contract agent id), the ps-free thread anchor, the pre-push window gate, the bind router-rejection check, the gemma status default port, who-is-on live activity, the ADR-070 revision and the doctor name-conformance report from the exact tested mainline.

## 2026-10-01 — v0.24.65 release candidate

- Records the PR947/PR949/PR950 lineage from the exact tested mainline: lease
  ownership across session remint and threadless invocation, and a fail-closed
  PostgreSQL CI leg.

## 2026-10-01 — v0.24.64 release candidate

- Records the PR944 router-completion release lineage from the exact tested
  mainline, including token-fenced completion, authenticated dual-backend
  coverage, truthful lane-state observability, and reversible router closure.
- The tag and published artifacts become the canonical starting point for the
  next Pantheon build; signing, notarization, cask, and installed-host receipts
  are recorded only after their corresponding release jobs complete.

## 2026-09-28 — v0.24.23 release candidate

- Records the exact tested mainline Stack Lab doctor roster-provenance change
  from PR #843 as the next commercial patch release candidate.
- Release scope remains CLI/Go and canon provenance; macOS signing,
  notarization, Homebrew cask publication, and installed-host qualification
  remain release-workflow evidence rather than source-only claims.

## 2026-09-27

- Added the complete Stack Lab nine-record canon bundle.
- Separated source/static claims from build, package, credential, signing, notarization, remote, cask, and installed-host proof.

## 2026-09-28

- Added the independently cataloged development-versus-commercial release artifact recipe. Commercial artifact names now require the Developer ID/notary/stapling route; ad-hoc package work is explicitly `-dev` only.

## Finite installed141 correction — source in preparation

- Bind actual public141 signed pair/cask, exact source tests, selected loaded
  adoption and human reading copies separately from remaining certification.
- Preserve the actual91/100 A17 FAIL and its findings; retain independently
  reviewed historical canon crosswalk and meaningful coverage work.
- Retain per-window/journey Apollo selection through reconstruction/Back with
  fresh-capacity validation; a revision cannot overwrite its origin on cancel.
- Remove auth/model commands from passive Fabric, reuse the same bound default
  board in the web app and preserve selected task/cursor and freshness semantics.
- Add RPA's exact owning repository and declared peer; the changed Ra wing
  requires normal owning merge and registry repin. No runtime grants change.

Source/causal proofs and installed/lifecycle outcomes remain distinct. This is
not a new release announcement or a retrospective rewrite of public141.

### Native readability and command menus — same corrective cohort

- Replaces the Quit-only menu with native Pantheon, File, Edit, View, Window and
  Help menus, standard editing responder actions, and existing workspace routes.
- Raises body text to 15 pt, secondary copy to 14 pt, and supporting text to a
  12 pt floor before scaling; adds persisted 100–150% text sizing independent
  of window width and preserves workspace/navigation state.
- Compilation, menu validation, state continuity and installed visual/keyboard
  verification are distinct acceptance evidence. This entry is source scope,
  not a claim that 0.24.141 already includes these changes.
