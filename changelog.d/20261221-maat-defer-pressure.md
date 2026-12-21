### Fixed

- `sirsi maat should-defer` now reports elevated local memory pressure and exits 97 when no reservation is present, instead of panicking in its text output. JSON output and reservation-based decisions retain their existing behavior.
