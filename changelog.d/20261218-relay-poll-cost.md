### Fixed
- **Relay: one lane's directory event no longer rescans every lane's `req/`.** The relay's kqueue wake reported only "something changed", so each event (an arrival, or the relay's own rename of a request into `inflight/`) triggered a full discovery pass that opened every lane's `req/`. On the M1 that was about 13 opens per second per lane against a designed backstop of 6.7 per second. The waker now names the keys that fired and an event rescans only those lanes. A full pass over all lanes still runs at least once per poll (150 ms), so a missed event still costs at most one poll. `SIRSI_SPOOL_WAKE=0` (pure polling) is unchanged. Test: `internal/routerstore/spoolwake_scanrate_test.go`.

Refs: docs/ROUTER_M1_SPOOL_WAKE.md, PANTHEON_RULES A35
