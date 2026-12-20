### Fixed — only a reservation's holder may release, heartbeat, extend or claim it

Field report 2026-12-19: `sirsi maat release <id>` run as `mercury` released a live
reservation held by `claude-inference`, because a script took the first `"id"` in a
timed-out `reserve --queue --wait` result, and that was the other lane's `conflict`.
Nothing refused it: the service never asked who was calling.

- **Service (`internal/routerstore/maatholder.go`, called from `serve.go`).** `MaatMutate`
  heartbeat, extend, release and claim by id are refused (`ErrNotOwner`) unless the session's
  agent is the row's `holder` or its `reserved_by`. `reserved_by` is stamped by the service from
  the authenticated session on `MaatReserve` and `MaatReserveMulti`, so a lane that reserved with
  `--holder <other name>` can still release its own row. The older whole-document write
  (`CompareAndSwapState` on `maat:reservations`) is judged by the same rule, so it is not a
  side door; a lapsed lease turning `expired` and a contamination mark (`invalidate`, used by
  `conflict-check` from a non-holder) stay open to every lane.
- **Operator override.** `sirsi maat release|heartbeat|extend <id> --override --reason "<why>"`.
  The service requires a non-blank reason, a session bound to its own live registered thread, and
  the existing `close:any` capability in the service registry. It writes an audience-log row
  (`MaatMutateOverride`, with the reason) before it mutates, and refuses if that row cannot be
  written. No capability was added or widened.
- **JSON.** A timed-out `reserve --queue --wait --json` no longer prints the blocking lane's
  reservation under an `"id"` key: it is `conflict.holder_reservation_id`. Every other key is
  unchanged.
- **Rollout.** Service first; it alone closes the hole for installed 0.24.99 CLIs, which keep
  working for their own reservations. The CLI release adds `--override` and the JSON change.

Refs: PANTHEON_RULES.md A35 (scope the check to the claim), A1 (safety), `docs/user-guides/maat.md`.
