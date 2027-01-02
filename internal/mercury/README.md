# Mercury read-only consumer

`Reader` is the shared read path for CLI, MCP, the existing web console and
native Mercury workspace. It consumes Mercury's
versioned dashboard v1 snapshot and projects one `Read` DTO; consumers should
render that DTO rather than sample or recompute producer metrics. Display-time
expiry may only withhold a previously eligible value, never promote one or
complete an aggregate. This package never starts, stops, or configures a run.

Mercury v1.2 can report publisher-derived activity even when the run selector
is not configured. That status is labelled separately from a conductor run:
the producer can derive it from older counters, so it does not establish fresh
activity. Native displays run status from a fresh snapshot even when unrelated
rate observations are partial; failed or expired reads withhold it. A fresh
envelope does not prove the conductor's retained state is fresh, so the shared
Go projection labels reported state as unverified regardless of `run.updated`
and withholds projected status for an expired envelope in every consumer.

Configuration comes from `SIRSI_MERCURY_DASHBOARD_URL`. If the variable is
unset, `NewConfigured` uses the fixed local endpoint
`http://127.0.0.1:8099/api/v1/dashboard`. If it is explicitly empty, the reader
is unconfigured and makes no request. Explicit endpoints must use the dashboard
v1 path and pass the same private-address policy. There is no discovery or
public endpoint fallback. Native reads `sirsi mercury --json`; the web console
uses the same reader through GET `/api/mercury`. Native Ra/admission and hardware
transport sections remain separately labelled evidence, not Mercury samples.
In the native workspace, the live snapshot appears and refreshes independently
of those supporting reads, which can take longer or fail on their own. The
workspace still expires retained snapshot values using their original freshness.

The reader performs GET only, rejects redirects, disables environment proxies
and keep-alives, revalidates every resolved address at dial time, and bounds a
read to two seconds, response headers to 8192 bytes, and the response body to
262144 bytes. Context cancellation propagates. `ReadAt` is the request-start
time; freshness is assessed once at response completion.
Errors do not echo endpoint strings, response bodies, or transport details.

Contract types and the embedded schema are derived from Mercury's
`mercury.dashboard/v1` producer contract. Schema version 1 minor additions and
future enum words remain compatible; required structure, numeric ranges,
calibration consistency, and link identity are validated. Rates are decimal
GB/s. Unknown measurements stay null and never become zero. An expired envelope
is stale and suppresses all live measurements. A fresh-envelope read with
withheld node/direction samples is partial: its raw snapshot is retained,
incomplete headline/cable aggregates stay unknown, and eligible directions
remain individually available.

`Headline` and `Scene` are shared presentation projections. CLI/MCP consumers
should use their provided values and labels; they must not independently infer
units, gain, topology, hardware family, or freshness. `Client.HTTP` and `Client.Now`
are injectable for deterministic tests; production clients use the bounded
private transport above.

Web/native source now renders the retained hardware/card-edge scene and
headline, plus source run/calibration/provenance detail. Each display expires
retained claims using producer timestamps and local monotonic elapsed time;
that clock never fetches data. Partial reads keep individually eligible rates
while incomplete aggregates stay unknown. Native manual/periodic reads share
one visibility-bound task, and the web cancels only its own fetch on navigation.
This restored source still requires independent fixture/visual/installed
qualification; compilation or a CLI read alone does not close original parity.
