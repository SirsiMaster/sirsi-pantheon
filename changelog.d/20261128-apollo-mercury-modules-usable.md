### Fixed
- Mercury screen: refreshes every 2 seconds and no longer goes blank ("STALE") between reads; plain-English health line at the top; technical sources moved behind "Details".
- `mercury`: the headline counts the cables carrying data (it said 0 while 3 were up during an RDMA pool run).
- Apollo screen: opens with what a person needs: installed Apollo version, default model by name (abliterated or original), its modes, live tokens/s and the Macs running it. The planner's jargon is rewritten and moved under "Advanced".
- Apollo catalog and plans use the installed Apollo router on 127.0.0.1:8520 and its default model, not the brain's retired sned :8477 route.
- Snapshot renders draw buttons instead of yellow placeholders.
- `sirsi <group> <unknown>` (for example `sirsi stacklab bogus`) now fails with "unknown command" instead of printing help and exiting 0.

### Added
- `sirsi apollo overview [--json]`: Apollo's version, default model, modes, speed and machines in one read.
- Deep links: `open sirsi-pantheon://open/apollo` (or mercury, stack-lab, any workspace) and `Pantheon --open <workspace>`.
- Menu-bar menu and Window menu entries for Apollo, Mercury and Stack Lab.
