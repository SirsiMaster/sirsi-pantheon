### Fixed
- A new inbox item, or a task added by someone else, no longer restarts a running worker's stall clock. Before, every message sent to a stuck worker could keep it alive longer. Only the worker's own queue actions restart it.
