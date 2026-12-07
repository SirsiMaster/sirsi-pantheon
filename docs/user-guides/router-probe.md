# Router probe

`sirsi router probe` measures the router fabric for the M0 baseline
(`docs/ROUTER_M0_BASELINE.md`, tests T1-T3). Every latency is a round trip on
the clock of the process that prints it; nothing compares clocks across hosts.

| Command | Test | What it does |
| :--- | :--- | :--- |
| `probe floor --count 50` | T1 | Times N sequential authenticated `LedgerSchemaVersion` reads in-process (one untimed warm-up first). Reports carrier, n, errors, p50, p95, max. Exits non-zero on any error. |
| `probe echo --agent ra-probe` | T2/T3 far side | Loops on the lane's inbox. For each open item titled `probe:<run>:<seq>` it sends the body back to the sender (title `probe-reply:<run>:<seq>`) and closes the request, like `router respond`. Touches nothing else. Exits after `--max` items or `--idle-timeout` (default 1m). |
| `probe run --from ra-probe-src --to ra-probe --count 50` | T2/T3 near side | Sends probe items, matches replies, closes them. Reports n, loss, duplicates, p50/p95/max and leftover open items. Exits non-zero on loss, duplicates, send errors or leftovers. |

`run --burst` sends all items back to back (count capped at 40, refused above)
and then collects; it adds the send rate and the time until the last reply.
`--timeout` is per item in sequential mode and a no-progress timeout in burst
mode. Replies are found by polling the sender's inbox every `--poll` (default
50 ms), which is the measurement resolution.

On exit `run` closes every probe item and reply it created, then re-checks
them; anything it cannot close is reported as `leftover_open`.

## Lane

`ra-probe` is declared in `.agents/idea-router/agents.json` as a non-model
service lane (`wake.mechanism: none`, no command, no consumer). Nothing spawns
it. `router ping ra-probe` will report it UNSTAFFED, which is correct.

## Carrier and negative controls

`floor` uses whichever store the CLI resolves (`SIRSI_ROUTER_URL`, direct HTTPS
or `spool://`). It prints scheme and host only, never a token. Negative control
for T1: set `SIRSI_ROUTER_TOKEN=invalid` against a direct HTTPS URL; every read
must fail. For T2/T3: run `probe run` with no echo; every item must be lost.

## Limits

`probe run` sends from `ra-probe-src`, a second non-model lane that exists only
to receive replies, so probe traffic never wakes a live lane. The router caps
new items at 30 per sender-recipient pair per hour, so a run above 30 is refused
at item 31 (reported as `send_errors`); the M0 plan uses 25. Probes use the
real send path, so they count against that quota and against the recipient's
unacked count.
