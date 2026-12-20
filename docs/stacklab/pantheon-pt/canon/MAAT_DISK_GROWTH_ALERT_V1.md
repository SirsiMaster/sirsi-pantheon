# Ma’at disk-growth advisory v1

`internal/maat/disk_growth_alert.go` owns the advisory decision;
`cmd/sirsi/diskgrowth.go --record-alert` is an explicit opt-in producer.
The report-only comparison remains the default. A valid observation that meets or exceeds the threshold
may create one local `disk growth threshold` decision for a root/scope/day and
threshold key. The first recorded observation wins; a later observation with the
same key returns that retained advisory and does not claim its newer measurements
were recorded. A different threshold or scope has a different key.

The typed payload `sirsi.maat.disk-growth-alert.v1` records the daily key,
SHA-256 hashes of the two supplied snapshots and complete report, observation
times, allocated-byte measurements, rate, threshold, depth and excluded count.
It does not copy root paths or excluded names into the journal. The hashes are
correlation evidence, not authentication: a user can supply edited snapshots.
The record is an estimate for review, not proof of current disk state, alert
delivery to a person, reclaimable bytes, consent or deletion authority.

On supported Unix platforms, cooperating journal writers take Ma’at's existing
mutation lock. The advisory path retains and verifies the parent and journal
file descriptors, creates missing owned directories while checking directory
sync calls, binds the
prepared parent to the later lock and resolves intermediate system aliases,
refuses symlinked/non-private journal files, validates all
retained records and a newline-terminated tail, and syncs the journal and parent
before reporting a newly written or previously retained advisory. Crash and
power-loss behavior still depends on platform and filesystem sync semantics. A write,
sync, close or output error can leave an unknown outcome; inspect the same
journal before retry. Strict malformed/oversized history is preserved and
refused, not repaired automatically. Other generic writers do not enforce this
new daily namespace, so cross-kind or duplicate evidence is detected and refused
on the next advisory attempt rather than claimed impossible. This is not a
defense against a malicious same-user process modifying retained file contents.
Windows recording
is refused until a qualified interprocess lock exists.

`internal/maat/casebook` projects the typed advisory as an open assessment;
no executable repair is supplied. CLI output with `--record-alert` includes the
current comparison and recording status, plus the first retained redacted
advisory when one exists. The ordinary comparison output includes the root and
exclusions and is not itself redacted. No OS toast, scheduled scan, automatic
notification delivery, or file cleanup is performed by this component.

The casebook CLI and MCP tool read the same typed advisory; the dashboard and
native case detail display its versioned measurements and evidence. A browser
cannot represent every 64-bit integer exactly, so it directs the user to the
CLI receipt instead of presenting rounded measurements. Unknown or malformed
native advisory shapes remain visible as unavailable without hiding other cases.
These are source-level surfaces, not proof of an installed version or delivery.

Replacement implementations must preserve first-wins deduplication, strict
history/readback behavior, privacy and the unknown-outcome boundary. Remaining
work includes scheduled collection, product notification delivery, TUI projection,
retention, signed publication and installed proof.
