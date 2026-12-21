# Router restart subprocess fixture

This isolated experiment models controller death, not Pantheon dispatch or an
installed router. The controller spawns a supervisor with no inherited pipes.
The supervisor itself starts and waits for a fixed synthetic worker, retains the
last 1,024 output bytes in memory, and writes a mode-0600 JSON result in a
caller-provided private test directory. The worker waits for a fixture marker,
then exits 7. It has no provision for launching real jobs. Tests build a
standalone executable in a fresh private temporary directory, check worker
parentage, kill only their controller while the worker waits, release the worker,
and check its parent PID, exit, tail, and result mode.

Run using Ma'at local CPU admission:
```sh
~/.local/bin/sirsi-maat-run --scope local --work router-supervisor-fixture --timeout 180 -- /usr/bin/env GOMAXPROCS=1 go test -race -count=1 -v ./experiments/router-supervisor
```

This is a narrow process-lifetime observation, not a production design or
claim of durable admission fencing or crash safety. Remaining work includes:

* Supervisor death, host shutdown, signals, process-group termination and worker
  descendants: no recovery or orphan cleanup protocol exists.
* Result publication: a directly created file may be partial, lost, or left
  unwritten; there is no atomic durable commit, fsync, deduplication,
  reconciliation, authenticated consumer, or exactly-once delivery.
* Trust/privacy: fixture paths and same-user processes are trusted; no ownership,
  symlink, access, provenance, secret-redaction, retention or hostile-user
  protection is provided. Output may contain sensitive bytes.
* Handshake: marker files are test coordination, not an authenticated,
  durable acknowledgment that a controller can recover or adopt. Startup and
  controller/supervisor crash windows remain unresolved.
* Existing dispatch admission, leases, ownership, fencing and resource lifecycle
  are not integrated; a restart could duplicate work or lose the existing
  admission. No routeroutcome or live runtime is touched.
* The bounded tail is bytes, not necessarily UTF-8; JSON encoding can replace
  invalid bytes. Exit-by-signal and spawn/publication failures are not represented
  as a complete durable result.
