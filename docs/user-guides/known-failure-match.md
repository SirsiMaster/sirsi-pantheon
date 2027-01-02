# Recognize a known failure

Run `sirsi maat known-failures match "failure text"` to check the installed
known-failure catalog. For scripts, add `--json`: the command returns an array
of matching catalog entries, or `[]` when none match. A match is a recognition
hint; it does not apply a fix or prove the reported cause. The command returns an
error if the installed catalog cannot be loaded.
