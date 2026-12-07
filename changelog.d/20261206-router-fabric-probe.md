### Added

- **router: `sirsi router probe floor|echo|run`, the measurement probe for M0 tests T1-T3.** `floor` times N sequential authenticated reads in-process and reports the carrier; `echo` serves the new non-model lane `ra-probe` (answers and closes `probe:<run>:<seq>` items only); `run` sends sequential or burst probes (burst capped at 40), reports p50/p95/max, loss, duplicates and send rate on the sender's own clock, closes everything it created, and exits non-zero on loss or duplicates. Pre-registered plan: `docs/ROUTER_M0_BASELINE.md`.

Refs: ADR-063, A35
