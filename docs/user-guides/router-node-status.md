# `sirsi router node-status` — Horus operator view

**One-line:** show what's actually alive on this workstation — agents, threads,
queue depth, dispatch failures, drift, auth — in one read-only command.

This is the operator surface for the Horus ops-dashboard (ADR-026). It is the
CLI mirror of `GET /api/node-status`; the menubar's compact row and the TUI's
ops pane render the same read-model.

## Usage

```sh
sirsi router node-status            # styled human render (default)
sirsi router node-status --json     # raw JSON (contract-identical to the HTTP endpoint)
```

The verb is **read-only**: it never registers a thread, writes the inbox, or
mutates registry state. Dead and mismatched local PIDs render stale and unarmed;
an explicit lifecycle path such as `router doctor --fix` performs any later
reconciliation. Safe to run from any context, including audit scripts.

## What you'll see

```text
𓂀  Horus Node Status   (schema 1.0.0)

  Repo:        /Users/.../sirsi-pantheon
  Router home: /Users/.../sirsi-pantheon/.agents/idea-router

  Agents:           19 registered
  Queue:            0 pending across 0 agents (41 completed topics)
  Live threads:     12 (stale: 4)
  Recent failures:  5 (newest first)
  Daemon:           ai.sirsi.idea-router — ok (/opt/homebrew/bin/sirsi)

  Live threads:
    • thr-abdb…  agent=claude-deck       surface=claude    pid=3981   os=alive    idle=3s
    • thr-9451…  agent=claude-pantheon   surface=claude    pid=96124  os=alive    idle=18s
    …
  Stale threads:
    • thr-78a6…  agent=claude-home  pid=6138   idle=429s
    …
  Pending by agent:
    claude-pantheon: 3
  Agent CLI health:
    claude: auth-unverified — authentication unverified: authentication not checked by metadata-only node status
    codex:  auth-unverified — authentication unverified: authentication not checked by metadata-only node status
```

## Reading the output

- **Live threads** — registered threads whose anchor PID is alive (OS-truth per
  ADR-022). A `os=defunct` or `os=gone` line means the reaper will collect it
  on the next pass.
- **Stale threads** — alive PID but no recent heartbeat — surface a watcher
  that armed but isn't ticking (an A27 violation).
- **Recent failures** — last 5 work-queue dispatch failures, newest first.
- **Daemon** — `ok` / `go-run` / `configured-binary-missing` (the ADR-023
  binary-drift class surfaces here automatically).
- **Agent CLI health** — the default status reports CLI presence and leaves
  authentication unverified. It does not run a model request or treat a version
  response as proof of authentication. An explicitly supplied diagnostic can
  report an authentication failure as `auth-unavailable`; unverified status
  alone is not counted as a login blocker.

## Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--json` | `false` | Output raw JSON. The shape is **contract-identical** to `GET /api/node-status` (same schema; the CLI pretty-prints with 2-space indent, the HTTP body uses compact encoding). Safe to pipe to `jq`. |
| `--probe-timeout-ms` | `5000` | Accepted for compatibility; metadata-only node status does not run an agent authentication probe, so the value has no effect. |

## JSON shape

The output carries `schema_version` (currently `"1.0.0"`). The shape is
additive — surfaces should decode tolerantly and ignore unknown fields. The
version bumps only on a breaking change (rename or type change); new fields
do not bump.

Top-level fields: `schema_version`, `router_home`, `repo_root`,
`registered_agents`, `agent_count`, `pending_by_agent`, `total_pending`,
`active_topics`, `completed_count`, `work_item_summary`, `daemon_installed`,
`daemon_loaded`, `daemon_label`, `configured_binary`, `binary_exists`,
`binary_is_go_run`, `last_claude_read`, `last_codex_read`, `agent_health`,
`wake_health`, `recent_failures`, `live_threads`, `stale_threads`,
`live_thread_count`.

## HTTP endpoint (same read-model, two transports)

```sh
curl -s http://127.0.0.1:7531/api/node-status                # full NodeStatus
curl -s 'http://127.0.0.1:7531/api/node-status?view=summary' # bounded OpsSummary (menubar)
```

The `summary` view returns a smaller `OpsSummary` shape with:
- `live_thread_count` / `stale_thread_count` / `queue_open_items` /
  `recent_failure_count` / `suspended_threads` — pure rollups.
- `has_drift_or_auth_issue` + `worst_icon` (🟢/🟡/🔴) for the menubar's lead
  row.
- `auth_unverified` when a present agent CLI has no authentication conclusion;
  this is informational and does not assert a login failure.
- `agents[]` — bounded to 12 rows (top-N by pending+live signal), with
  `more_agents` carrying the count of agents not shown.

The summary is a **pure reduction** of the same NodeStatus — every field is
derived; nothing is sourced independently. Counts reconcile exactly between
the full and summary views.

## Related

- **`sirsi router status`** — queue-only summary (older, narrower; this verb
  supersedes it for the operator view).
- **`sirsi thread list`** — read-only raw thread registry dump, including each
  thread's repository and workstream identity (debug-level; node-status
  is the curated view).
- **ADR-026** — the design (`docs/ADR-026-HORUS-OPS-DASHBOARD.md`).
- **R4 inventory** — what the read-model aggregates
  (`docs/HORUS_OPS_READMODEL_R4_INVENTORY.md`).

Thread listing does not retire or import registry records. It can therefore show
an active record whose process is no longer alive; stale indicators are not a
reconciliation. For an intentional local lifecycle sweep, use `sirsi thread sweep
--agent <agent-id>`; `--all` explicitly selects every agent on this host. The
command changes thread state and reports dead and superseded results separately;
`--json` also reports either sweep error and exits unsuccessfully on an error.
An empty canonical store is shown as empty, without importing a legacy file.
An explicit local SQLite store is opened without creating or migrating it;
normal remote authentication and transport behavior still applies. Older
installed versions may still sweep during `thread list`, including JSON and
agent-filtered calls. Upgrade and verify the executing binary before relying on
the new behavior. Other lifecycle commands and independently running consumers
can still reconcile threads; this change does not disable them.
