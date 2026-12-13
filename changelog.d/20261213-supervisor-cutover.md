## Fixed

- After router store cutover, keep supervisor passes on the authoritative store instead of reimporting frozen legacy files or issuing an unreceipted remote migration.
- Timestamp synthetic diagnostic observations after request setup in the pagination fixture, without changing the production freshness limit.
