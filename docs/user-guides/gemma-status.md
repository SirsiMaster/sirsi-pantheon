# Check the local Gemma service

Run `sirsi gemma status` to inspect the local SNE service. The existing
`sirsi gemma serve --status` command provides the same check. If the service is
quarantined, the check reports that state; it does not restore the service.
Status describes the local service, not the health of every model or host.
Add `--json` for a machine-readable state and, when available, its local
endpoint or quarantine path. The warm-status check also synchronizes the
existing local broker PID file.
