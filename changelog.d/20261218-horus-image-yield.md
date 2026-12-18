### Fixed — `sirsi horus supervise` yields to a replaced installed executable

After the v0.24.188 .pkg replaced the binary, the resident Horus supervisor kept running the old inode for 21 hours until a manual `launchctl kickstart -k`. Each tick it now reuses the wake loop's image identity watch (`router.WatchOwnExecutable`, over `wakeimage.go`). When the installed executable was replaced it finishes the current tick, logs one line, and exits 0; the LaunchAgent's `KeepAlive=true` relaunches it on the new image. An unidentifiable image or an unreadable path never triggers a yield.

Refs: #1669 (wake-loop image yield), PANTHEON_RULES A27
