### Added
- `sirsi router quarantine --agent <id> --reason "<why>"` holds one lane on one Mac, and `sirsi router unquarantine --agent <id>` releases it. The lane's wake loop keeps running and starts nothing, its messages stay in the inbox, and its wake label is not revived. This is an owner-approved action. Without `--agent` both commands behave as before.
