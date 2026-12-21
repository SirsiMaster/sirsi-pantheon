# Anubis verdict: cleanups that learn your environment

`sirsi anubis verdict` decides whether a path may be cleaned. It learns from every answer given by you, or by the app or team that owns the path. Over time it learns which cleanups your machine and organization allow, so it only asks about the ones it hasn't seen before.

It never deletes anything itself. A verdict covers the judged path only. Tool-wide cleaners can affect other paths or a configured cache elsewhere; even a verdict on a known cache root does not verify or authorize their scope. Verify and authorize the full affected scope separately.

## Commands

```bash
sirsi anubis verdict weigh ~/.gradle/caches ~/Library/Caches/go-build
```

Each path gets one of four answers:
- **go**: authorized.
- **nogo**: must stay.
- **ask**: Anubis needs an answer from you or the path's owner.
- **defer**: authorized, but the tool that cleans it is busy right now.

Add `--sensitive` to require 0.98 confidence instead of 0.90.

```bash
sirsi anubis verdict record ~/.gradle/caches --go --by owner --owner gradle --owner-ref OWNER_ITEM_ID
sirsi anubis verdict record ~/Development/.worktrees/fw-loadtest-20261208 --nogo --by finalwishes
sirsi anubis verdict record ~/.sirsi/hardware-admin --never --by owner
```

This teaches Anubis a verdict. `--by` says who answered: `owner`, or the app or team id. A verdict covers exactly the path you name. Add `--generalize` to also cover its dated and numbered siblings (so a verdict on `fw-loadtest-20261208` also covers `fw-loadtest-20261209`). An `--by owner` answer must carry `--owner-ref <router item id>`; an owner no-go stands until an owner go reverses it, and a no-go always beats a matching go.

```bash
sirsi anubis verdict patterns
```

Lists what has been learned and the never list.

```bash
sirsi anubis verdict learn --top 15
```

Measures the folders in your home directory and shows what grew since the last run. Personal folders are never measured.

Every command accepts `--json`.

## Checks before a verdict

These rules come before anything learned, and no verdict can override them:
- protected system paths
- your personal folders: Desktop, Documents, Downloads, Pictures, Music, Movies, iCloud Drive, Mail, Messages and the Trash
- anything on the never list
- modification times in the last 24 hours observed on the target or anywhere in its tree during the bounded scan, including in tool-managed caches
- anything git-tracked, such as source code or a team's worktree
- open files visible to the current user's `lsof` query

The recent-write scan refuses when it cannot finish, encounters a nested
symlink, exceeds 100,000 entries, or exceeds its 20-second processing limit.
A blocked filesystem call can take longer. The scan observes modification
times on a changing filesystem, not a snapshot: restored timestamps, changes
before or after a check, and other users' open files may be missed. Earlier
path validation and any later cleanup also happen separately from the scan.
A `go` verdict is not proof that a later deletion is safe.

Replace `DECISION_ID` with the owner decision's router item ID. An owner reference is checked for the owner and the path, but the check does
not verify that the item's text approves the action. Verify approval separately.

## How learning works

- Your answer counts 10. An app's or team's answer counts 1.
- A pattern is authorized once its confidence reaches 0.90. One "go" from you is enough; a team needs eight consistent answers.
- One later "nogo" stops the pattern until a "go" reverses it.
- Everything learned stays on this machine in `~/.config/anubis/learned/`.

The scan is advisory: modification times can be restored or fail to reveal writes, and a non-snapshot filesystem cannot establish concurrent safety. Directory identity and metadata changes detected during traversal cause refusal. Darwin and Linux scans use no-follow descriptor-relative traversal; other platforms refuse. The descriptor limit is 64.
