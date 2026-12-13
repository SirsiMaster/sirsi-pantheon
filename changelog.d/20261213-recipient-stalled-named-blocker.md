## Fixed

- Router admission no longer counts a blocked task that carries a named blocker (`blocked_by` set) as abandoned work. Such tasks are waiting, not abandoned (owner decision 2026-11-11, "count only abandoned work"); roughly 127 of them had made every send to sirsi-hardware-admin read as saturated and get refused. Blocked tasks with no blocker reason still count.
