### Fixed — `sirsi thread unquarantine` refuses another host's record instead of reporting a release that never saved
On the M1, `thread unquarantine --thread <id>` printed "released ... status=active" and exited 0 for 101 threads owned by the M5. `SaveThreadRegistry` skips records of another host (the service refuses cross-host writes), so nothing persisted. `UnquarantineThread` now checks ownership first and, in store-wake mode, returns `thread <id> is owned by host <h>; run unquarantine on that host` (non-zero exit, no "released" line). Own-host and cloud-executor records behave as before.

Refs: A35 (scope the check to the claim), ADR-067 (host authority)
