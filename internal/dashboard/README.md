# Dashboard receipt read boundary

The Ma’at historical receipt route resolves one uniquely identified case from
the selected journal snapshot before asking the casebook reader for a matching
default-store receipt. The shared Ma’at projection withholds private text and
does not authorize action. The route rejects incomplete or changed history,
limits concurrent receipt scans to one, and requires a non-simple same-origin
browser request header. That header is not local-process authentication.

The route is not served through the tailnet entrance or the cloud-board
allowlist. It never initializes or recovers a store. The scan deadline is
cooperative and does not bound every filesystem syscall. The UI discards late
reads when the case query changes and asks the user to refresh on snapshot
drift. See `docs/user-guides/maat-dashboard-historical-receipt.md` for the
operator-facing behavior.
