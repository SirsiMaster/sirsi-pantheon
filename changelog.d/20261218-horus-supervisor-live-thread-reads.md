### Fixed

- **Horus supervisor relay traffic cut** (follow-up to #1668). Measured on the M1 after v0.24.188: `horus supervise` still pulled about 69 MB/min through the relay, dominated by four whole-thread-history reads per tick (10.09 MB each) and one whole-task-ledger read (21.60 MB, `ListTasks("")`, from the lane-escalation pass's `ledger.Build`). Now: the supervisor re-registers its own pinned thread from its own row (`RegisterOwnThread`, no `ListThreads`); `ledger.Build`, the escalation thread count, lane ping/doctor/ops and the thread-quarantine snapshot read the live (non-terminal) registry, which is all they ever used; and the resident loop runs the escalation pass every 10 minutes instead of every 60 s (`supervise --once` still runs it every call). No new Store method, so no service deploy is required. The `ListTasks` bound is by cadence; a server-side open-tasks filter would cut it further and would need the cloud service deployed first.

Refs: #1668, ADR-062
