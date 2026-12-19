### Changed

- **Spool relay idles at a 1 s full-pass backstop.** When the kqueue waker is live and every lane directory and `req/` is registered with it, the relay's full pass over every lane runs once per second instead of every 150 ms, cutting idle opens and CPU (measured 2026-12-18 at 14.45% of a core on the M1 with 53 lanes). `SIRSI_SPOOL_WAKE=0`, a failed registration, a drain pause or a failed claim keep the 150 ms poll. Event latency, cancellation latency (150 ms) and the observation and sweep clocks are unchanged; a missed event is now served within about 1 s.

Refs: internal/routerstore/spool.go
