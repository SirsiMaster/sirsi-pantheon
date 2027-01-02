# Recovering retired thread continuations

A retirement receipt preserves the exact prior thread payload when the service
closes a thread through the receipt-aware retirement path. It is private
operational data. A receipt is not proof that a downstream consumer completed
work, or that the installed service has this feature.

Use a private directory owned by the current user (mode 0700) for publications.
Once the service operator has prepared its discovery index, run one page with
`sirsi thread recover-receipts --agent AGENT --directory /absolute/private/path
--limit 32`. The limit is 1–64 closed rows, not necessarily receipts. Output is
JSON and includes `scanned`, `checked` and `next`. Repeat with `--after NEXT`
until `next` is empty. Start later passes with an empty cursor: a concurrent
insertion can sort before a cursor already read. The pass is not a snapshot.
On any error, including an unknown response, repeat the input cursor; completed
publications use a deterministic name and are checked before acknowledgment.
An oversized row is returned for examination rather than silently skipped.

The index is absent by default. An operator may prepare it using the new
service's explicit `--prepare-retirement-index` option at a coordinated service
boundary; this is never done by a scan. PostgreSQL uses `CREATE INDEX
CONCURRENTLY` and needs DDL authority; an invalid leftover index causes a loud
refusal and requires operator reconciliation. SQLite index creation can block
writers, so first qualify a non-disruptive window. The same additive index may
be prepared ahead of the service by the authorized database maintainer. Neither
preparation nor this document authorizes touching a live store now.

A known receipt can be published or re-published with `sirsi thread
publish-receipt --thread THREAD --directory /absolute/private/path`. The file
is synced before acknowledgment. Repeating the command checks identical bytes;
if the local copy is missing, it can be recreated from the retained original.
The automatic page skips acknowledged receipts: it does not recheck availability
of an earlier publication or attest consumer completion.

Receipt-bearing terminal rows, whether acknowledged or not, are excluded from
ordinary pruning. The exact original remains in the authoritative store. There
is no automatic expiry or supported permanent deletion of a receipt in this
version: retention is unbounded and operators must account for growth. The
local publication and authoritative row have distinct custody; a successful
local sync is not evidence of backup, replication, or downstream acceptance.
Do not remove the authoritative receipt or rely on an older service's pruning
until a separately reviewed, fenced custody-release protocol is available.
Ordinary terminal rows without a receipt retain their existing cleanup policy.

## Writer migration

The compatible service accepts legacy writes by default. After the service and
all current writers are upgraded and the operator has verified that no older
whole-row, direct-store, or legacy JSON file writers remain, the service may be
started with `--require-fenced-thread-writes`. This explicit cutover refuses
legacy batch writes, unfenced single-row upserts, old resume RPCs and legacy
imports. Complete any required initial import first. Current registration,
snapshot-fenced updates, and the new snapshot-fenced resume remain available.
The switch governs served RPCs only; it cannot fence an old process writing a
local database or JSON file directly. Do not enable it while any required old
writer remains. Old services reject new versioned writers. A rollback to an old
service requires separate protection of retained receipts and pruning, and must
not be inferred safe from this switch.

The snapshot-fenced resume retains the existing resume result contract: if the
service commits a resume but the response is lost, the caller receives an error
and must inspect the thread before retrying. This change does not create a
separate durable resume-delivery receipt or prove that the returned continuation
reached the caller.

### Legacy file observations

A file-mode stray sweep records the exact JSON bytes of the observed thread
object in `receipt.before` and labels the receipt `legacy-file`. Its snapshot
digest checks those bytes; it is not a server attestation, a file lock, or a
cross-process compare-and-swap. Legacy whole-file writers can still race until
an operator completes the writer cutover. The existing file-replacement and
crash-durability guarantees are unchanged.

The surrounding registry and imported row preserve unknown fields as decoded
JSON values; their whitespace and object-key ordering can change. The exact
receipt bytes cover the original thread object, not the entire registry file.
If replacing a known nested field could discard data unknown to this binary,
the save refuses instead. Already-created malformed receipts without an
observation are not silently repaired: their missing original fields cannot be
reconstructed, and recovery reports the error for manual reconciliation.
Ambiguous case variants of known thread keys are refused during rewrite, and
an unreadable or ambiguous legacy registry is reported as an import error
rather than silently treated as an empty store. Exact duplicate JSON object
keys anywhere in the file, including nested objects and escaped key spellings,
are rejected before a file sweep or import. Correct such a file only after
preserving and reconciling its original contents. A file-mode save preserves
an existing regular file's owner, group and ordinary permission bits. If the
replacement cannot retain that owner and group, the save refuses; new files
use mode 0600. A symlink or non-regular registry file observed at the check is
refused. The save also refuses an existing file or a replacement with an
extended ACL, or when the platform cannot establish that an ACL is absent;
Darwin builds without cgo call the system `fgetattrlist` interface on a retained
descriptor through a Go toolchain bridge. Probe errors and ambiguous results
refuse the save. The staged file is checked before writing registry data and
again after the write and permission change. The save also refuses visible
extended attributes, unavailable attribute listing, or special mode bits
instead of silently discarding them. These conservative refusals are not a
metadata migration; a filesystem or policy may hide attributes from the
caller, and mode/owner/group do not establish equivalent access under other
security mechanisms. The existing file-mode race remains:
these checks do not fence a concurrent writer or guarantee the target is
unchanged before rename. The file replacement is not fsynced.
