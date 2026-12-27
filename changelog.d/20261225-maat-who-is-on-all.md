### Fixed

- `sirsi maat who-is-on <resource>` lists every live holder, one per line (quiet and full reservations first, then newest), instead of one that could hide the others. `--json` keeps the primary holder's fields and adds a `holders` list.
