# Router M1: spool relay wake-on-arrival

Owner: Ra. Registered 2026-12-10, before any code for this change exists. Results are appended below the line; the tests above it do not change after a run.

## Why

M0 (`docs/ROUTER_M0_BASELINE.md`) found one wall: the spool relay's 150 ms poll. Relay latencies sit on multiples of 150 ms (153, 306, 456 ms) on top of a ~45 ms HTTPS round trip. T1 failed on M1 and Studio by 263 ms against a 200 ms line.

A relay call waits twice on that poll:

1. **Pickup.** The relay scans the spool, then sleeps 150 ms (`Relay.serve`). A request published just after a scan waits up to 150 ms before the relay sees it.
2. **Response.** The client checks for its response file every 150 ms (`spoolTransport.RoundTrip`). A response published just after a check waits up to 150 ms before the client sees it.

## Change under test

Both waits become "wait for a directory change, or 150 ms, whichever comes first":

- On darwin, a kqueue `EVFILT_VNODE` / `NOTE_WRITE` registration (with `EV_CLEAR`) on the watched directory: the spool root and each lane's `req/` for the relay, and the call's own `res/` for the client. Registration happens before the first check, so an event between the check and the wait stays queued and is not lost.
- The 150 ms poll stays as a backstop. A missed or unsupported event can delay a call by at most today's latency, never strand it.
- `SIRSI_SPOOL_WAKE=0` disables the wake and restores pure polling. This is the rollback lever and the negative control.
- Non-darwin builds keep pure polling (ADR-032, Mac-first).
- No new writable endpoint, socket or permission. The watch opens directories the relay and client already read, read-only and without following symlinks.

## Hypothesis

Removing both poll waits brings the relay carrier to within about one HTTPS round trip of direct. Relay p50 falls from 306 ms to under 100 ms on every host, and the 150 ms quantization disappears.

## Tests

### W1: carrier floor per host (repeats M0 T1)

```bash
sirsi router probe floor --count 50 --json
```

Run on M1, M5 and Studio with the new client and the new relay daemon on that host.

**Pass lines:** errors 0, and **relay p50 minus direct p50 is at most 50 ms** on every host. Direct p50 is the M0 figure (M1 43.3, M5 45.5, Studio 42.5 ms) unless re-measured. Relay p95 is at most 150 ms on every host.

### W1-NC: negative control

The same command with `SIRSI_SPOOL_WAKE=0` set for both the relay and the probe client on one host.

**Pass line:** p50 returns to a multiple of about 150 ms (at or above 140 ms). If it does not, the test cannot see the poll and W1 is void.

### W2: cross-host round trip (repeats M0 T2)

The same command as M0 T2: `probe echo` on the M5 and `probe run --count 25` on the M1.

**Pass lines:** loss 0, duplicates 0, 0 left open, and p50 at most 650 ms (half the M0 1.30 s).

### W3: burst (repeats M0 T3)

The same command as M0 T3, with `--burst`.

**Pass lines:** loss 0, duplicates 0, 0 left open. Reported, not gated: send rate, compared with M0's 1.58 items/s.

### Unit tests (CI, before any host run)

- **Arrival wakes the relay.** With the poll interval raised so that only a wake can explain it, a request published to an idle lane is picked up quickly.
- **Arrival wakes the client.** A response file written for a waiting call is seen quickly under the same raised poll.
- **The backstop still works.** With the wake disabled, both sides still complete on the poll.
- **No spin.** Under a steady stream of wakes, relay discovery passes stay bounded. This uses the existing `scans` counter.
- **Late lane.** A lane created after the relay starts is watched and served.
- **Replaced directory.** If a watched directory is deleted and recreated, the stale watch is dropped and the new directory is served.

## Rollout

The relay daemon and the client both ship in the `sirsi` binary, so W1-W3 run after a release that each host installs. SSA owns releases. Until then the change is source-qualified only.

---

## Results

