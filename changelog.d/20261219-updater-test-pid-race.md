- **test: `TestOwnedUpdaterUnconfirmedCleanupReturnsBoundedUnknownAndLeavesReplayDebt` no longer flakes.** The shell fixture creates its PID file before `echo` writes it, so `waitForFile` could return on an empty file and `readPID` failed on `""`. `waitForFile` now waits for non-empty content (every caller reads a PID). Test-only; no production change.

Refs: PANTHEON_RULES.md A17
