Retire the separate `codex-finalwishes-web` router lane into the existing
`claude-finalwishes-m5` alias. The task-drain command preserves task status,
history, leases, dependencies, and completion receipts; transferring a row is
not completion. Release promotion and rollback use Cloud Run's versioned
service replacement so a competing service update invalidates the stale
resource version instead of being overwritten. The release train attempts
that version-checked rollback only before publication and suppresses it after
the public tag exists; a published release failure requires explicit
reconciliation. Abrupt publisher or host loss still requires serving-state
readback and operator recovery. Alias task transfer preserves old wake history,
defers rows with a live wake-delivery lease, and creates a successor wake only
when the moved task is currently dispatchable. The transfer RPC is now scoped to
the declared successor; the service's own registry must map the retired alias
to that successor.
