# Router M0 baseline: pre-registered tests

Owner: Ra. Registered 2026-12-06, before any T1-T3 run. Results are appended below the line; the tests above it do not change after a run.

**Amendment 2026-12-06, before any run:** the router caps new items at 30 per sender→recipient pair per hour (`MaxSendsPerPairPerWindow`). T2 is therefore n=25 and T3 a burst of 25, run in separate clock hours; the pass lines are unchanged.

The ADR-063 charter wants M0 to measure each carrier before any tuning. T4 (task created to first claim) and T5 (tokens per task) are already measured or decided (see task `ra-m0-fabric-baseline`). This file covers T1-T3, the two-host measurements.

## Method rules

- **Clock.** Every latency is measured on ONE clock, the sender's, as a round trip. No cross-host timestamp subtraction, because the Macs' clocks are not disciplined against each other.
- **Probe lane.** The probe lane is `ra-probe`: a declared, non-model lane (wake mechanism `none`) so a probe never spawns a model session.
- **Inbox cap.** A probe never leaves an item open. The probe lane's unacked count stays under the router warn line (50), so bursts are capped at 40.
- **Reporting.** Every result reports n, p50, p95 and max, plus loss and duplicate counts, the router revision and the host names.

## T1: carrier floor per host

- **Hypothesis:** a no-op authenticated router read costs the HTTPS round trip to Cloud Run. The relay carrier (`spool://`, ~150 ms poll) adds no more than one poll interval.
- **Metric:** in-process latency of 50 sequential authenticated no-op reads per carrier, timed inside the Go process so CLI start-up is excluded. Carriers:
  - M1 direct HTTPS;
  - the M1 relay;
  - the M5 relay;
  - the Studio relay.
- **Pass line:**
  - every read succeeds (0 errors);
  - relay p50 minus direct p50 is at most 200 ms on the same host.
- **Negative control:** a read with a deliberately invalid token must fail (401). This proves the timed path really reaches the authenticated service and doesn't stop at a local cache.

## T2: cross-host delivery round trip

- **Hypothesis:** M1 send → M5 `wait` wakes (under 250 ms per the wait contract) → M5 responds → M1 sees the reply. The round trip has a p50 of at most 1.5 s.
- **Metric:** 25 sequential ping-pongs, `probe run` on the M1 and `probe echo` on the M5. Round trip on the M1 clock.
- **Pass line:**
  - loss = 0 and duplicate replies = 0;
  - 0 probe items left open afterwards;
  - p50 of at most 1.5 s.
- **Negative control:** run with NO echo running. Every ping must time out, and `probe run` must exit non-zero. This proves the reply comes from the far host and the probe isn't answering itself.

## T3: burst throughput

- **Hypothesis:** the store absorbs a 25-item burst without loss or duplicates. The drain is bounded by the echo's serial respond loop, not by the store.
- **Metric:** 25 sends issued back to back from the M1 to the M5 echo. Record:
  - send rate (items/s);
  - time until the last reply arrives;
  - loss and duplicates.
- **Pass line:** loss = 0, duplicates = 0, 0 probe items left open.
- **Negative control:** the same as T2.

## How to run

The instrument is `sirsi router probe` (guide: `docs/user-guides/router-probe.md`). Each result line below the `---` records the router revision and host names.

```sh
# T1, once per host and carrier (the carrier follows SIRSI_ROUTER_URL)
sirsi router probe floor --count 50 --json
SIRSI_ROUTER_TOKEN=invalid sirsi router probe floor --count 5   # negative control: must fail

# T2: far host (M5) first, then near host (M1)
sirsi router probe echo --agent ra-probe --idle-timeout 120s
sirsi router probe run --from ra-probe-src --to ra-probe --count 25 --json
# T2 negative control: same `run` with no echo running; must exit non-zero

# T3
sirsi router probe run --from ra-probe-src --to ra-probe --count 25 --burst --json
```

---

## Results

All runs used router revision `sirsi-router-s-3963444d`, deployed from `0bbc6ad8`. The probe binary was built from `0bbc6ad8` and the Macs' registry snapshots were synced to `0bbc6ad8`. The hosts are M1 (`M1.local`), M5 (`Mac`) and Studio (`M5-Studio`). Ra ran everything on 2026-12-07.

### T1: carrier floor (02:24Z): FAIL on M1 and Studio, mixed on M5

The relay carrier was measured with `sirsi router probe floor --count 50`, which times authenticated `LedgerSchemaVersion` reads in-process:

| host | carrier | n | errors | p50 | p95 | max |
|---|---|---|---|---|---|---|
| M1 | `spool:///var/sirsipantheon/relay` | 50 | 0 | 306.1 ms | 309.2 ms | 456.3 ms |
| M5 | `spool:///Users/thekryptodragon/.sirsi/relay` | 50 | 0 | 153.5 ms | 305.7 ms | 305.8 ms |
| Studio | `spool:///private/var/sirsipantheon/relay` | 50 | 0 | 305.8 ms | 306.6 ms | 306.7 ms |

