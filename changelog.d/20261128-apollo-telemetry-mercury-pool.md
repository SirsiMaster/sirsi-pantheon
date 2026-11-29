### Fixed
- `apollo telemetry` and the Apollo screens show the installed Apollo app's real decode tokens/second (its newest completed request in `~/.sirsi/apollo/activity.jsonl`) instead of "Awaiting session" when no `session-telemetry.json` exists.
- `doctor`: the Mercury RDMA pool counts per-peer pool daemons (`ai.sirsi.mercury-rdma-pool-*.plist`), not only the survey daemon, and the brief prints a `Mercury  RDMA pool: present|missing` line.
