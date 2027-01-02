# Publishing one verified release pair

## Exact-push checks and runner capacity

The release-train qualifier requires the applicable CI, Docs Canon Check and
gitleaks push runs for the exact merge commit. Their existing path filters still
decide which runs are applicable. CI and Docs Canon use a separate concurrency
group for each push run; pull requests share a group per PR so newer runs can
supersede older ones. Gitleaks has no workflow concurrency group. This prevents
these groups from replacing an earlier push run; it does not guarantee a run
will start, finish, or pass.

Preserving runs permits overlapping pushes and does not impose a global bound on
their number. A code push can request six self-hosted `pantheon-ci` job slots:
four Go test shards, extras, and build; Swift and other jobs use hosted runners.
Runner slots constrain scheduling, not the impact on other work sharing a Mac.
The self-hosted jobs set `GOMAXPROCS=2` and `GOFLAGS=-p=2`, which constrain Go
parallelism but are not a total host resource limit. Overlapping jobs can also
run the existing shared Go-cache maintenance. Check actual capacity and host
workload when planning a release; a queued run is not a successful check.

The repository supplies an optional self-hosted runner quiet-window hook. Its
installation and configuration are per runner, not established by these
workflow files. When configured, it waits only within a bounded interval and
fails open on errors; its file mode does not take a build reservation. Neither
the hook's presence in source nor runner labels prove admission or isolation
for a particular run. Retain the actual exact-commit check results before release.

In the Pantheon app, **Release → Review readiness** opens Ma’at's release
preflight. Select the intended Git project to inspect its source contract.
The preflight entry remains available while Casebook history is loading or
unavailable; a history error is still shown separately. An inspection is not a
build, signature, notarization, or publication.

The normal Pantheon tag workflow checks that its checked-out event commit is
an ancestor of a freshly fetched `main`. The native, cask and npm jobs repeat
the check after checkout on each attempt, including failed-job reruns. The
manually dispatched TestFlight deployment runs the same check before
deployment; its separate unsigned build is unchanged. A failed native check
stops its ordinary signing and publishing steps before draft reservation;
`always()` receipt uploads can still run. The npm job is non-fatal to the
overall workflow, so inspect its result separately. Each check observes `main`
at fetch time; later branch or tag movement is not fenced.
Each workflow is loaded from its selected ref, so this check cannot enforce
policy on a ref whose workflow removes it, or on a separate publisher. Those
paths require their own trusted controls.

The source preflight returns a versioned `review_digest` binding its resolved
project root, observed file fingerprint, and verdict. To record the reviewed
result with the CLI, pass that exact value with `--confirm` and
`--expected-review-digest`; without an attempt ID, Ma’at re-evaluates and
refuses to open the journal if it differs. A legacy `--confirm` without that
option records a fresh evaluation instead. With `--attempt-id`, use a retained
UUID and the absolute resolved root returned by inspection; Ma’at first checks
the journal for that same attempt, then re-evaluates only if it is absent.
For the CLI's suggested command, create and retain a UUID before setting
`MAAT_RELEASE_ATTEMPT_ID` to that value. Keep the same ID after an uncertain
result and use it for reconciliation; a newly generated ID is a new attempt.
The returned screen count describes that journal observation; multiple matching
screens are ambiguous to consumers
that require unique evidence. The digest does not make a checkout an atomic
snapshot or prove that files remain unchanged after the observation.
Attempt recovery depends on retaining the account's Sirsi state and its intent
store, including their access controls. A moved, removed, or replaced intent
store requires separate reconciliation; it is not evidence that a previous
append did not happen.

If reconciliation reports that an attempt was prepared but not confirmed,
select **Recover prepared record** in the app, or use the same attempt ID and
digest with `--recover-prepared --confirm` in the CLI. Ma’at verifies the
retained record and journal binding before it can append the exact prepared
record. This does not make a new observation. Older v1 intents retain only a
hash and cannot use this automatic recovery without independently preserved
original record bytes. A damaged or partially appended journal requires
separate reconciliation.

