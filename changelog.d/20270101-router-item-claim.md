### Added

- `sirsi router claim <id>` leases an item before it is worked: a leased item leaves `router pull` and a second claim is refused. `--renew <token>` extends the lease, and `router close` and `router respond` take `--lease <token>`. Without it, both refuse a leased item before anything is written or sent.

Refs: docs/ADR-035-RUNAWAY-PROOF-EXECUTION.md
