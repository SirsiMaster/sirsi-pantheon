# Router restart outcome: limited correction

An adopted consumer has no wait handle or captured output in the replacement
controller. Its disappearance is not proof of a successful exit. The wake loop
now reports `exit_unknown`; the informer logs the same limitation. Both
dispatchers apply bounded uncertainty backoff without counting an unknown exit
as a fruitless run. Observed durable action still resets prior failure counts.
While the wake loop remains active, it publishes the report before its own
replacement or retirement; a transient publication failure holds both until a
subsequent heartbeat succeeds. Cancellation, process death, or a terminal
observer registration error can end the loop without publication. An existing
durable provider quota remains the higher-priority lane report and dispatch gate.
The lane also publishes the time an adopted exit was observed as a separate
fact; a quota transition cannot erase it in that controller's heartbeat. It
does not contain or recover an exit status, and is not an outcome ledger. An
older binary rewriting the same typed thread payload can drop the newer field.
This is a wake-loop-local publication barrier: a separately running informer
has its own scoring and admission and does not wait for that heartbeat. The
backoff counters are process-local and reset on controller restart.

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