For one journal repair that retained its transition evidence, the CLI can
reconcile an already recorded v2 attempt. Supply the same attempt ID and
review digest, the original observation filename, and independently retained
copies of the observation and manifest. `--confirm` attests that you reviewed
those copies and their independent custody; the command cannot establish their
provenance for you. For example, add these flags to the original preflight
command:

```text
--confirm --repair-observation-name <original-observation-filename>
--retained-repair-observation <retained-observation-file>
--retained-repair-manifest <retained-manifest-file>
```

Ma’at verifies the original attempt, backup, transition, current journal and
review screen before recording a separate create-only reconciliation observation.
It does not rerun the observation or append a duplicate decision. Retrying the
same action checks the evidence again; preserve the same copies and attempt ID.
The observation can exist even if the reconciliation call later fails; it is
not a completion receipt. The check establishes the attempt remains present,
not that later journal history was never truncated. The repair observation
alone also does not prove a repair call returned successfully. Missing,
damaged, conflicting or nonindependently retained evidence, older v1 intents,
and multiple successive repairs require separate reconciliation.
The journal and intent anchor must use their canonical paths, with no symlinked
ancestors; on macOS a `/var/...` spelling can require `/private/var/...`.
If interruption leaves both a staged file and its final hard link, the command
refuses the extra link. Preserve both names and the reviewed evidence; automatic
recovery for that particular interrupted state is not yet available.

Credential preflight also returns a `review_digest` for its public local
observation. Its CLI supports the same retained attempt ID and reviewed-digest
flags: a new attempt checks the observation again, while reconciliation reads
the original recorded result. A `replayed: true` receipt reports the earlier
observation and is not a fresh check of the current host. This does not validate
notarization or grant release authority. The app retains the credential attempt
before recording and
reconciles an uncertain result with that same ID and digest. A validated receipt
is retained in a separate create-only completion record; after it is safely
persisted, a later observation can be recorded, including after an app restart.
An unfinished attempt blocks a different observation. Preserve the intent,
completion record and store authority. Incomplete completion writes remain
visible and are retained; reconcile the same attempt to create a separate
completion record. Damaged or untrusted entries require manual reconciliation.
The local store permits at most 256 intent and completion entries, including
incomplete files, and reserves space before admitting a credential attempt.
It has no automatic archival or deletion; repeated interruptions can exhaust
it and prevent even same-attempt recovery. Preserve the existing evidence.

The release workflow publishes the existing signed/notarized DMG and PKG with
`scripts/publish-release-assets.py`. It does not build, sign or install them.
Supply the exact version, peeled source commit, artifact directory, signed app,
and a fresh create-only receipt path. The remote tag must already name the
reviewed source. Use the normal release workflow; do not run a second publisher
while another publication attempt is unresolved.

An existing matching draft is selected by its exact ID after complete bounded
discovery. If none exists, one authenticated API creation requests a private
draft with generated release notes. The returned HTTP201 ID/tag/draft fields
are validated and retained; every subsequent check uses that ID, not a new
walk through release-list pages.

Both remote artifacts must match the complete local signed bytes before the
draft becomes public. The published pair is downloaded and verified again.
The helper never clobbers or deletes an asset. An already-published retry is
read-only and refuses incomplete or different bytes.

## When creation or readback fails

Keep the exclusive receipt and the original signed files. `creation_attempted`
with `creation_outcome: unknown` is not proof of absence or permission for a
second create. A retained `release_id` identifies the selected record even if
its later GET fails. Reconcile the actual private release by exact ID and
observed state through the owning release operator before another action. Do
not delete, recreate, upload over an asset or re-sign to make a failed receipt
look successful. A failed public readback may follow successful publication;
`published: null` preserves that uncertainty.

## Maintainer verification

`python3 -B -m unittest discover -s scripts -p test_release_publication.py -v`
runs an in-process fake transport. Its guard forbids real subprocess, Apple
tool and network execution. Fixtures check moving post-create page boundaries,
creation response status/shape, selected-ID continuity, unknown outcomes,
signatures, byte readbacks, ordering and temporary download cleanup. These
fixtures do not claim a real GitHub release has succeeded; the exact next
release must supply that observed proof. Normal CI also runs this suite as part
of the required Test job.

