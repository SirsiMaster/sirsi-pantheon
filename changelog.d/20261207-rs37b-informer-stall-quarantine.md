### Fixed

- **router: the informer now applies the wake loop's stall policy and publishes quarantine (rs-37 part B, PR 3 of 6).** A consumer the informer started can no longer hang forever: RunWakeLoop's inline stall-kill was extracted unchanged into one shared `applyConsumerStall` (admission.go) that both call with `wakeLoopConsumerStall` (same threshold, detection, kill, logs; informer logs are prefixed `informer`). An equivalence test against a frozen copy of the old inline code and a guard test keep the two paths from drifting. A fruitless-quarantined informer lane reports its hold in its lane status and router diagnostics without changing session liveness or registering a thread. Status-write failures are logged and retried; lane status is cleared when the informer starts or progress resumes. A process lease excludes concurrent updated informers; a recorded hold is marked historical when the informer is not running. Still experimental and default off.

Refs: ADR-065, A32, A35
