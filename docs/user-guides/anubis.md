# Anubis — Hygiene Engine

Anubis finds junk on your machine that cleaning apps miss. 58 scan rules across 7 domains, plus ghost app detection and file deduplication.

## Commands

### Scan for waste
```bash
sirsi scan                    # Quick scan (or: sirsi anubis scan)
sirsi scan --all              # Scan all categories
```

Scans for: stale caches, orphaned build artifacts, unused dependencies, crash reports, browser junk, Docker volumes, and more. Read-only — never deletes anything.

Git upstream warnings use the locally recorded tracking refs; the scan does not
fetch or prune them. A missing local ref is not proof that the remote branch is
gone. Refresh and verify the remote separately before deciding what to do.

### Discover disk usage

`sirsi analyze ~/Development --limit 0` reports every top-level entry, including
hidden names. Use `--json` for all entries and up to 50 issue details, or `--timeout 10m`
for a larger scan; the default deadline is five minutes. A scan that encounters
an unreadable path, another filesystem, a depth limit, or cancellation is
reported as incomplete and exits nonzero. `IssueCount` includes issues beyond
the first 50 retained details. Its totals cover only what was read.
If the scan is canceled or reaches its deadline, `TerminationReason` records
that separately even when the issue-detail limit has been reached.
The deadline is checked between entries; a blocked filesystem call can delay
stopping the scan. JSON includes start and finish timestamps; `ScanTime` is a
duration in nanoseconds.

The allocated-byte figure is an estimate from filesystem blocks; hard-linked
files are counted once in a scan. Copy-on-write clones and snapshots can share
storage, so the estimate is not a promise of reclaimable space. Descendant
symlinks are not intentionally followed. On supported systems the scanner
checks filesystem devices and omits different-device entries. These path-based
checks are not a security boundary: same-device mounts and paths changing during
a scan can still affect the result. Available volume space is reported separately from
the observed tree size, using the filesystem's available-block count. This
inventory never deletes files or establishes ownership, and cannot by itself
authorize a cleanup.

For repository-size recommendations, Pantheon checks untracked files even when
Git configuration hides them by default. A failed Git status or upstream check
is treated as unknown activity, so Pantheon suppresses that recommendation. A
clean result alone does not establish who owns a checkout or authorize removal.

In the Pantheon app, choose **Anubis → Scan & Clean → Scan**. A full scan has up to five minutes to return, and **Cancel scan** stops waiting. If the scan is interrupted or times out, the app reports that its outcome is unconfirmed; any previous findings remain visible with a warning that they may be stale.

If a scan stage fails, Pantheon keeps the findings it did collect and marks them as incomplete. Older saved scans and scans that did not run the full set of stages are marked as unverified.

Docker cannot move images to Trash, so Pantheon’s Trash-based clean refuses to remove them. When using Docker’s own image management, review its current dangling images first; that set can change after a scan. Pantheon reports their reclaimable size as unknown because Docker’s overall image total also includes other images.

### Reclaim storage
```bash
sirsi clean                   # Dry-run by default — shows what would be cleaned
sirsi clean --confirm         # Actually move artifacts to Trash
```

For automation, `sirsi anubis clean --dry-run --only /path --json` returns a
single JSON preview with the selected scan findings in `targets`, including
their paths, severities and estimated sizes. An empty selection returns an
empty array. A missing, unreadable, or malformed latest scan (including a
missing or null `findings` array) returns a JSON error and a
nonzero exit; run `sirsi scan` before retrying. A preview describes the saved
scan and does not guarantee that the same files will be present later. JSON
previews above 10,000 targets or 4 MiB for the complete JSON output return a
nonzero error; use `--only` to request a smaller selection. Interactive
`--confirm --json` is refused: review the preview first, then use
`--confirm --yes --json` only after separately confirming the selection.

Always runs in `--dry-run` mode unless you explicitly confirm. Safe by design.

In the app, use the checkboxes to choose scan findings or Trash entries. Selecting an entry does not move or delete it: review and confirm the scoped operation separately. Changing a Trash browse page clears that page's selection.

### Review Empty Trash operation history (macOS app)

In the Sirsi menubar app, open **Anubis → Empty Trash → Operation history**. History is read only. It shows up to 20 recent operation summaries at a time; choose **Load older operations** to read the next page. Open a row to inspect the exact reviewed inventory, each entry's durable outcome, and any recorded errors or integrity warnings.

- **Completed** means a terminal receipt confirms the reviewed operation completed.
- **Partially completed** means the receipt records both successful deletions and errors.
- **Needs attention** means the operation ended with errors, or a binding check prevented deletion before its first attempt.
- **Result not finalized** means there is no valid terminal receipt. Entries without a durable result have an unknown outcome; this status does not establish whether the command is still running or stopped.
- **Record could not be verified** means the history record failed integrity checks. Its outcomes are unknown.

Refresh history and review the current Trash contents before any new confirmed action. History never repeats deletion and cannot restore permanently deleted items. Empty Trash has no undo.

### Hunt ghost apps
```bash
sirsi ghosts                  # Scan for remnants of uninstalled apps
sirsi ghosts --sudo           # Include system directories (requires sudo)
```

Reports possible Launch Services ghosts, orphaned plists, leftover caches, and Spotlight phantoms. An app may still be installed outside the locations checked; review each path.

