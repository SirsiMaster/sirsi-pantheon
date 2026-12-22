### Fixed
- Ma'at run: the time limit and cancel now also end payload processes that left the payload's process group
  (for example with `setsid`), when they were seen descending from the run. TERM, then KILL after 2 s, with the
  kernel start time and user re-checked before each signal; lane, fabric and load-bearing processes are skipped.
  Ended and skipped pids are in the terminal evidence.
  A normal exit still leaves deliberately detached processes running. macOS only.
