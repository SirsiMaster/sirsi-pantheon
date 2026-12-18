- **docs(router): spool wake rerun on v0.24.187.** W2 (M1 to M5 round trip) now passes: p50 646.5 ms against a 650 ms line, and p95 down from 2436 to 1440 ms after the multi-instance `Wait` recheck (#1664). W1 on the restarted relays: Studio passes p95 and misses its p50 line by 0.5 ms. The M1 misses both lines, and its tail tracks host load (117 ms at load 8, 417 ms at load 21), not the relay image. Refs: docs/ROUTER_M1_SPOOL_WAKE.md, ADR-062.

Closes ledger task ra-spool-wake-on-arrival-20261210.
