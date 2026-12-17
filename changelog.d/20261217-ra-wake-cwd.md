### Fixed
- Ra's wake lane pointed at a work folder that was removed on 2026-12-14, so its watcher logged "consumer configuration unavailable" every minute. It now points at the repository checkout. The lane stays declared attended: no headless worker is dispatched for it. ADR-079 step 2 is recorded as measured. Refs: ADR-079.
