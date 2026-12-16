# Jackal

Jackal's scan rules report findings; cleanup is a separate, explicitly invoked
operation. `AnalyzeCtx` is a read-only directory inventory used by `sirsi
analyze`. It includes hidden entries and returns every top-level entry, logical
file size, a filesystem-block allocation estimate when available, and separately
reported filesystem-available bytes. It counts regular-file hard links once for
allocation. A depth limit, different-device entry, cancellation or read error
makes the result incomplete; the issue count may exceed the retained 50 details.
Cancellation is also retained separately in `TerminationReason`.

On Darwin and Linux, filesystem metadata supplies block counts and device IDs;
other platforms report allocation and device-boundary checking as unavailable.
Traversal checks its context between entries and does not intentionally follow
descendant symlinks. It is path-based and non-atomic: filesystem calls can block,
paths can change, same-device mounts can be traversed, and clones or snapshots
can share physical storage. Estimates are not reclaimable-byte proofs or cleanup
authorization. Tests should use disposable directories and cover partial results
as well as hard-link and sparse-file accounting.

`AnalyzeExcluding` accepts exact paths relative to the scan root. It skips each
matching entry before its own metadata lookup or descent. Enumerating the
parent may itself require entry metadata on some filesystems. Results mark
`Complete` false when exclusions are encountered; `ScopeComplete` reports
whether the remaining scope was fully observed. Requested exclusions and the
number encountered and actual omitted paths are included in the result.
Unmatched filters and spelling ambiguities mark the scan incomplete. Matching is lexical and the
walk is not an adversarial filesystem sandbox: concurrent path changes can
alter what is observed.

`CompareGrowth` accepts two version-1 `AnalyzeResult` snapshots from the same
root and scope with matching local fingerprints and available allocation and
device-boundary observations, separated by at least one hour. Scoped snapshots
must have no issues and matching requested and observed exclusions. It reports signed growth normalized to 24 hours and a deterministic
root/UTC-day key. The hashed machine-and-root fingerprint can correlate reports and is only a
comparability hint: it does not authenticate snapshots or guarantee persistent
volume identity. It does not schedule scans, deliver alerts, or implement durable
deduplication. The separate Ma’at journal adapter can retain one advisory per
day; see `docs/stacklab/pantheon-pt/canon/MAAT_DISK_GROWTH_ALERT_V1.md`.
