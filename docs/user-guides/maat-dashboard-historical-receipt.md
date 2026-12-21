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
is not exposed through the tailnet entrance or hosted cloud board. The normal
dashboard casebook has its own existing visibility and is not made private by
this projection. The local request header prevents ordinary cross-origin browser
requests; it is not an authentication credential against other local processes.
