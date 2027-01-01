### Fixed

- The remote router store no longer reloads a cached session the service has rejected. When the cache directory is not writable the file could not be removed, so every later command failed; the client now mints a new session.

Refs: docs/ADR-062-ROUTER-SERVICE-RA-CONCURRENCY.md
