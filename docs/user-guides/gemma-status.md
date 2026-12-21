# Check the local Gemma service

Run `sirsi gemma status` to inspect the local broker's quarantine marker and,
when no marker exists, its saved and default local endpoints. A marker does not
prove that a process has stopped. An HTTP 200 response from `/v1/models` does
not establish the process identity, model identity or inference readiness. An
unreadable or invalid marker is reported as unknown and prevents endpoint
probing. Endpoint checks use loopback only and do not follow redirects.
The command never restores the service or synchronizes a PID file.

The existing `sirsi gemma serve --status` uses the same observations, but keeps
its prior best-effort broker PID-file synchronization after an endpoint responds.
Add `--json` to either command for machine-readable observations. JSON from
`serve --status` replaces the previously unstructured output under that flag;
the human-readable wording also describes observations rather than declaring
the service warm. `no_http_200` includes both non-200 responses and connection
failures; the candidate scope does not assert that every candidate was contacted.

`status` is a subcommand. To send it as the start of a prompt, use the separator:
`sirsi gemma -- status` or `sirsi gemma --task draft -- status update`.
