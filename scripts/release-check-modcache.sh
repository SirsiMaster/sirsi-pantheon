#!/usr/bin/env bash
# Release preflight: every private module go.mod needs must already be in the
# release module cache ($GOMODCACHE) and match go.sum. Run it through
# scripts/ci-private-sdk.sh with PANTHEON_CI_PRIVATE_CACHE_ONLY=1, which turns
# Git network off, so a miss fails here instead of after the draft is reserved.
# Public modules may still come from the Go proxy. Optional arg: project dir.
set -euo pipefail
cd "${1:-$(dirname "$0")/..}"
: "${GOMODCACHE:?release preflight: GOMODCACHE is not set; the release module cache step did not run}"
for mod in $(grep -oE 'github\.com/SirsiMaster/sirsi-(inference|mercury)' go.mod | sort -u); do
  if ! out=$(go mod download "$mod" 2>&1); then
    echo "release preflight: private module $mod is missing from release module cache $GOMODCACHE or does not match go.sum; run scripts/release-prime-modcache.sh <ref> on the M1 before tagging" >&2
    printf '%s\n' "$out" | tail -n 2 >&2
    exit 1
  fi
done
echo "release preflight: private modules present in $GOMODCACHE"
