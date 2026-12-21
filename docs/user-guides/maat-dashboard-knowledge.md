# Ma'at knowledge in the dashboard

The dashboard can search retained, sensitivity-filtered Ma'at knowledge and
open its detail or version history. On the workstation listener, use the local
dashboard page at its configured loopback address. The knowledge API accepts
same-origin dashboard requests and local non-browser clients using that
address; a direct browser navigation can be refused because it lacks the
same-origin fetch context.

Existing access through the authenticated tailnet console is unchanged. The
workstation origin check is a browser boundary, not authentication against
other processes on the same Mac. The separate historical-receipt viewer has
its own, stricter local-only boundary.
