### Fixed

- Route `sirsi gemma status` to a read-only local status check instead of treating `status` as an inference prompt. Status output distinguishes marker and endpoint observations without claiming model readiness; `serve --status --json` now emits structured JSON.
