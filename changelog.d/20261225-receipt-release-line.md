### Added

- `SIRSI_ROUTER_RELEASE_LINES` (`owner/repo=branch,...`) on the router service: a `pr:` receipt is also accepted when the merge commit is on the one release line set for that repository. The default branch is checked first; malformed entries are ignored and logged.
