### Fixed
- `sirsi maat repair retire-service` can now stop a job that is still loaded after its plist is gone. It records the facts first, then boots the job out. Ownership and protection checks are unchanged; `--restore` refuses such a record because no plist was saved. It refuses if launchd names a plist that still exists, or names none.
