fix(menubar): your decision now reaches the lane that asked. It is sent from `owner`, then the item is dismissed, and a failure is shown as one.
"Mark handled" now uses `router dismiss` too: the router refused the old `router close` on items addressed to the owner.
A failed work handoff or ghost cleanup is no longer shown as a success.
