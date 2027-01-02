# Read known failures through MCP

The read-only `maat_known_failures` tool returns the installed known-failure
catalog and its digest by default. Use `mode: "match"` with `text` to obtain an
array of recognized entries, or an empty array when no entry matches. Match input
is not echoed in the result. The tool never records a proposal, changes the
catalog, or applies a fix. A match is a recognition hint, not proof of cause.
An unavailable catalog or invalid request is reported as an error.
