### Fixed — the pre-tag step now checks the installed Ma'at supervisor, so a mismatch no longer burns a version

Release v0.24.201 was burned because `release.yml` requires `~/.local/bin/sirsi-maat-run` to be byte-identical to `scripts/maat/admitted-run.py`, and that was only discovered after tagging. `scripts/release-prime-modcache.sh <commit>` now fails first, before any priming, when the installed supervisor is missing, not executable, or differs from `<commit>:scripts/maat/admitted-run.py` (compared against the commit, not the working tree). The message names the fix: install that file as `~/.local/bin/sirsi-maat-run` (0700) on every Mac. The check is read-only and installs nothing. `scripts/release-modcache.test.sh` covers missing, non-executable, differing and matching, in a temporary HOME.

Refs: PANTHEON_RULES.md A35, docs/RELEASE_SIGNING.md
