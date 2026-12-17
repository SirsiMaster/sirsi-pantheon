### Fixed
- The router supervisor no longer counts a one-pass lane's ledger tasks as idle-with-work, so it stops waking a lane whose worker never starts them (follow-up to #1661). The stored lane state, boards and the completion gate still show the full ledger.
