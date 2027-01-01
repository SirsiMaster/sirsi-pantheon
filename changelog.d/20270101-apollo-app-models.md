### Fixed

- `sirsi apollo chat` now sends every model the installed Apollo app lists (including its default, Qwen 4) through that app, not only the shared Gemma. Without `--mode` it picks plain where the app lists flash as unavailable. Models listed as not exact are reported as not exact. The native fleet capability gate is unchanged.
