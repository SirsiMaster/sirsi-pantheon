### Changed

- Wake loops: a lane with a live attended session and waiting work no longer lists every live thread on each pass; it rereads the one thread that proved it attended (about half the CPU per pass in a local measurement). Loops started together now tick at different points of the interval.
- Wake loops reread a session transcript only when it changed, instead of parsing every recent one on every pass.
