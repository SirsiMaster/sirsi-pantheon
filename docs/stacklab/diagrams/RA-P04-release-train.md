# RA-P04 — Release train

Owner: Ra. Source: `scripts/release-train.sh`, `scripts/release-train-qualify.py`, `scripts/release-prep-changelog.py`. The source change below is a candidate; the historical v0.24.69 run does not establish its deployment.

## Logical view
```mermaid
flowchart TD
  A[release-train.sh version, optional deploy-service] --> B{Tag already exists?}
  B -- yes --> STOP1([STOP])
  B -- no --> C[Changelog prep on release/version from origin/main]
  C --> D[Push - confirm remote head equals local]
  D --> E[Open PR - wait for all named CI gates]
  E -- CI failed --> STOP2([STOP])
  E -- green --> F[Merge exact reviewed head and verify merge tree]
  F --> Q[Qualify CI, canon and secrets on exact merge]
  Q --> G{deploy-service?}
  G -- yes --> H[Deploy router from verified merge - require 100% traffic on new revision]
  G -- no --> I
  H --> I[Tag verified merge, push tag]
  I --> J[Wait for the Release workflow to finish green]
  J --> K[brew upgrade on the M1, check version]
  K -- wrong version --> STOP3([STOP])
  K --> L[M5 best effort: configured endpoints, report installation]
  L --> M[Preserve running consumers; report loaded-image adoption separately]
```
Every gate through the M1 upgrade is a hard stop. The M5 is best-effort and never a gate: the last line reports whether it was upgraded, reached but not on the version, or unreachable. Service deploy precedes the tag so a new Store method exists server-side before clients ship.

## Data view
```mermaid
flowchart LR
  CL[CHANGELOG Unreleased] --> PREP[release-prep-changelog.py] --> PR[(release PR)]
  PR --> MERGE[(verified merge)]
  MERGE -->|source| RUN[(Cloud Run revision)]
  MERGE -->|tag| WF[Release workflow] --> CASK[(Homebrew cask)]
  CASK --> M1[M1 binary]
  CASK --> M5[M5 binary over SSH]
```
## Failure and recovery
- Tag collision (observed 2026-10-05: another line tagged v0.24.70-86): STOP, no force. Reconciliation is by merging the lines (PR #983), not by retagging.
- Combined push that fails lint no longer proceeds: each step verifies its own result.
- Version-bound router rollback is attempted before publication when appropriate; unknown or published tag outcomes suppress automatic rollback. Client rollback remains a separate operation.
- Existing release branches and worktrees are preserved. A timeout, missing or failed gate, changed head, or mismatched merge tree stops the train before it signs or publishes.
- A workflow can be rerun after client-side qualification and before merge, deployment, or tagging. GitHub's server-side required-check policy must cover the PR gates to close the merge race; the robot's protection read returned HTTP 403, so that coverage is not yet verified. The post-merge check is also a point-in-time observation and is not atomic with deployment or tagging. For a partial rerun, the candidate checks each required job's most recent actual attempt and its matching check-run identity.

`python3 scripts/release-notes-delta.py <parent-sha> <candidate-sha>` classifies a
direct, single-parent Git successor whose only changes are modifications to the
two release changelogs and removal of regular changelog fragments. It refuses
other paths, file-type changes, incomplete updates and merge commits. This is
only path-and-mode evidence: it does not review note contents, prove CI or
artifact equivalence, establish exclusive publication custody, or resume a
release. The existing publisher must independently qualify the exact source and
reconcile any prior attempt.

The supporting `checks-notes-transition` qualifier additionally examines the
code parent's full push workflows and the successor's documentation and secrets
push workflows as distinct exact-SHA observations. Its JSON input must come from
authenticated, complete GitHub responses; the qualifier cannot authenticate a
caller-provided snapshot. The release train does not yet invoke this path, and
it does not supply a publisher claim or a resume operation.

`python3 scripts/release-transition-observe.py <parent-sha> <candidate-sha> --output <new-private-file>`
collects those GitHub push snapshots using the configured fleet robot and emits
a JSON observation containing the selected workflow identities and raw pages.
It does not create a branch, tag, workflow, signing job, or release. Its result
spans a non-atomic collection interval and does not review the notes or authorize a
publisher. Use a trusted private parent directory. The output is create-only and
owner-readable; the command prints its path and hash, not the raw pages. An
interrupted or failed write may leave a partial file; inspect that file before
choosing a new output path. The observer requires a single-threaded main
process at entry and assumes no thread starts or independently reaps its child
during observation. It requires default SIGCHLD handling; SIGKILL cannot be
handled.

Add `--version <version> --prepared-pr <number>` to bind the observation to
the existing merged preparation PR, its release branch and repository, its
head-to-merge tree, the permitted preparation diff, the candidate's first-parent
history, and the version file at both endpoints. The current PR head is not a
merge-time review receipt. This
is a read-only, non-atomic GitHub observation; it does not establish that the
candidate is the current main tip, that release notes were reviewed, or that
any publisher holds custody. It does not resume the train.
