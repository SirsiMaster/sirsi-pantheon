# Disk growth observations — source contract v1

Jackal owns filesystem discovery (`internal/jackal/analyze.go`) and the pure
comparison (`internal/jackal/growth.go`); the CLI adapter is
`cmd/sirsi/diskgrowth.go`. Ma’at remains the product authority for future
observation, retention, policy, attestation and cross-surface projection. The
comparison is a source-level component, not an installed or certified alert.
The opt-in Ma’at journal projection is specified by `MAAT_DISK_GROWTH_ALERT_V1.md`.

`AnalyzeResult` v1 carries the root path, a local SHA-256 fingerprint derived
from the machine identity and root device/inode, scan depth, requested and
observed exclusions, start/finish times, completion and issue fields, logical
and allocated estimates, and volume availability when known. The fingerprint
can correlate reports; keep reports local and treat them as sensitive. It is a
comparability hint, not authentication: cloned machine identities, inode reuse,
concurrent changes or edited files can defeat it. A missing identity fails growth
comparison rather than guessing. The format is versioned; older snapshots are
not silently upgraded and unknown versions are refused.

Growth comparison requires the same path, fingerprint and scan scope, no
reported omissions beyond the matching exclusions, complete included scope,
filesystem-boundary and allocation data, non-overlapping scan windows and at
least one hour between observations. It returns an allocated-byte delta, a
24-hour rate, the configured bytes/day threshold, threshold result, and a
root/scope/day/threshold key. The key alone is not a durable receipt or an alert; the separate opt-in
Ma’at journal projection provides a local deduplicated advisory. APFS clones, hard links, snapshots, remounts and
concurrent changes limit the meaning of the result; bytes are not guaranteed
reclaimable. The input snapshots are user-supplied and not authenticated.

Replacement implementations must preserve the versioned scope and identity
checks, unknown/incomplete behavior, integer overflow handling, local privacy,
nonblocking refusal of FIFO input on supported platforms, and the distinction
between an estimate and a deletion authorization. Changing this contract needs
a versioned migration and consumers reviewed for compatibility.

**Outstanding:** scheduled collection, product notification delivery,
MCP/TUI/native/dashboard projection,
retention and owner controls, signed publication, and installed verification.
No automatic notification or cleanup is asserted by this source contract.
