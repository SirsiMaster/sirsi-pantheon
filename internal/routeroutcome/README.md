# Worker outcome receipts

This standalone Darwin/Linux package stores the current receipt for **one worker
identity per existing directory**. It starts no processes and makes no admission,
retry, liveness or provider decisions. It stores no command, stdout, stderr,
credentials, free text or timestamps. A caller must decide what an outcome means.

## API

* `Open(path)` opens an existing effective-user-owned directory with mode 0700;
  `Close` releases it after callers finish. The caller supplies and protects
  the directory and its ancestors. Final-component symlinks are rejected; the
  ancestors are not independently resolved or protected by this package.
* `Prepare(id, expected)` reserves an ID exactly once and publishes `prepared`.
  Use an empty expected ID only for an empty store; otherwise pass the current
  generation, which must be `consumed`. A prepared, running, unknown or
  completed-but-unconsumed generation prevents replacement (`ErrNotConsumed`).
  IDs are 1–80 ASCII letters, digits, `_` or `-`. Every successful
  reservation leaves a permanent private marker. A failed attempt can consume
  its ID; use a fresh one. Generations have a monotonically increasing sequence.
* `Read()` returns the current `Receipt`, or `os.ErrNotExist` if absent. A read
  obtains the same cross-process lock and may create its private lock file.
* `Transition(id, from, to, exitCode)` is a fenced compare-and-set. Allowed
  transitions are prepared→running/unknown, running→completed/unknown, and
  unknown→completed, and completed→consumed. Completed accepts and requires an
  exit code. To consume, pass nil; the original exit code is preserved. The
  caller must have actually observed the result; the store does not verify it.
  No state or process death is interpreted as success. `ErrStale` means the
  expected generation or state no longer matches. Ignore returned receipts on
  any error; on `ErrUncertain` use `Read` and reconcile.

Generation IDs are not identities or authorization tokens. This store does not
terminate, observe or reconcile a worker. A consumed marker is a caller's
acknowledgment only: it is not atomic with applying the outcome to an external
ledger. A crash between the ledger update and this marker (in either order) can
cause lost or duplicate application unless the integration supplies its own
transactional or idempotent reconciliation protocol. This package does not
provide such a protocol.
Store access is trusted to cooperating processes of the same user. Do not delete,
replace, or externally edit the directory, lock, markers or receipt while in use;
there is no defense against a malicious same-user or privileged actor. The lock
file must retain its inode. This is not a distributed filesystem protocol.

## Publication and limits

Before replacing an existing generation, `Prepare` syncs the directory while
holding the lock. This confirms the visible consumed entry after an uncertain
consume publication; if that sync fails, no new ID is reserved and replacement
is refused. The persistent generation marker is created exclusively and synced, then the directory is
synced before publishing. Receipt writes use an exclusive private temporary
file, file sync, same-directory rename, then directory sync while holding a
stable `flock`. Reads validate private regular files and bound data to 1024 bytes;
symlinks and FIFOs are not followed or waited upon. Markers accumulate without
bound; retention and safe garbage collection are deliberately not implemented.
Callers must provision storage and cannot remove markers while ID reuse matters.
Stranded temporary files can remain after crashes; they are never read as receipts.

Before rename, a reported write/sync failure leaves the old current receipt in
place, but the ID may already be consumed. `ErrUncertain` on rename or the final
directory sync means the old or new receipt may be visible; read back and
reconcile, rather than assuming either result. A visible readback is not proof of
crash durability after a failed sync. On a failed marker sync, even reservation
durability across a crash is unknown; never intentionally reuse that ID. Atomic
rename, advisory locks, file and directory sync require a suitable local
filesystem. Power-loss behavior, hardware caches, unusual filesystem semantics,
and recovery after an OS crash have not been proven by these tests; a successful
sync is the strongest guarantee this primitive requests, not a hardware proof.