Run 2026-12-16 (ET). The probe client was released v0.24.186 on M1, M5 and Studio. The relay daemons were not restarted by that install: all three had been running since each Mac's reboot on Dec 14, when the installed release was v0.24.184 (inferred from process start times and the install log, not read from the process). v0.24.184 already contains the wake change (#1568), so both sides of the change were live. **Overall: FAIL.** W1 fails on two of three hosts and W2 misses its line by 2 ms. The tests were not rerun to look for a pass.

### W1: carrier floor per host — FAIL

50 calls per host, 0 errors. The direct figure is M0's; it was not re-measured.

| Host | Direct p50 (M0) | Relay p50 | Relay minus direct (line: 50) | Relay p95 (line: 150) | Verdict |
|---|---|---|---|---|---|
| M1 | 43.3 ms | 108.9 ms | 65.6 ms | 166.8 ms | FAIL, both lines |
| M5 | 45.5 ms | 93.5 ms | 48.0 ms | 106.2 ms | PASS |
| Studio | 42.5 ms | 93.2 ms | 50.65 ms (unrounded) | 104.4 ms | FAIL by 0.65 ms |

The hypothesis said relay p50 under 100 ms on every host. It held on M5 and Studio, not on M1.

### W1-NC: negative control — NOT RUN AS REGISTERED

The registered control turns the wake off in both the relay and the client. Only the client side was turned off, because changing the relay daemon needs root. With the client wake off, p50 was about 153 ms on all three hosts (20 calls each), so the probe does see the client-side poll. The relay-side wait has no control.

### W2: cross-host round trip — FAIL

M1 to M5, 25 of 25 received, loss 0, duplicates 0, 0 left open. p50 652.3 ms against a 650 ms line, p95 2436 ms. M0's p50 was 1.30 s.

### W3: burst — PASS

M1 to M5 with `--burst`, run `mxr03e27`: 25 of 25 received, loss 0, duplicates 0, 0 send errors, 0 left open. Reported, not gated: send rate 3.30 items/s against M0's 1.58; burst drained in 19.0 s; per-item p50 7.4 s, p95 10.8 s.

### What this shows

Compared with M0, relay p50 fell from 306 ms to 93-109 ms, the cross-host round trip halved, and the burst send rate doubled. The registered lines were still missed, so the change is an improvement that did not meet its own target. Not explained yet: the extra relay time and p95 tail on M1, and the W2 p95.

Correction, 2026-12-17: the first version of this section said the relay daemons were also on v0.24.186.

## Rerun, 2026-12-18 (ET)

**What changed since the first run:**
- The router service runs #1664 (rev `sirsi-router-s-12526bdee1e9c1cf89c6fbf7`, deployed Dec 17 21:55 ET). A `Wait` now re-checks every 250 ms when the store is shared across Cloud Run instances.
- v0.24.187 is installed on the M1 and the Studio.
- Both relay daemons were restarted onto v0.24.187 at 08:16 ET. Each one's process start time and its "log capped at 50 MB" startup line confirm this.
- The M5 is unchanged: v0.24.186 client, with the relay running since its Dec 14 boot.

Evidence is in `~/.sirsi/evidence/spool-wake-w1-20261218/` on the M1.

### W2 rerun — PASS

M1 to M5, run `mxt0nw49`, with the M5 `probe echo` on v0.24.186:

- 25 of 25 received.
- Loss 0, duplicates 0, send errors 0, 0 left open.
- **p50 646.5 ms**, against the 650 ms line.
- **p95 1440 ms**, down from 2436 ms. Max 3800 ms.

This is one run against one earlier run, so the drop is not attributed with certainty. Part of the first run's tail came from a `Wait` that missed a cross-instance `Send` and ran out its full slice. Cloud Run request logs for that run (2026-12-17 01:31Z) show same-instance waits answering in 0.04-0.14 s (3 of 3) and cross-instance waits taking about 1.9 s (5 of 5). #1664 shortens such a miss to at most 250 ms. That cannot explain a 1440 ms p95 or a 3800 ms max, so **the remaining tail is unexplained.**

### W1 rerun on the fresh relays — FAIL (M1 both lines, Studio by 0.5 ms)

50 calls per host, 0 errors. Direct is still M0's figure.

