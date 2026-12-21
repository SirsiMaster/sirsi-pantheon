# Rejected cleanup authority candidate

Status: rejected; do not merge or deploy. Commit 788c2229775fe2d1b29a1882751759c3f29d0cf1 is retained only for the causal tests and source review.

The candidate makes all learned grants advisory, but also accepts a caller-supplied owner label for a no-go and provides no supported authenticated way to reverse the resulting refusal. This permits false owner attribution and an indefinite manufactured hold. It also removes the legitimate owner go path without supplying a replacement. Passing tests do not make this a complete authorization solution.

The source review did not find an existing owner-authenticated cleanup decision contract binding action, host, path and scope. A replacement needs an established authenticator, typed durable and replay-safe decisions, a scoped authenticated reversal path, preservation and honest treatment of legacy records, and revalidation before any destructive operation. Router session identity, prose items and the local Ma'at journal do not alone establish that authority. No live data was changed.
