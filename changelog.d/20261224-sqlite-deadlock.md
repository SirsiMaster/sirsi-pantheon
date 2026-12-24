### Fixed
- SQLite driver updated (modernc.org/sqlite 1.44.0 to 1.44.2, SQLite 3.51.1 to 3.51.2): opening and closing database connections at the same moment could deadlock the process for good.
