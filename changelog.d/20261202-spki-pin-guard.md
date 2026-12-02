### Security

- **router: refuse to write the host token to a non-loopback plist without a valid TLS pin.** `InstallRelayLaunchAgent` and `InstallWakeLaunchAgent` now call `routerstore.CheckPinRequired`: a non-loopback router URL with `SIRSI_ROUTER_SPKI_PIN` unset or malformed is refused with an error naming the variable. `spool://`, empty and loopback URLs are unaffected; a valid pin is written as before. Only gates writing new or updated plists; running processes are untouched.

Refs: security-review 2026-10-12, ADR-066 (pin), A35