The source plan and original135 failure are recorded in
`docs/stacklab/pantheon-pt/canon/PUBLISHER_CREATED_ID_CORRECTION_20261024.md`.
Classification remains platform foundation; no whole-product GA claim.

## Read-only checks before publication

Run `python3 -B scripts/maat/release_controls.py /path/to/private.json`
from a trusted publisher checkout, after signing and before promotion.
Run each control separately with `--control records`, `--control checkin`
or `--control leftovers`. For `--control records`, supply the
lane name, registry checkout, signed file and both release identities.
Only checkin and leftovers need the lane checkout. During comparison,
capture stdout and the status in the ordinary release log and leave the manual decision with the reviewer.
A report of 0 means clear or an explicitly reported repair, 1 means review
required and 2 means the configuration or local registration was unreadable.
Treat any other exit as incomplete. Keep the existing ancestry and signing
checks on each attempt. The report itself cannot publish, clean up or stop jobs.

The check compares each tracking commit with the advertised branch via
`git ls-remote`. An unreachable or different tip leaves the check incomplete.
The operator updates the remote-tracking refs beforehand and supplies the
actual previous published release from release history, its previously verified
asset digest, and the candidate identity from the build. Keep the inputs local
and outside the candidate's control. For example, the following template uses
placeholder identities and an empty census. Replace all sample values.

```json
{
  "lane": "sample",
  "main_ref": "refs/remotes/origin/integration",
  "product": "example",
  "registry": "/path/to/registry",
  "wing": "wings/example.json",
  "artifact": "/path/to/signed/bundle.pkg",
  "current": {
    "tag": "v1.1", "commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "asset": "bundle.pkg", "receipt": "docs/releases/1.1.md"
  },
  "previous": {
    "tag": "v1.0", "commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
    "asset": "bundle.pkg", "receipt": "docs/releases/1.0.md",
    "sha256": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  },
  "inventory": {
    "observed_at": "2026-12-27T00:00:00Z",
    "worktrees": [], "branches": [], "jobs": [], "directories": []
  }
}
```

1. Both release records must be linked by the wing's
   `provenance.receipt_links` at the registry's `origin/main`. Each record
   needs a release tag link or bare HTTPS URL on a `- Release URL:` line,
   the exact source or commit in backticks (including `- Merge commit:`),
   and one SHA-256 for the named file in the last table column or the
   package bullet.
   The check reads the candidate bytes. Verify signing separately.
2. The local registry at `~/.sirsi/registry/agents.json` supplies the lane's
   checkout via `agents[lane].cwd`. A missing entry is unverified. Set
   `main_ref` for a different integration branch (default
   `refs/remotes/origin/main`). A dated decision in the Session Decisions
   section of committed `.thoth/memory.yaml` must name the previous tag and
   explain the outcome. Its introducing commit must descend from the release.
3. Supply a complete inventory from the preceding hour, including empty lists.
   Use absolute paths for worktrees and development directories, local branch
   names and job labels. Each row has `name`, `owner` and `since` (first
   observation of the unresolved condition, ISO 8601 with offset). Include
   `has_pr` for branches and `failing` for repeatedly failing jobs, both
   booleans. Inventory comes from the operator's host and PR readbacks.
   Local Git checks dirty and unpushed work and unmerged branches. A nonempty
   result.json or summary.json marks a completed directory. Unknown ownership
   is advisory. An unlisted local branch appears as unknown owner and does
   not block, so the operator must assign it before accepting the verdict.
   Missing evidence needs review. After seven days finish the
   work or supply `decision` of `dropped` with `reason`, or `kept` with
   `reason` and a future `until`. The report never applies dispositions.

For an urgent repair set `approval` to the router decision ID. The check
reads the open decision from the router, verifies the coordinator and exact
recipient, and expects title `URGENT-REPAIR <product> <tag>`. Supply one
line each for `Reason:`, `Open points:` and `End time:` with an explicit
timezone. The deadline is at most 24 hours after opening. Retain the findings
in the release receipt for follow-up even when approved.
