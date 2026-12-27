### Added

- `sirsi maat repair retire-service <label>` retires exactly one launchd service listed in the owner's `retire_services`: preview by default, evidence kept, and a `--restore` way back. Fabric, CI and system services are always refused. No service is listed yet. Guide: `docs/user-guides/retire-one-service.md`.
