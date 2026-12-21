# internal/verdict: Anubis go/no-go with learned authority

ADR-121 records the decision behind this package. `Weigh` judges one path and returns one of four actions:

| Action  | Meaning |
|---------|---------|
| `go`    | Authorized for the judged path only; tool-wide commands are not authorized. |
| `nogo`  | Refused, either by the floor or by the most recent recorded verdict. |
| `ask`   | Not enough learned authority yet. The owner, or the app or lane that owns the path, must answer. |
| `defer` | Authorized, but the tool that cleans it is running right now. |

## Order of checks

1. **Floor.** Nothing learned can override these checks, and any hit means `nogo`:
   - `cleaner.ValidatePath` (protected system paths)
   - the personal folders
   - the never list
   - a write in the last 24 hours anywhere in the scanned tree, including tool-managed caches
   - git-tracked files
   - an open file in the path or its descendants visible to the current user's `lsof` query
2. **Learned authority.** `Store.Match` finds the pattern for the path or its nearest ancestor. A pattern whose last verdict was `nogo` returns `nogo`. Otherwise the path is `go` once the pattern's confidence reaches 0.90, or 0.98 when the path is flagged sensitive.

## Learning

- `Store.Record` adds a verdict. An answer from `owner` weighs 10 and an answer from a lane weighs 1. Confidence is `(go+1)/(go+nogo+2)`.
- One owner yes reaches 0.92. A lane needs 8 consistent answers to reach 0.90.
- `Generalize` replaces dates, build numbers and hashes with `*`, so a verdict on `fw-loadtest-20261208` also covers `fw-loadtest-20261209`. It is opt-in (`generalize`); the default learns the exact path, and a component that is only a number or hash is never turned into `*`.
- `TakeSnapshot` and `Growth` learn where a machine's disk space goes between runs. They never measure personal folders.

## Tool-owned caches

`natives` maps the caches that have their own clean command (Go, npm, pnpm, Homebrew), together with the process pattern that means "busy". These are hints, not verified command scopes. A verdict on any path, including a listed root, does not authorize a tool-wide command; configuration and affected data must be assessed separately.

## Contract

- **Read-only.** This package never deletes or moves anything. Any separate cleanup requires its own safety checks and authorization.
- **Injected host reads.** Every host read goes through `Probe` (Rule A16). The fields are per-instance, so the package keeps no package-level mutable state (Rule A21).
- **Probes fail closed.** A missing tool, a timeout or an error reads as tracked, in use or busy.
- **Local data only.** `~/.config/anubis/learned/` is created with mode 0700 and its files with 0600. Nothing is uploaded (Rule A11).

## Known limits

- The recent-write scan reads directories in batches, holds at most 64 descriptors, and refuses on errors, symlinks, detected changes, over 100,000 entries or a 20-second cooperative deadline. Unsupported platforms refuse the scan. Modification times can be changed or restored and do not prove that all writes were observed. A blocked filesystem call can exceed that deadline. It is not a filesystem snapshot: concurrent writes or replacements after observation can change the result.
- An owner reference proves the owner item names the path, not that it approves the decision; this change does not establish decision authenticity.

- `InUse` walks the whole tree (`lsof +D`) or uses the file as the operand; exit 1 with output or diagnostics counts as in use. `Weigh` hands probes the symlink-resolved path.
- Paths outside `$HOME` that `ValidatePath` does not protect return `ask`, never `go`, until a verdict is recorded for them.
- A pattern learned on one Mac is not yet shared with other Macs. Fleet sharing belongs to Scarab and Scales.
