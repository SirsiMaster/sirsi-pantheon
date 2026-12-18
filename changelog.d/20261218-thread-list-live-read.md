### Changed
- `sirsi thread list` (without `--all`) now reads only the non-terminal thread registry (`LoadLiveThreadRegistry`) instead of the full ~7 MB history; the menu bar polls it. `--all` still reads everything. Output is unchanged: terminal rows were already dropped, and both reads exclude `pruned` rows. `thread discover` is left on the full read (it imports legacy records as a side effect).
- `sirsi setup` menubar install now points the LaunchAgent at the installer-owned `/Applications/Pantheon.app/Contents/MacOS/sirsi-menubar` when it exists and is executable, and no longer writes a second `~/Applications/Sirsi Menubar.app` copy. Without it, the old `~/Applications` bundle behaviour is unchanged. Existing bundles are never deleted.

Refs: ADR-062, A35
