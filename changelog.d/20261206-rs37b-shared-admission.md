### Changed

- **router: consumer admission and dispatch gates extracted into a shared layer (rs-37 part B, PR 1 of 6; internal refactor, no behaviour change).** `RunWakeLoop`'s inline dispatch-gate chain is now `dispatchGatesOpen` (same gates, same order, same logs and side effects), startup adoption goes through a per-agent flock (`adoptRunningConsumerLocked`), `admitConsumer` provides fail-closed adopt-or-spawn for a future informer, `writeConsumerPIDFile` returns its error (the wake loop still ignores it), and the ADR-065 delivery-strategy table (`DeliveryStrategyFor`) is added as a pure function. Nothing starts a second dispatcher yet.

Refs: ADR-065, A32, A35
