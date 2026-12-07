### Added

- **router: experimental node-side informer loop and delivery marker, default off (rs-37 part B, PR 2 of 6).** `sirsi router informer` (hidden, foreground-only) serves only lanes whose registry row sets `delivery.informer: true`; with none it exits immediately. It subscribes through the existing store `ListenNotify`, dispatches only via the shared `dispatchGatesOpen` + `admitConsumer` (so the hourly spawn ceiling is shared with the wake loop), and marks items without a wake status `wake-attempted` (adapter `informer`) without ever writing `acked_at`/`read_at`. A RemoteStore backend is refused (`ErrInformerRemoteBackendUnsupported`). Nothing installs or schedules it.

Refs: ADR-065, A32, A35