To review and move ghost remnants, first run `sirsi ghosts clean` (optionally with
`--app "App name"`). It lists the complete candidate paths and a review ID.
After checking the paths, run `sirsi ghosts clean --confirm --review-id ID`
with the same `--app` argument, if used. A missing or changed review ID refuses
cleanup. Pantheon's Leftover Apps screen carries its displayed review ID for you;
if a fresh scan differs, it refuses the move and refreshes the list. A scan can
remain readable without a review ID when a complete bounded review cannot be
formed; cleanup remains unavailable until the issue is resolved.

The review shows bounded folder descendants and compares their observed file
identities and findings before any move, then checks each tree again before its
move. Unreadable, unowned, cross-volume, unsupported or oversized trees are
refused; use a narrower `--app` preview where appropriate. This is not an atomic
stat-and-rename defense against a concurrent local writer. Protected-path checks resolve symlinked ancestors and fail closed when resolution is unavailable, but cannot make that later rename atomic or identify every filesystem alias. A change during a
multi-item move can produce a partial result; inspect the result and rescan.
If an operation's outcome or owned-child exit is unknown, verify it before
retrying. The app's in-process fence does not survive restart and does not fence
a separate CLI or descendant process. Paths and diagnostics remain local.

### Find duplicate files
```bash
sirsi dedup ~/Downloads ~/Documents   # Compare two directories
sirsi duplicates ~/Photos             # Same thing, top-level alias
```

Opens a web UI with smart recommendations for which copy to keep.

### Monitor resources
```bash
sirsi guard                   # Watch RAM pressure and system resources
```

Real-time monitoring of memory pressure, swap usage, and top consumers.

### List installed apps
```bash
sirsi anubis apps                        # List all apps
sirsi anubis apps --ghosts               # Show ghost residuals
sirsi anubis apps --uninstall AppName    # Full uninstall with residual cleanup
```

## Output
```bash
sirsi scan --json         # JSON output for scripting
sirsi scan --quiet        # Suppress output except summary
```

### Saved scan updates on macOS

Pantheon stages the latest scan beside its existing results and replaces the
results file after the staged write succeeds. If staging fails, the existing
results remain available. A message saying the scan was saved but staging
cleanup failed means the new scan is already in place; the message identifies
the private staging path that needs attention.

The findings directory must be writable and controlled by the same user. A
symbolic link or multiply linked results file is rejected rather than silently
replaced. Current macOS writers coordinate through a lock in that directory;
older versions and other programs that write the file directly do not use that
lock. Filesystems without clone support use the macOS metadata-preserving copy
fallback. On other operating systems the previous in-place save remains in use.

A deny-delete access-control entry can prevent replacement even when the file
is writable in place. In that case Pantheon reports a save error and leaves the
previous scan in place. Inspect the entries with
`ls -le ~/.config/pantheon/findings/latest-scan.json`; adjust only the relevant
entry using your normal macOS permissions process, then run the scan again.
Keep any other access restrictions that are needed for the file.

### Excluding paths from disk analysis

Use a repeatable root-relative option to leave directories out of an inventory:

```sh
sirsi analyze ~/Documents --exclude private/archive --exclude backups
```

The analyzer skips matching entries before its own metadata lookup and does not
descend into them. Reading a parent directory may itself obtain entry metadata.
Excluded content is absent from the totals. JSON reports the requested paths,
`ExcludedCount`, actual `ExcludedMatches`, and `Complete: false` when one is encountered; `ScopeComplete`
indicates whether the remaining paths were fully read. An unmatched exclusion or an equivalent path with a different spelling is
reported as an issue and exits nonzero. A successful scoped scan exits zero; read failures, limits, or cancellation exit nonzero. This lexical
filter is not a security boundary against paths changing during a scan. An
unmatched filter is detected after traversal, so an incorrect spelling can
allow content to be inspected before the warning. Excluding a symlink does not
exclude the same files reachable through another path.

### Compare disk growth

Save two `sirsi analyze --json` results from the same root and scope at least an
hour apart, then compare them locally:

```sh
sirsi disk-growth --before /path/to/first.json --after /path/to/second.json --json
```

The report shows the observed allocated-byte change, its rate per 24 hours,
volume availability when known, and whether it meets the default 1 GiB/day
threshold. Override that threshold with `--threshold` in bytes per day. The
stable `AlertKey` identifies the root and UTC day for a future alert consumer;
the default command does not schedule scans, persist deduplication, or send alerts.
Snapshots are supplied by the user, not authenticated by this command. Version 1
includes a stable local fingerprint derived from the machine identity and root
filesystem metadata; treat saved reports as sensitive because that fingerprint
can correlate reports from the same root. Matching fingerprints are a useful
comparability check, not proof of identity or protection against forged input.
A path may refer to a different filesystem between observations. Hard links, APFS
clones, snapshots and concurrent writes also limit the meaning of the estimates;
they are not a promise of reclaimable space. The command never deletes files.

To retain an advisory in the local Ma’at casebook when the threshold is met,
add `--record-alert`. One advisory is retained per root, scope, threshold and
UTC day. A repeat returns the first recorded advisory; the current comparison
may differ. The journal stores hashes and measurements rather than root paths
or excluded names. If recording or output fails, inspect the same casebook
before retrying because the advisory may already exist. Recording is supported
on Unix platforms only and does not send an OS notification or delete data.
