## Fixed

- Prevent remote router imports from overwriting existing messages, acknowledgments, results, or leases with stale snapshots. Existing differing items are reported as conflicts; identical replays are counted as unchanged. Remote imports require the operator bootstrap credential and record each item outcome atomically; older servers reject the guarded import protocol before mutation. Local legacy-file migration retains its existing update behavior and requires an appropriate offline or exclusive authority boundary.
- Refuse ambiguous legacy send identifier collisions instead of overwriting or duplicating a message; callers must reconcile the prior send before retrying.
