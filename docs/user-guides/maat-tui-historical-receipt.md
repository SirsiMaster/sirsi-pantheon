# Inspect a historical Ma'at receipt in the console

In Activity, switch to Ma'at with `m` and open a case with Enter. If the case
contains an exact retained preflight reference, press `h` to read its historical
receipt. The reader does not wait for a busy store lock; retry if the store is busy.
Individual filesystem calls can still block. The console uses the same running Sirsi executable and verifies the
receipt and its relationship to the selected case. A missing, busy, malformed or
unverifiable receipt is reported as unavailable; the original case remains.

The result is historical. Its decision and registry relationship do not
authorize an action or replace a fresh assessment. This read never repairs a
store or recovers a receipt. Up and down scroll the detail; Enter closes it.
Receipt reads are canceled when you leave or change the current view.

The detail includes the retained scope, guard evaluations, incident identities,
measured checks and recovery guidance. Local receipt text is escaped for the
terminal. If the case lacks a typed store reference, or uses legacy custody without a
store UUID, the view says case-to-store custody is unverified even when the
receipt digest matches.

For a command-line read that also avoids waiting on store locks, use
`sirsi maat failure-memory receipt --sha256 <digest> --no-wait --json`.
The option cannot be combined with receipt recovery. The ordinary command
without `--no-wait` retains its existing behavior.
