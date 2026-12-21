### Fixed

- Seba's local HTML output is generated with owner-only POSIX file permissions and replaces the final pathname without following a pre-existing output symlink. Existing directory trust and platform ACLs still apply.
