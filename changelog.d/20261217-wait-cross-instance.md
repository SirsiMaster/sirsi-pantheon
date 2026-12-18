### Fixed
- `Wait` on the Postgres-backed cloud router now re-checks the inbox every 250 ms instead of 30 s, because a Send handled by another Cloud Run instance never wakes an in-process waiter. Same-instance wakes are unchanged; SQLite keeps the 30 s safety tick. This was the W2 p95 ~2.4 s tail (task `ra-spool-wake-on-arrival-20261210`).
