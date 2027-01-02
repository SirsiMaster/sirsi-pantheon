### Fixed
- Source candidate: thread registry lifecycle saves compare the observed owner and complete row before replacing existing data, and use insert-only for newly observed IDs. A stale current writer must reload rather than overwrite a newer row; older unversioned writers remain a documented mixed-version risk.
- Retain snapshot-bound retirement receipts, support explicit idempotent file publication and acknowledgment, and preserve eligible superseded suspended continuations. Mixed-version and recovery-discovery limits remain under review.