**Direct carrier, deviation from the plan.** The plan called for the same authenticated read over direct HTTPS. Ra does not handle bearer tokens, so that run was replaced by 20 unauthenticated `curl` round trips per host to the same Cloud Run service (`/healthz`, HTTP 404). Each round trip opened a fresh TLS connection, so the figures are an upper bound on the network floor, but they are **not** the planned metric:

| host | n | p50 | p95 | max |
|---|---|---|---|---|
| M1 | 20 | 43.3 ms | 50.9 ms | 51.3 ms |
| M5 | 20 | 45.5 ms | 52.9 ms | 58.7 ms |
| Studio | 20 | 42.5 ms | 47.3 ms | 49.1 ms |

**Against the pass line.** The line is "relay p50 minus direct p50 is at most 200 ms":

| host | relay p50 − direct p50 | verdict |
|---|---|---|
| M1 | 263 ms | **FAIL** |
| Studio | 263 ms | **FAIL** |
| M5 | 108 ms | pass at p50, but its p95 is 306 ms |

**Reading.** Relay latencies sit on multiples of the spool relay's 150 ms poll interval: 153, 306 and 456 ms. The carrier floor is the poll, not the network. A relay hop costs one or two poll periods on top of a roughly 45 ms HTTPS round trip. That makes the spool poll the measured wall for M1. The earlier decision to keep the 150 ms poll ("unless a baseline shows hop latency matters") is now reopened.

**Negative control.** It was not run in its planned form: an invalid token on the direct carrier needs a token-bearing direct run. It remains open.

### T2: cross-host round trip (02:27Z): PASS

The M5 ran `probe echo --agent ra-probe`. The M1 ran `probe run --from ra-probe-src --to ra-probe --count 25` (run `mxcngosf`). Every round trip was timed on the M1 clock.

| sent | received | loss | dup | left open | p50 | p95 | max |
|---|---|---|---|---|---|---|---|
| 25 | 25 | 0 | 0 | 0 | **1301.9 ms** | 3103.0 ms | 3532.1 ms |

- **Pass lines.** Loss 0, duplicates 0 and 0 left open all hold. p50 1.30 s is at most 1.5 s. **PASS.**
- **Negative control (02:26Z, run `mxcnfagi`).** It ran with no echo, `--count 2`: loss 2, non-zero exit. **PASS.** It left its 2 requests open (`leftover_open=2`): the sender may not close an item addressed to the probe lane. Ra closed both as the recipient. The probe's cleanup is fixed in this same change.
- **Reading.** The round trip crosses four relay hops (M1 send, M5 wait, M5 respond, M1 poll). Its p50 is about 4.3 × the T1 relay p50, which fits the spool poll dominating here too.

### T3: burst (03:21Z): PASS

The M5 ran `probe echo --agent ra-probe`. The M1 ran `probe run --from ra-probe-src --to ra-probe --count 25 --burst --timeout 30s` (run `mxcpeqos`). Every round trip was timed on the M1 clock.

| sent | received | loss | dup | left open | send rate | last reply after | p50 | p95 | max |
|---|---|---|---|---|---|---|---|---|---|
| 25 | 25 | 0 | 0 | 0 | 1.58 items/s | 33.45 s | 13083.9 ms | 16582.7 ms | 17212.9 ms |

- **Pass lines.** Loss 0, duplicates 0 and 0 left open all hold. **PASS.** Both inboxes (`ra-probe`, `ra-probe-src`) were confirmed empty afterwards.
- **Hypothesis not supported.** The plan predicted the drain would be bounded by the echo's serial respond loop. It was bounded by the *send* side instead. The burst issued only 1.58 sends/s, about 630 ms per send, which is two spool polls on the M1 relay. Most of the 33 s drain is the M1 relay serialising the sends, not the store or the echo.
- **Send cap.** T3 started 54 minutes after T2 but in a different clock hour, and it hit no send errors. That fits a per-clock-hour window, as the amendment assumed.

### Summary: the M0 wall

| test | verdict | what limited it |
|---|---|---|
| T1 | FAIL (M1, Studio) | spool relay poll, 150 ms steps, on top of a ~45 ms HTTPS round trip |
| T2 | PASS | four relay hops, p50 1.30 s |
| T3 | PASS (no loss or duplicates) | sender-side relay serialisation, ~630 ms per send |

All three point to the same carrier: the spool relay's 150 ms poll. Replacing that poll with notify-on-arrival is the first M1 target. It is measured, not assumed, and has its own pre-registered test.
