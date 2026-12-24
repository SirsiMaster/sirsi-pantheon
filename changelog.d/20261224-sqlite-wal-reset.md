### Fixed
- SQLite driver updated (modernc.org/sqlite 1.44.2 to 1.46.2, SQLite 3.51.2 to 3.51.3): fixes the upstream "WAL-reset" bug, which could rarely corrupt a WAL database written by two connections at once.
