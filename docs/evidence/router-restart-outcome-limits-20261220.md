# Router restart outcome: limited correction

An adopted consumer has no wait handle or captured output in the replacement
controller. Its disappearance is not proof of a successful exit. The wake loop
now reports `exit_unknown`; the informer logs the same limitation. Existing
admission and progress/backoff decisions are unchanged.

This is not restart-outcome recovery. A controller can die after launching and
before publishing its PID marker; either dispatcher can then admit a duplicate.
An adopted process's exit code, output, provider failure, and publication status
remain unavailable. The marker can be cleared after a process disappears, and
the unknown observation is not a durable, idempotently consumed result. A
heartbeat is not proof of work. No safe recovery procedure for all these cases
is supplied by this change.

The remaining implementation needs a shared per-agent admission protocol with
a supervisor that survives controller death, launch fencing, bounded output and
exit capture, durable generation-bound result publication and idempotent
consumption, explicit reconciliation of uncertain publication and supervisor
loss, and owned-process termination. It needs isolated multi-process tests of
both dispatchers and each crash boundary, including privacy and stale generation
checks. The separate outcome-store and synthetic-supervisor prototypes are not
integrated into the runtime and are not a completed solution.
