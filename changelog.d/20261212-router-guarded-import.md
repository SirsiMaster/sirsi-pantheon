## Fixed

- Prevent remote router imports from overwriting existing messages, acknowledgments, results, or leases with stale snapshots. Existing differing items are reported as conflicts; identical replays are counted as unchanged. Older servers reject the guarded import protocol before mutation. Local legacy-file migration retains its existing update behavior.
- Avoid overwriting an existing router message when two legacy sends generate the same identifier.
