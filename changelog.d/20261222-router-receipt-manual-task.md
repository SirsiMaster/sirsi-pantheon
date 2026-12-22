### Fixed — `router:` receipts tie to manually added tasks via the answered request

`verifyRouterItemReceipt` now accepts a third link: the response names a request ("your item R") that exists, was addressed to the completing agent, and whose id equals the task id. Lanes that `task add`ed a task after already answering and closing the request (SHA/SSA review tasks) could not complete it. Every other check (from-agent, dead letter, response/closed) is unchanged.

Refs: PANTHEON_RULES.md A35
