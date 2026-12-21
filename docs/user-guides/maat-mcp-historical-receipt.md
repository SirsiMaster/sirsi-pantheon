# Read a historical Ma'at receipt through MCP

The `maat_historical_receipt` tool looks up an existing local failure-memory
preflight by its exact lowercase `receipt_sha256`. Supply only that field; the
tool does not accept a path, initialize a store, repair interrupted writes, or
run a recovery action.

The response is a **privacy-limited projection**, not the complete receipt.
It identifies the original receipt and its action and registry digests, reports
the historical decision and registry relationship, and marks details as
withheld. Free-text scope, findings, recovery instructions and store identity
are not sent to the MCP client. The receipt digest identifies the original
retained bytes; it is not a digest of this projection.

The decision, evaluation time, action and registry digests, and registry
relationship can still reveal timing or link records to one another. An MCP
client receives those fields and may handle them according to that client's
configuration. Withholding free text does not make the projection anonymous.

The decision is historical. Even `pass` with an unchanged registry does not
authorize an action or replace a fresh preflight. A missing, busy, corrupt,
uncommitted or otherwise unverifiable store or receipt returns an error. Lock
acquisition does not wait; filesystem reads are not a hard time guarantee.
The MCP tool uses a ten-second cooperative scan budget and returns a timeout
without a receipt if it expires. A blocked filesystem operation can exceed the
budget, and an especially large history may need local review through the CLI.

For the complete locally retained receipt, use the existing `sirsi maat
failure-memory receipt --sha256 <digest> --json` command under the appropriate
local authority. Sharing its full contents requires a separate privacy and
disclosure decision.
