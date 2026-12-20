# ADR-121: Anubis learns the authorized cleanup patterns of its environment

- **Status:** Proposed, 2026-12-19
- **Owner directive (2026-12-19):** "anubis should be active conducting cleanups using system ones go no go and a question to the owning application". Also: "Anything you can do, know, or can learn Anubis should be able to do as well. Anubis must be a learning module for companies. It needs to learn a users machine and or network and clean efficiently and learn the authorized patterns of their environment."
- **Author:** claude-cleanup. **Reviewer:** claude-pantheon or codex-pantheon (no self-review).
- **Relates to:** ADR-070 (Ma'at structured verdict: floor outside the model), Rule A1 (safety first), A11 (local only), A16 and A21 (injected host reads), A35 (scope the check to the claim).

## Context

The 2026-12-17 to 2026-12-19 cleanup of three Macs (M5, M1, Studio) was done by an agent following hand rules. Each removal had to:
- pass a fixed floor (protected paths, personal files, recent writes, git-tracked files, open files, other lanes' worktrees);
- get an answer from the owning lane or app;
- prefer that tool's own clean command (`go clean -modcache`, `npm cache clean`, `pnpm store prune`, `brew cleanup`);
- defer when the tool was running a build;
- go to the owner on a card.

Anubis could scan, but it could not carry any of that judgment. Every cleanup started from zero, and every decision went back to a person.

## Decision

Add `internal/verdict` and `sirsi anubis verdict {weigh,record,patterns,learn}`:

1. **Floor first.** The floor is deterministic and sits outside anything learned (ADR-070). Any hit is `nogo`, and no recorded verdict overrides it.
2. **Learned authority second.** Each verdict is recorded against a generalized path pattern, with dates and hashes replaced by `*`.
   - The owner's answer weighs 10 and a lane's or app's weighs 1. Confidence is Laplace-smoothed.
   - A pattern becomes `go` at 0.90, or 0.98 when the path is sensitive.
   - The most recent `nogo` wins until it is reversed.
3. **The owning tool is asked first.** Caches with a native clean command get that command named in the verdict. Their own live writes don't block them, but a running build of that tool turns `go` into `defer`.
4. **Machine learning, plainly meant.** `learn` snapshots the size of each top-level home folder and reports growth between runs. That is how unexplained disk loss, such as the Studio's 148 GB in two days, shows up.
5. **Decide, don't execute.** The package never deletes. Execution stays with the existing trash-first cleaner and the native commands, so Rule A1's dry-run guarantee is unchanged.

## Alternatives rejected

| Question | Options | Decision |
|---|---|---|
| Where does learning live? | Extend Scales policy YAML; new package | New package. Scales thresholds are fleet metrics, not per-path verdicts. Exported patterns can feed Scales later. |
| How is authority computed? | Count-based thresholds; a model; Laplace with owner weight | Laplace with owner weight. It is deterministic, explainable, and has no model on the safety path (A30: screens never become verdicts). |
| Recent-write floor for caches? | Apply everywhere; exempt native-command caches | Exempt only caches cleaned by their own tool. Those tools manage their own live state; everything else keeps the 24 h floor. |
| Auto-execute on `go`? | Yes; no | No, not in this change. Wiring `go` verdicts into `anubis clean` is a follow-up that needs its own review. |

## Implementation order

1. This change: package, CLI, tests, docs (done).
2. Next: `anubis clean --by-verdict` runs only `go` items, trash-first, recording each outcome.
3. Next: patterns exported as Scales policy so a fleet (Scarab) shares learned authority across Macs, with owner approval per export.
4. Later: a Ma'at System One `cleanup` subject kind that consumes these verdicts (proposal pending with claude-pantheon).

## Limits (A35)

- `InUse` sees open files only at a directory's top level. The 24 h floor covers active trees, but the check alone does not claim "nothing in this tree is open".
- Paths outside `$HOME` not covered by `ValidatePath` return `ask` until a verdict is recorded for them. They never return `go` by default.
- Learning is per machine until step 3 ships.
