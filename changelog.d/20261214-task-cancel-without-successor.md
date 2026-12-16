## Added

- `sirsi router task cancel <agent> <task-id> --reason "<text>"` ends a lane's own task that will simply not be done, with no successor. It sets the terminal status `canceled` (never counts as done, never claimable, not counted open), requires a non-empty reason, and follows the same own-lane, lease and fencing rules and audit entry as `withdraw` (`--lease` takes the fence token). Served over the router API and the remote client as `LaneCancelTask` and `LaneCancelTaskLease`; the owner-only board `CancelTask` is unchanged.
