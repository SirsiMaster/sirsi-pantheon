# Router M0 baseline: pre-registered tests

Owner: Ra. Registered 2026-12-06, before any T1-T3 run. Results are appended below the line; the tests above it do not change after a run.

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
- **Metric:** 50 sequential ping-pongs, `probe run` on the M1 and `probe echo` on the M5. Round trip on the M1 clock.
- **Pass line:**
  - loss = 0 and duplicate replies = 0;
  - 0 probe items left open afterwards;
  - p50 of at most 1.5 s.
- **Negative control:** run with NO echo running. Every ping must time out, and `probe run` must exit non-zero. This proves the reply comes from the far host and the probe isn't answering itself.

## T3: burst throughput

- **Hypothesis:** the store absorbs a 40-item burst without loss or duplicates. The drain is bounded by the echo's serial respond loop, not by the store.
- **Metric:** 40 sends issued back to back from the M1 to the M5 echo. Record:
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
sirsi router probe run --from ra --to ra-probe --count 50 --json
# T2 negative control: same `run` with no echo running; must exit non-zero

# T3
sirsi router probe run --from ra --to ra-probe --count 40 --burst --json
```

Known limit: the router allows 30 new items per sender-recipient pair per hour (`MaxSendsPerPairPerWindow`). A 50-item T2 run is refused at item 31 unless the quota is raised for the run or the run is split across two hours; the probe reports that as `send_errors`, not as loss.

---

## Results

(none yet)
