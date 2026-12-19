### Changed — spool relay reuses connections for pure reads (`ra/relay-read-conn-reuse`)

The relay dialed fresh (DNS+TCP+TLS) for every forward, 31–43 ms of each call
(measured 2026-12-18 on M1, Studio, M5). Pure reads that return promptly now go
through a second, pooled client built by the same constructor path (same proxy,
same TLS pin, same redirect refusal; a malformed pin still refuses to start).
Mutations, `Wait` and `MaatRead` keep the fresh-dial client unchanged (rs-30).

Half-open protection for the pool: a wall-clock gap over 5 s (or negative) since
the last pooled use drops idle connections first, idle timeout is 5 s, at most 4
idle per host, and a pooled read that fails at the transport level (5 s header
wait) is retried exactly once on the fresh client. HTTP error statuses are not
retried. `SIRSI_RELAY_REUSE=0` in the relay's environment restores fresh dials
for everything (read once at start).

Refs: rs-30 (#742), ADR-062.
