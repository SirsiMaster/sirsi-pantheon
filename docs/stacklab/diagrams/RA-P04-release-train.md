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
- Publication polling checks the complete release-workflow run listing for one first-attempt push run with the expected repositories, workflow, version name and source commit on every observation. Missing or moving listings are pending during discovery; after selection they require reconciliation. GitHub's `head_branch` is only a name and does not independently prove the full `refs/tags/...` event; tag-object and run-origin evidence remain separate.
- The release polling helper reads bounded output from the fleet GitHub wrapper and emits no partial response. A parent-shell interrupt signals the observer through a private marker; timeouts, command failures, cancellation and uncertain process-group cleanup stop polling for reconciliation. The helper assumes a single-threaded Python process with default child reaping. An escaped descendant or an uncatchable termination cannot be proven cleaned up by the helper.
- Following a cask attempt through the source-bound fleet selector and native supervisor, version observation compares the CLI's JSON version and full source commit exactly and reports that as a self-report only. Each enrolled target receives at most one invocation, and an ambiguous outcome is not replayed. The installed supervisors and M1-to-M5 route require separate qualification; model and host-key checks do not prove physical identity. These checks do not independently authenticate the installed payload or establish consumer continuity; the cask lifecycle still needs a cooperative, qualified installation boundary.
- Each cask attempt retains the reviewed fabric helper sources and bounded diagnostics in a private evidence directory, assuming the account controls its parent directories; file synchronization does not by itself establish crash-durable directory entries. These are not a remote outcome receipt or a hostile same-user boundary. Fabric diagnostics may contain machine or network identifiers and are not printed to release logs. An M1 failure does not prevent a separate M5 attempt unless the caller cancels; any M1 uncertainty remains recorded for reconciliation.
- Handled cancellation uses a marker and a private control channel; if neither succeeds, cancellation is unconfirmed. Uncatchable parent death is not detected by this channel, so the wrapper may run until its deadline. Reconcile uncertain outcomes before another invocation.
