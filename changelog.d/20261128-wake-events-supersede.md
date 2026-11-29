### Fixed
- Pending wake-event backlog no longer grows without bound. Wakes are minted by triggers on many transitions but only
  left `pending` when the supervisor leased them, so items closed or acknowledged by their recipient (and tasks
  completed or withdrawn) stranded their wakes forever (tens of thousands of rows on the service). The periodic
  `ReconcileOperationalState` pass now relabels, per agent and at most 5000 rows per kind per pass, pending wakes whose
  source item is closed/completed/dead_letter or acked, whose source task is done/withdrawn/canceled, and all but the
  newest pending lane wake, to the new status `superseded` (`ack_ref` = `superseded:source-closed|source-acked|
  source-done|coalesced`). Rows are never deleted and leased rows are never touched. New reconcile counter
  `wake_events_superseded`. No schema migration, no trigger change.

Refs: ADR-057, ADR-062, task wake-events-pending-backlog-20261128
