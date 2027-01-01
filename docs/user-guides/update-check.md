# Check for a Pantheon update

Run `sirsi update` to check recent GitHub release records. To use the result in a script, run `sirsi update --json`. This read-only check does not download or install a package.

The JSON object has schema `sirsi.update.check.v1` and a `state` of `available`, `not_newer`, `comparison_unavailable`, or `no_eligible_release_in_response`. `current_version` identifies the running CLI, and `release_scope` identifies the response that was checked; it does not claim every historical release was examined. `latest_version` names the highest eligible paired release in that response. When comparison is possible, `update_available` reports whether it is newer. `version_supported` separately reports whether that version passes the updater minimum-version rule; it does not verify signatures or prove that installation will succeed. Release and download URLs are included where available. When comparison is unavailable or the response contains no eligible release, `update_available` is absent.

`advisory_status` is `checked`, `unavailable`, or `not_checked`. Advisory entries are included when returned; an absent `advisories` field alone does not prove that none apply. Network or parsing failures during release selection return an error.

A successful check is not proof that the package is signed, installed, or running. `sirsi update --app` uses the separate verified Installer handoff and its retained update attempt.
