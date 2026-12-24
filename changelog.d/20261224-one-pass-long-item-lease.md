### Fixed
- One-pass workers are no longer stopped by the 30-minute stall rule in the middle of a long item: their prompt now has them hold one leased ledger task for an item that needs more than 20 minutes, and commit and push early.
