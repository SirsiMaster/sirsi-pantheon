# Inspect a historical Ma’at receipt in the local dashboard

In Ma’at recorded history, choose **View historical receipt** on a case with a
bound receipt. The dashboard resolves the exact case against the displayed
journal snapshot and reads a privacy-limited projection from the existing local
store. The receipt digest identifies the original retained bytes, not the
redacted projection. Historical results do not establish current health or
authorize an action.

The view withholds free-text scope, measured findings, recovery instructions,
and store identity. A missing, busy, ambiguous, mismatched, legacy or damaged
record is unavailable; inspection does not create a store or recover bytes.
If the history changes while you are viewing it, restart the history query and
inspect again. Reads are bounded cooperatively; an individual filesystem call
can still block.

This receipt endpoint is available on the local workstation dashboard only. It
is not exposed through the tailnet entrance or hosted cloud board. Existing authenticated tailnet access to the casebook and decision history is
unchanged. The receipt request header prevents ordinary cross-origin browser requests; it is not an
authentication credential against other local processes.

Use the local dashboard's recorded history view to browse these records.
Directly opening the casebook or decisions JSON URL in a browser can return 403
because a top-level navigation does not have the dashboard's same-origin fetch
context. Non-browser local clients can request the configured loopback address.
