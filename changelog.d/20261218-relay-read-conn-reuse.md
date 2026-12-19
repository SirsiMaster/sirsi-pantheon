### Changed — spool relay reuses connections for pure reads (`ra/relay-read-conn-reuse`)

The relay dialed fresh (DNS+TCP+TLS) for every forward, 31–43 ms of each call
(measured 2026-12-18 on M1, Studio, M5). Pure reads that return promptly now go
through a second, pooled client built by the same constructor path (same proxy,
same TLS pin, same redirect refusal; a malformed pin still refuses to start).
Mutations, `Wait` and `MaatRead` keep the fresh-dial client unchanged (rs-30).

Dead versus slow. The service accepts each signed nonce once and the relay cannot
re-sign, so a read is never resent after a timeout: a slow service has the request.
- Dead connections are found by HTTP/2 health pings (`SendPingTimeout`/`PingTimeout`
  2 s each, about 4 s to detect), not a short header wait. The pooled client keeps the
  fresh client's 20 s header wait, so a slow read behaves as it does today.
- A pooled read that fails on a lost connection (reset, closed, ping timeout) is
  retried once on the fresh client. Header/client timeouts are not retried.
- If that retry returns 401 (or fails), the first copy may have been received, so the
  lane gets the read-failed response (502, outcome unknown) and retries with a new
  signature. A 401 on the first attempt passes through unchanged.
- Idle connections are also dropped when the wall clock moved more than 5 s (or
  backwards) since the last pooled use; idle timeout 5 s, at most 4 idle per host.
  A non-HTTP/2 connection has no pings and relies on this rule alone.
- The pooled attempt and its retry share one client-timeout deadline. A dial-phase
  failure still takes the existing rs-30 re-dial, which is bounded by the fresh
  client's own timeout, so the worst case is not a hard 25 s overall.

`LedgerSchemaVersion` moved to the pure reads (a read-only constant: Postgres returns
the version verified at open, SQLite reads `PRAGMA user_version` on a `mode=ro`
handle), so `router probe floor` measures the pooled path. Side effect: during a
service outage it now fails at once (503, not queued) instead of being queued.

`SIRSI_RELAY_REUSE=0` in the relay's environment restores fresh dials for everything
(read once at start).

Refs: rs-30 (#742), ADR-062.
