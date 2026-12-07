## Fixed

- Admit pull requests authored by the `sirsi-fleet[bot]` GitHub App to the CI private-SDK gate. Fleet lanes open PRs through that App, whose author association is NONE, so every CI job on those PRs was refused with exit 77. The gate still refuses forks first and matches the bot login exactly; look-alike logins and other non-collaborators stay refused. Owner-approved 2026-12-06.