| Host | Load average (1 min) | Relay p50 | Relay p95 | Verdict |
|---|---|---|---|---|
| M1 | 21 (just after the install and relay restart) | 416.7 ms | 783.5 ms | not a valid sample |
| M1 | 8 | 116.7 ms | 165.8 ms | FAIL, both lines |
| Studio | about 2 | 93.0 ms | 135.5 ms | p95 PASS; p50 is 50.5 ms over direct, FAIL by 0.5 ms (same verdict as the first run, which missed by 0.65 ms) |

**The M1 result is consistent with host load. The relay image is not excluded.**
- The fresh relay's p50 is within about 8 ms of the Dec 14 relay (116.7 ms now, 108.9 ms before). The earlier run's load is unknown.
- The same probe on the same relay went from p50 117 ms and p95 166 ms at load 8, to p50 417 ms and p95 783.5 ms at load 21.
- The Studio, at load 2, sits at the line: it passes p95, and its p50 misses by 0.5 ms. That miss is measured against M0's direct figure, which was not re-measured.
- The M1 normally carries a load of about 7-10 from the wake lanes, the Claude app and the Mercury services.
- This is a correlation from three samples, not a controlled test. No run pinned the load.
- The relay-side negative control (relay wake off) is still not run. It needs the relay's environment changed in a root plist that holds the relay token, and that is out of scope here.

### Where this leaves the change

- Both poll waits are replaced (#1568).
- The cross-host round trip meets its p50 line. Its p95 tail is still unexplained.
- The burst passed in the first run.
- W1 still fails on two hosts:
  - The M1 misses both lines under its normal load. That is an unexplained residual, suspected to be host load.
  - The Studio misses its p50 line by 0.5 ms.
- W1 was not rerun on the M5. Re-measure it after the M5 installs v0.24.187.
- The relay-side negative control has never been run.

## Later on 2026-12-18 (ET): negative control, v0.24.188 to v0.24.191, and the cause of the residual

Evidence is in the same folder. 50 calls per host and 0 errors in every W1 row below. Direct p50 is still M0's, so the p50 lines are M1 93.3, M5 95.5 and Studio 92.5 ms.

### W1-NC: negative control — PASS

Run on the M1 with the relay daemon's wake also turned off (Ma'at receipt `20261218T163511Z-m1-ra-53bffe32a046a9f8dafebd880f890e95`).

| Relay wake | Client wake | p50 | p95 |
|---|---|---|---|
| on | on | 116.7 ms | 148.7 ms |
| off | on | 158.3 ms | 191.7 ms |
| off | off | 302.9 ms | 316.6 ms |

With both off, p50 returns to 2 x 150 ms, as registered. So W1 can see the poll, and the earlier W1 results are not void.

### W1 by release

| Release (time) | M1 p50 / p95 | M5 p50 / p95 | Studio p50 / p95 |
|---|---|---|---|
| v0.24.187 (12:33) | not run at this time | 100.7 / 125.2 | not run at this time |
| v0.24.188 (15:30) | 133.1 / 201.3 | 94.4 / 150.5 | 89.4 / 97.4 |
| v0.24.189 (17:50) | 263.6 / 708.3 | 88.9 / 104.2 | 85.4 / 112.1 |
| v0.24.190 (21:10) | 107.1 / 388.6 | 87.4 / 359.0 | 87.6 / 115.5 |
| v0.24.191 (22:30) | 124.1 / 154.0 | 88.5 / 279.1 | 89.5 / 108.4 |

**Verdict on v0.24.191: FAIL.** The Studio passes both lines. The M5 passes p50 and fails p95. The M1 fails both. These are single runs on working machines; the spread between rows is partly other traffic (v0.24.189 on the M1 ran while two callers were pulling 10 MB thread histories).

### Correction: the M1 miss is not explained by host load

The section above called the M1 result "consistent with host load". That was wrong as an explanation: the M1 measured 116.7 ms at load 4.4, the same as at load 8, and 124.1 ms at load about 4 on v0.24.191.

### Cause of most of the residual: a new TLS connection per forward

