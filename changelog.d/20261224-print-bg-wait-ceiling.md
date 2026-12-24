### Fixed
- Router workers started with `claude --print` no longer have background subagents stopped a few minutes after the parent's turn ends. Spawned consumers now get `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=7200000` (the two-hour worker limit). A value set in the agent config or the environment is kept.
