# Menu bar instances

Modern Pantheon menu bar instances use a local per-user lease. When another modern instance already holds the lease, a new instance requests workspace forwarding and exits. Forwarding is a request; the app does not currently receive a delivery confirmation.

Older versions may not use that lease. Starting a newer version leaves an observed older or similarly named application running instead of stopping it. You may see more than one menu bar icon until the older application is closed through its normal controls. Observation is best effort and cannot prove that every older instance has been found.
