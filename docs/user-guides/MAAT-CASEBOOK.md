# Ma'at Casebook

Ma'at Casebook is Pantheon's local System One view for operational reasoning.
It turns the node's recorded Ma'at decisions into searchable, classified cases
with explicit actors, resources, and evidence links. It is a native Pantheon
feature; it does not depend on JEV or another external service.

The source of authority remains the append-only Ma'at decision journal. The
casebook is read-only: it never grants a reservation, changes a determination,
or starts work. That boundary lets operators inspect why work is queued,
refused, released, or still open without creating a parallel policy engine.

## Source lifecycle evidence

The Casebook includes an informational lifecycle control for an existing
structured canonical receipt. Preview with an exact receipt ID, repository,
and independently selected full head before recording an observation:

```sh
sirsi maat lifecycle --receipt-id ID --expect-repo REPO --expect-head FULLSHA --preview --json
```

Only an explicit confirmation with the previewed receipt digest retains the
observation. Owner adoption is a separate preview/confirm flow for an exact
review and originating evaluation. Router receipt custody and `From` are not
authenticated reviewer identity. Lifecycle observations do not qualify a
model or enable a gate; absent installed pins remain unqualified and the
deterministic host checks remain independent.

## Use it

```sh
sirsi maat casebook
sirsi maat casebook m5 --status open
sirsi maat casebook --kind allocation --json
```

For a casebook query that reaches the command handler, `--json` returns one
JSON error object and a nonzero exit if the query cannot be completed. The
error omits cursor contents and journal details. Errors while parsing command
flags use the general CLI error renderer.

The Horus dashboard's **Ma'at** view shows the same projection at
`/api/maat/casebook`. Cases include an evidence graph that links each recorded
decision to its requester, affected agent, resource, and evidence reference.

In the terminal console, open Activity and press `m` for Ma’at history, then
select a case and press Enter for details. A recorded disk-growth advisory
shows its observation interval, allocated estimates, scope and SHA-256 evidence.
Use the up and down arrows to scroll the detail; Enter closes it and returns to
the case table.
The advisory is an estimate, not permission to delete files; its hashes identify
the supplied snapshots but do not authenticate them. Unknown or malformed
advisory formats are labelled rather than interpreted.

## Review a managed service recovery

For a System One `launchd Disabled Override` case, choose **Preview exact
managed targets** before opening confirmation. The preview lists each eligible
managed label, its LaunchAgent plist digest, and whether the operation would
enable it only or enable and bootstrap it. Review those exact labels in the
confirmation sheet. Ma'at refuses to act if the preview binding, plist, or
eligible target set changed; the action does not accept caller-supplied labels
or launchctl commands. It rechecks the same diagnostic and records the outcome.
The same preview and confirmation flow is available from both native System
One finding entry paths.

The read-only CLI preview is also available directly:

```sh
sirsi maat repair launchd-disabled --json
```

Apply requires the `binding` from that preview:

```sh
sirsi maat repair launchd-disabled --preview-binding <binding> --confirm --json
```

The repair remains limited to eligible managed LaunchAgents and preserves the
existing quarantine rules. A loaded target is enabled without bootstrap; an
unloaded target is enabled and bootstrapped. A refusal requires a fresh preview
and review.

## Classification

The casebook derives a descriptive category from the recorded `kind` field:

- reservation and cede records become `allocation`;
- conflict records become `contention`;
- guard, window, and CI records become `governance`;
- all remaining records become `assessment`.

Failed, blocked, refused, and declined determinations are marked `urgent`.
Pending, queued, and counter determinations are marked `high`. The projection
does not alter the original determination; it makes its operational consequence
visible for a human or a local Pantheon client.

## Review a recurring-failure proposal

In Ma’at, open **Proposals** and choose **Review against current catalog** on a
local proposal. The review shows the proposal and the installed catalog; filter
the catalog to inspect potentially related entries. The catalog digest indicates
whether the proposal was recorded against the same catalog version. Similar
text or an identical ID does not establish that two failures have the same cause.
Reviewing does not promote a proposal or change a recognition rule.

For a structured read of the same installed catalog, run
`sirsi maat known-failures list --json`. If the catalog cannot be read, retry
the read; no review or promotion is recorded on failure.
