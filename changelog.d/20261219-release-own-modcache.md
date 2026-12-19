### Fixed — release build reads its own Go module cache, primed before tagging

Release run 50519452349 (v0.24.199) failed because `~/go/pkg/mod` on the M1 had been emptied and the cache-only release job (correctly) could not fetch the private `sirsi-inference` module. The M1 build job now sets `GOMODCACHE` to `~/.sirsi/release-modcache`, checks the private modules there (and against `go.sum`) before the draft is reserved, and `scripts/release-prime-modcache.sh <ref>` fills it with the releaser's normal git credentials before tagging (called from `scripts/release-train.sh` on the M1). The job still never holds private-SDK credentials.

Refs: docs/RELEASE_SIGNING.md, PANTHEON_RULES.md A17, A35
