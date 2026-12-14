## Fixed

- Router admission now treats any task with a named blocker (`blocked_by` set) as waiting, whatever its status, not only `blocked` ones. sirsi-software-admin had 105 claimed `pending` tasks with a blocker counted as abandoned (102 stalled, all sends refused).
- The worker "BINDING (router-owned)" prompt no longer tells workers to pass `--thread` to `task complete`, which rejects it ("unknown flag: --thread"). `--thread` is passed to `task claim`/`task claim-id`; `task complete` needs `--lease` and `--receipt`.
