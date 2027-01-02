### Restrict launchctl verbs in supervised payloads

The Maat front door now accepts only `launchctl print` and `launchctl list` in a payload, including wrapped forms (`sh -c`, `env`, absolute path). Every other verb is refused; existing refusals are unchanged.

Refs: PANTHEON_RULES.md A1, docs/runbooks/maat-job-stop-ownership.md
