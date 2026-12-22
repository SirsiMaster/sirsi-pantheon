### Fixed
- **thread:** `sirsi thread register --surface claude-code` from the Claude desktop app no longer fails with "no durable claude-code runtime found within 16 ancestors". The anchor resolver knew `claude` but sent `claude-code` to its default branch, which never matches; `claude-code` now resolves exactly like `claude`.

Refs: PANTHEON_RULES A27 (registration), A35 (check scoped to its claim)
