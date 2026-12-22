### Fixed

- **Moving to Trash no longer overwrites a same-named item** (macOS). On a name
  clash the fallback name (timestamp to the second) was never checked, so several
  files with one name trashed in the same second replaced each other while every
  call reported success. The move is now an exclusive rename (`RENAME_EXCL`) that
  retries under a numbered name, keeps the extension, and fails with an error,
  leaving the source in place, if no name is free.

  Refs: `docs/SAFETY_DESIGN.md`, Rule A1
