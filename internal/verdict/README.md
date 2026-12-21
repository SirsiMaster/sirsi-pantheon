# internal/verdict: cleanup verdicts

ADR-121 is proposed. The interim guard treats all learned go weights as advisory:
actor names, repeated votes and router prose are not authenticated decisions.
`Weigh` returns `ask` for learned grants, even above the historical confidence
threshold. It still returns `nogo` for the safety floor, never list, and matching
recorded refusals. It cannot currently return `go` or `defer` from learned data.
The score remains in the existing API as historical data, not authorization.

`Record` rejects owner-named go records (case and surrounding whitespace are
ignored); lane go observations can still be stored but never authorize cleanup.
A no-go can be recorded without a reference and cannot be reversed by an
unverified go. Legacy no-go weight, last no-go, and owner-no-go all count as
refusals, including in mixed aggregates. Matching checks the candidate and its
resolved spelling, ancestors and descendants, case-insensitively. It cannot
identify every possible alias of a previously recorded path. Historical
refusals erased by earlier reversals cannot be reconstructed from aggregates.
No store migration or deletion is performed. A trustworthy authenticated
source, identity binding, deduplication, ordering and migration are future work.

The fixed floor checks protected paths, personal folders, never paths, recent
writes, git and open handles. `Probe` injects host reads. This package never
executes cleanup. Store files stay local. See the user guide for commands.
