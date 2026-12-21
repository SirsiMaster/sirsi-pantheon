# ADR-121: Anubis learns the authorized cleanup patterns of its environment

- **Status:** Proposed, 2026-12-19
- **Owner directive (2026-12-19):** "anubis should be active conducting cleanups using system ones go no go and a question to the owning application". Also: "Anything you can do, know, or can learn Anubis should be able to do as well. Anubis must be a learning module for companies. It needs to learn a users machine and or network and clean efficiently and learn the authorized patterns of their environment."
- **Author:** claude-cleanup. **Reviewer:** claude-pantheon or codex-pantheon (no self-review).
- **Relates to:** ADR-070 (Ma'at structured verdict: floor outside the model), Rule A1 (safety first), A11 (local only), A16 and A21 (injected host reads), A35 (scope the check to the claim).

## Interim safety correction (2026-12-20)

The grant design below is suspended: neither a router item's sender/path text nor
caller-supplied lane names authenticate an action, scope or distinct votes. All
learned go weights (including legacy mixed aggregates) are advisory and cannot
produce `go` or `defer`. Owner-named go records are rejected; lane go records
remain observations only. Recorded no-go weight, last no-go, or owner-no-go is
sticky; no unverified go clears it. Never-list and floor checks remain. Data is
not migrated or erased. Legacy aggregates cannot reveal previously erased
refusals or reliably separate owner/lane contributions. Identity and path
alias binding remain unsolved; no authenticated cleanup authority is created.
The earlier descriptions below are proposal/history, not active authorization.

## Context

The 2026-12-17 to 2026-12-19 cleanup of three Macs (M5, M1, Studio) was done by an agent following hand rules. Each removal had to:
- pass a fixed floor (protected paths, personal files, recent writes, git-tracked files, open files, other lanes' worktrees);
- get an answer from the owning lane or app;
- prefer that tool's own clean command (`npm cache clean`, `pnpm store prune`, `brew cleanup`);
- defer when the tool was running a build;
- go to the owner on a card.

Anubis could scan, but it could not carry any of that judgment. Every cleanup started from zero, and every decision went back to a person.

## Decision

Add `internal/verdict` and `sirsi anubis verdict {weigh,record,patterns,learn}`:

1. **Floor first.** The floor is deterministic and sits outside anything learned (ADR-070). Any hit is `nogo`, and no recorded verdict overrides it.
2. **Learned authority second.** Each verdict is recorded against the exact path; `--generalize` opts in to a pattern with dates and hashes replaced by `*`.
   - The owner's answer weighs 10 and a lane's or app's weighs 1. Confidence is Laplace-smoothed.
   - A pattern becomes `go` at 0.90, or 0.98 when the path is sensitive.
   - The most recent `nogo` wins until it is reversed.
3. **The owning tool is asked first.** Caches with a native clean command get that command named in the verdict. The 24 h recent-write floor still applies to them, and a running build of that tool turns `go` into `defer`.
4. **Machine learning, plainly meant.** `learn` snapshots the size of each top-level home folder and reports growth between runs. That is how unexplained disk loss, such as the Studio's 148 GB in two days, shows up.
5. **Decide, don't execute.** The package never deletes. Execution stays with the existing trash-first cleaner and the native commands, so Rule A1's dry-run guarantee is unchanged.

## Alternatives rejected

| Question | Options | Decision |
|---|---|---|
| Where does learning live? | Extend Scales policy YAML; new package | New package. Scales thresholds are fleet metrics, not per-path verdicts. Exported patterns can feed Scales later. |
| How is authority computed? | Count-based thresholds; a model; Laplace with owner weight | Laplace with owner weight. It is deterministic, explainable, and has no model on the safety path (A30: screens never become verdicts). |
| Recent-write floor for caches? | Apply everywhere; exempt native-command caches | Apply everywhere (changed in review 2026-12-20). A tool's own clean command does not make an actively written tree safe. |
| Auto-execute on `go`? | Yes; no | No, not in this change. Wiring `go` verdicts into `anubis clean` is a follow-up that needs its own review. |

## Implementation order

1. This change: package, CLI, tests, docs (done).
2. Next: `anubis clean --by-verdict` runs only `go` items, trash-first, recording each outcome.
3. Next: patterns exported as Scales policy so a fleet (Scarab) shares learned authority across Macs, with owner approval per export.
4. Later: a Ma'at System One `cleanup` subject kind that consumes these verdicts (proposal pending with claude-pantheon).

## Limits (A35)

- `InUse` uses `lsof +D` (whole tree) for directories and the file itself for files. Anything but a clean exit-1 with no output (diagnostics, timeout, missing tool) reads as "in use". The 24 h write floor applies to tool-managed caches too.
- Review 2026-12-20 (codex-pantheon) changes: protected material inside a path, or behind a link, refuses the whole path; git probing fails closed except on a clean "not a git repository" and sees repos nested below the candidate; learning is exact by default (`--generalize` opts in, bare numeric components never become `*`); any applicable refusal wins over a grant; owner answers need `--owner-ref`, a router item that exists, is `from: owner` and names the path (read via this binary, not PATH), and one ref cannot authorize two patterns; an owner refusal stands until an owner go reverses it; the store is updated under a file lock. The Go module cache has no cleaner here (Ra's call).
- Review 2026-12-20 (claude-home) changes: the personal-folder and never-list floor ignores case and also refuses a parent of a listed path; untracked, non-ignored files in a repository count as git material; the recent-write check reads the link target. Known limits: the write scan looks two levels down; the three tree walks each stop at 20 s and then refuse, so very large caches (such as the Go build cache) will likely return `nogo` until measured; `lsof` without root cannot see other users' handles.
- Paths outside `$HOME` not covered by `ValidatePath` return `ask` until a verdict is recorded for them. They never return `go` by default.
- Learning is per machine until step 3 ships.
- Review 2026-12-20 (ra, 42ec2c66) changes: an owner item must name the whole path (no continuing character before or after it, so `~/x/old` does not authorize `~/x`); a refusal anywhere inside a candidate path refuses it, compared case-insensitively and against the resolved path; `~/go/pkg/mod` and `~/.sirsi` join the fixed floor, so no recorded go reaches them.
- Known limit: the owner-ref check proves the owner's item names the path, not that its text says yes.
