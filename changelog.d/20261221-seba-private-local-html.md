### Fixed

- On macOS, Seba's local HTML renderers secure an empty staging directory, clear inherited ACLs before writing, request mode 0600, and replace the final path without following existing links. The output directory must be trusted.