The relay dials a fresh connection for every forward (`DisableKeepAlives = true`, rs-30, #742). Measured with a small Go client against `/v1/healthz` (no credentials, 40 calls each, one run per host):

| Host | Fresh p50 / p95 | Reused p50 / p95 | Cost of fresh at p50 |
|---|---|---|---|
| M1 | 84.9 / 123.5 ms | 41.6 / 152.0 ms | 43.3 ms |
| M5 | 75.7 / 272.2 ms | 41.8 / 46.0 ms | 33.9 ms |
| Studio | 73.9 / 87.1 ms | 43.5 / 47.2 ms | 30.4 ms |

- DNS, TCP and TLS together are most of the 50 ms allowance before the spool does anything.
- On the M5, TCP connect alone had a p95 of 210.6 ms, which is a likely source of its W1 p95 tail. That link is an inference, not a traced call.
- File handling is not the M1's problem: in a traced probe the relay's own file operations took a few milliseconds, and file and directory operations time about the same on all three hosts.
- The M1 pays about 10 ms more per fresh connection than the others. That leaves part of its gap unexplained.

## Next change, registered before its code exists: reuse connections for pure reads only

rs-30's reason still holds: a connection that died across a sleep can hang a forward, and for a mutation that means an unknown outcome. So:

- **Mutations and blocking reads** keep dialing fresh, unchanged.
- **Non-blocking pure reads** may reuse a pinned connection used within the last 5 s of wall-clock time. If it fails, the read is retried once on a fresh connection.
- `SIRSI_RELAY_REUSE=0` in the relay's environment restores today's behaviour.

### Tests

- **R1, floor:** W1 as registered, same pass lines, on all three hosts after the release. Errors 0.
- **R1-NC, negative control:** R1 on one host with `SIRSI_RELAY_REUSE=0`. Pass line: p50 rises by at least 20 ms. If it does not, R1 cannot credit this change.
- **R2, after sleep:** on a host that has slept for at least 10 minutes, the first relay read after wake returns a correct answer within 10 s, with 0 errors. Not run until a host sleeps normally; no host is put to sleep for the test.
- **R3, mutations unchanged:** unit test that two mutations open two connections, and that a mutation after a read does not reuse the read's connection.

## R1 results on v0.24.192, 2026-12-18 23:45 ET: W1 PASS on all three hosts

Connection reuse for pure reads shipped in #1680. Same probe, 50 calls per host, 0 errors. Direct p50 is still M0's figure.

| Host | Relay p50 | p50 line | Relay p95 (line 150 ms) | Max | Verdict |
|---|---|---|---|---|---|
| M1 | 57.9 ms | 93.3 ms | 69.8 ms | 76.3 ms | PASS |
| M5 | 55.4 ms | 95.5 ms | 78.9 ms | 233.9 ms | PASS |
| Studio | 53.7 ms | 92.5 ms | 64.9 ms | 179.3 ms | PASS |

### R1-NC: negative control — PASS

M1, minutes later, with `SIRSI_RELAY_REUSE=0` set on the relay daemon, then restored.

| Reuse | p50 | p95 |
|---|---|---|
| on | 59.6 ms | 78.5 ms |
| off | 106.0 ms | 150.9 ms |
| on again | 57.3 ms | 75.2 ms |

p50 rises 46.4 ms with reuse off (registered line: at least 20 ms), so R1 credits this change.

### What W1 measures now

- The probe reads `LedgerSchemaVersion`, which #1680 also reclassified as a pure read; without that, the probe would not have used the pool. **W1 now describes pure reads only.** Mutations still dial fresh and were not measured; the reuse-off row is the nearest figure for them.
- The probe reads back to back, so its connection stays warm. A lane's first read after more than 5 s without relay reads still pays for a fresh connection.
- The change differs from the registered sketch in one way: a pooled read that times out is not resent, because the service accepts each signed nonce once and a resend could return a false 401. Dead connections are found by HTTP/2 pings instead.

### Where this leaves the change

- W1, W1-NC, W2 (p50 line) and W3 have each passed their registered lines. W2 and W3 were not repeated on v0.24.192. The W2 rerun's p95 tail is still unexplained.
- R3 is covered by unit tests in `internal/routerstore/spool_reuse_test.go`.
- **R2 (first read after a real sleep) has not been run.** It waits for a host to sleep normally.
