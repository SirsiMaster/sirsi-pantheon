### Added
- `sirsi disk-growth` compares two compatible versioned local disk-analysis snapshots, reports observed allocated-byte growth per day and a threshold result, and supplies a deterministic daily key for future alert consumers. This report-only command does not schedule scans, persist deduplication, send alerts or delete data.
