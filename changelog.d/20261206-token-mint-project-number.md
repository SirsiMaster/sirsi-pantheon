### Fixed

- **router: token mint no longer revokes a good token when Secret Manager answers with the project number.** `publishScopedRouterSecretWithClient` confirmed the `:addVersion` reply against the exact request resource, so a request using the project ID (`projects/sirsi-nexus-live/secrets/X`) failed against the reply `projects/210890802638/secrets/X/versions/N`; the caller then revoked the fresh token and left a written-but-dead secret version. The reply is now accepted when its project segment is the requested one or an all-digit project number, the secret name matches exactly, and the version is `[1-9][0-9]*`.

Refs: A35
