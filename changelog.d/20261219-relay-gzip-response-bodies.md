perf(relay): large relay responses are gzip-compressed before they are written to the spool

The relay wrote 23 MB/min on the M5, almost all of it `res/<id>.json` files for list reads
(thread lists, task lists, inbox). `Relay.publish` now compresses the response body (stdlib gzip,
BestSpeed) before it is base64-encoded, when the request carried the new `gzip` mark, the body is
over 32 KB and the result is smaller. The file stays a normal JSON envelope with an optional
`body_gzip` field; `read` is still the first key, so the sweep is unchanged. Measured on live data:
4.9x on a task list, 7.2x on a thread list. Negotiated both ways: an old client never sends the mark,
and an old relay never sets the field. Responses built outside a forward (recovered in-flight,
queued-for-retry) carry no mark and stay plain. The client decompresses with the existing 64 MiB
response limit; corrupt, truncated or oversized data is the usual OUTCOME UNKNOWN "malformed" error.
Kill switch: `SIRSI_RELAY_GZIP=0` in the relay's environment. The signed request, nonce and what
reaches the service are unchanged.

Refs: ADR-062, ADR-069, PANTHEON_RULES.md A35
