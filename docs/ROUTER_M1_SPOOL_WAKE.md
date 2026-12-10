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

(none yet)
