### Fixed
- claude-m5-compasspoint consumer prompt now tells the builder how to recover an exhausted task: `sirsi router task resume-claim` inspect (no --thread; the bound session passes the same principal check as `--apply`), then `--apply` with row version, proof file, SHA256, corrected cause and a TTL of at most 30m. Attempts are never reset.
