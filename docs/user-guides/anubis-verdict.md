# Anubis verdicts

`sirsi anubis verdict weigh <path>` checks the safety floor and recorded
refusals. It returns `nogo` for a refusal and otherwise `ask`: learned go
weights are currently advisory, even when their score is high. The command
never deletes files. A native cleanup command shown in the output is a hint,
not authorization to run it.

```bash
sirsi anubis verdict record ~/build/cache --nogo --by my-lane
sirsi anubis verdict record ~/build/cache --never
sirsi anubis verdict patterns
sirsi anubis verdict learn --top 15
```

`--by` is caller-supplied, not authenticated. Owner-named `--go` records are
rejected. Lane `--go` observations remain recordable but cannot authorize a
cleanup; repeated votes do not change that. Refusals remain effective even if
an old mixed record contains later go weight. A refusal cannot currently be
reversed by a go record. `--generalize` applies to dated/hashed siblings, so
use it carefully. The existing store and historical scores remain available
locally; scores are not proof of authorization. The old aggregate cannot
recover refusals already erased, identify all path aliases, or separate mixed
owner/lane contributions. Restoring grants requires a separately designed
and authenticated decision source and a reviewed migration.

The fixed floor includes protected paths, personal folders, never paths, recent
writes, git material, and open files. The recent-write scan is depth-limited;
open-file visibility depends on the user's permissions. All commands support
`--json`.
