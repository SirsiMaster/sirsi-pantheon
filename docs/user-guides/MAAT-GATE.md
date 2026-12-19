# `sirsi maat gate`

The Ma'at repository gate runs repository traceability, exemption-growth,
secrets, and optional A–H source-pattern checks. The A–H checks are historical
heuristics, not an adopted canon or a proof of security. Current Pantheon
`origin/main` leaves ADR-076 unallocated; this command does not restore that
proposal or change any repository's hook configuration. It does not install or
arm a pre-push hook; hook integration must be configured and reviewed separately.

## Commands

```sh
sirsi maat gate --pre-push < /dev/stdin
sirsi maat gate --pre-push --new-branch-base <trusted-base-commit> < /dev/stdin
sirsi maat gate --base <base-commit> --head <head-commit>
sirsi maat gate --all --lint-only
sirsi maat gate --base <base-commit> --head <head-commit> --lint-only
sirsi maat gate --report
```

`--pre-push` consumes Git's pushed-ref records from stdin and checks every branch update
with content. Empty/whitespace-only input is refused. A new branch requires an explicit
`--new-branch-base`; the destination's default branch cannot be inferred safely from
local `origin/*` refs. Tags and deletions contain no branch content. Range checks inspect
blobs at the requested head commit, not uncommitted working-tree edits. Gitleaks uses
the committed base policy/ignore files and refuses a range that changes them; it never
discovers mutable working-tree suppressions. Any skipped verifier (no traceability
script, no exemptions file, gitleaks not installed) makes a `--pre-push` or
`--base`/`--head` run incomplete and therefore nonzero. Supplying only one of `--base`
and `--head` is an error; it never silently becomes a survey. A bare
`sirsi maat gate` with no range, `--pre-push`, `--lint-only` or `--report` is refused:
it could enforce nothing, and exit 0 would read as a pass.

`--lint-only` is retained as an explicit FinalWishes compatibility mode. It runs
only the source-pattern linter, not traceability, exemption-growth or secrets
checks, and must not be treated as a full gate pass. It requires either
`--all` or both `--base` and `--head`; a bare `--lint-only` is refused rather
than falling back to a working-tree survey. The inspected current
FinalWishes pre-push hook calls default range mode; this flag is available for
callers that explicitly require lint-only behavior. `--all` makes that lint
inspect the whole tree; otherwise it checks changed files in the exact range.
Git subprocesses suppress system and global Git configuration, while continuing
to honor the target repository's local Git configuration.

`--report` prints an optional heuristic review worksheet. It is read-only and
does not inspect the repository, run checks, or configure hooks. Each finding
names its heuristic letter. A reviewed exception may be noted with
`trust-boundary: <reason>` on the flagged line or its preceding line; doing so
suppresses the matching heuristic finding but does not establish policy
approval. With `--json`, report output has `scope` and `report` only; it does not
carry gate `ok` or `complete` fields.

## Interpreting results

Each verifier reports `pass`, `fail`, or `skip`. A skip means the check was not
performed, not that it passed. The JSON form keeps the same nonzero process exit
status on a failed result. See the
[`trustboundary` package notes](../../internal/maat/trustboundary/README.md)
for check scope and known limitations. CI and the repository's adopted policy
remain authoritative.

This command has no hook-install mode. `--pre-push` only consumes ref records
when an already-configured caller explicitly invokes it.

# `sirsi maat build-rules` (warn only)

Checks the three build rules — reuse first, a different agent reviews, one build
folder per line of work — and **warns; it never blocks**. Works in any git repo.

```sh
sirsi maat build-rules                          # upstream..HEAD, plus sibling folders of the repo
sirsi maat build-rules --range A..B --no-folders
sirsi maat build-rules --dir ~/Development      # folders to scan (repeatable; protected folders are skipped)
sirsi maat build-rules --summary --since 168h   # counts per rule and repo: what would have been blocked
```

Commit trailers it looks for: `Reuses:` or `Evaluated-not-reused:` (when new source or
script files are added), `Builder-Model:`, and `Reviewed-by:` (which must not name the
writer: `Builder-Agent:`, `Builder-Model:` or the commit author; `Co-Authored-By:` is
ignored). Docs, `changelog.d/`, `VERSION`, generated files, test data/tests and
release-prep commits are exempt. The folder check only reports checkouts of one
repository on the same branch or commit, with count and bytes; it deletes and moves
nothing, and is bounded in time. Each result is one JSON line in
`~/.sirsi/evidence/build-rules/build-rules.jsonl` (local only, bounded to 1 MiB; file
names and counts, no contents). This repo's pre-push hook runs it as a warning:
an error, a missing binary or a slow run prints one line and the push goes on.
`MAAT_BUILD_RULES=off` skips it.

Review happens after the push, so the reviewer trailer is judged on the **merged**
commits (a squash merge keeps the PR's commit text). The hook passes `--pushing`:
a missing `Reviewed-by:` is then `pending` (no warning, never would-block), while a
reviewer who is the writer still warns. Without `--pushing` (commits already on main)
a missing reviewer warns. `--summary` headlines **distinct** findings (per rule, repo
and key: the range tip, the new-file set, or the duplicate-folder group without its
size), so re-pushing a branch counts once; the raw lines in the evidence file are kept.

## Daily sweep (every repo, no hook needed)

```sh
sirsi maat build-rules --sweep                        # every repo directly under ~/Development
sirsi maat build-rules --sweep --dir D --evidence F   # another folder / a throwaway evidence file
```

The same pass runs daily as Horus supervisor duty `build-rules`. For each repository (a
worktree or clone of one repository counts once) it reads the refs already present
(`origin/HEAD`, else `origin/main`, else `origin/master`; it never fetches or checks
out) and judges each commit that is new since the last sweep **on its own**, as merged
commits (a missing `Reviewed-by:` warns). Only commits with a committer date of
**2026-12-20 or later** are judged (owner decision 2026-12-19: history from before the
rules is never held against anyone, however far behind a clone is); the date is checked
per commit, so an old-dated commit cannot hide newer ones. The last-seen commit per repo
is kept in `sweep-state.json` beside the evidence file, keyed by a hash of the repo (an
origin URL may carry a credential and is never written). It is saved after each judged
commit, so a sweep cut short by its time bound continues where it stopped. First sight
of a repo records the tip and judges nothing older; if the last-seen commit is no longer
an ancestor, the sweep resets to the tip and prints one line. At most the newest 200 new
commits per repo are judged per sweep; the summary line says how many were skipped
(before the start date, or over the cap). The one-build-folder rule runs once per sweep
for the dev folder. Bounded to 30 s overall and 5 s per repo, at low priority; a repo
that cannot be read costs one line. It writes only the local evidence and state files
and sends nothing.
