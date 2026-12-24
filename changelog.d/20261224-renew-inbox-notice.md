### Added
- `sirsi router task renew` now says when the agent has open inbox items (count, newest item, and the pull command), so a worker that is waiting for an answer sees it. With `--json` it is an `inbox` field. An empty or unreadable inbox prints nothing and never fails the renew.
