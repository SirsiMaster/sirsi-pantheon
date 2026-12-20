#!/usr/bin/env bash
# Prime the release-only Go module cache on the M1, BEFORE tagging.
#   release-prime-modcache.sh <git-ref>   first check the installed Ma'at supervisor matches that
#                                         ref's scripts/maat/admitted-run.py (read-only), then fill
#                                         the cache for that ref's go.mod/go.sum
#   release-prime-modcache.sh --print-dir print the cache directory (release.yml uses this)
# The release job must never hold private-SDK credentials, so it only reads this
# directory (scripts/ci-private-sdk.sh, cache-only). The releaser runs this with
# the Mac's normal git credentials; none is read, printed or stored here.
set -euo pipefail
dir="$HOME/.sirsi/release-modcache" # the one definition of the path
if [[ ${1:-} == --print-dir ]]; then echo "$dir"; exit 0; fi
[[ $# == 1 ]] || { echo 'usage: release-prime-modcache.sh <git-ref> | --print-dir' >&2; exit 64; }
repo=$(git rev-parse --show-toplevel)
commit=$(git -C "$repo" rev-parse --verify "$1^{commit}") || { echo "release-prime-modcache: unknown ref $1" >&2; exit 1; }
# release.yml runs the installed Ma'at supervisor; it must be this commit's admitted-run.py
# (a mismatch is only found after tagging, which burns the version). Read-only check.
sup="$HOME/.local/bin/sirsi-maat-run"
{ [[ -x $sup ]] && git -C "$repo" show "$commit:scripts/maat/admitted-run.py" | cmp -s - "$sup"; } || {
  echo "release-prime-modcache: installed Ma'at supervisor $sup is missing, not executable, or does not match $commit:scripts/maat/admitted-run.py; install that file as ~/.local/bin/sirsi-maat-run (0700) on every Mac (see scripts/maat/README.md); do not tag" >&2
  exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/release-modcache.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
git -C "$repo" archive --format=tar "$commit" | tar -x -C "$work"
mkdir -p -m 700 "$dir"
export GOMODCACHE="$dir" GOFLAGS= GIT_TERMINAL_PROMPT=0
export GOPRIVATE=github.com/SirsiMaster/sirsi-inference,github.com/SirsiMaster/sirsi-mercury
cd "$work"
# Default -mod=readonly: go.sum is verified, never rewritten.
go mod download
git -C "$repo" show "$commit:go.sum" | cmp -s - go.sum || { echo 'release-prime-modcache: go.sum changed during download' >&2; exit 1; }
# Completeness proof, exactly as the release job sees it: no Git network, no proxy.
if ! GIT_ALLOW_PROTOCOL=file GOPROXY=off go mod download || ! GIT_ALLOW_PROTOCOL=file GOPROXY=off go list -deps ./cmd/... >/dev/null; then
  echo "release-prime-modcache: cache at $dir is INCOMPLETE for $commit; do not tag" >&2
  exit 1
fi
echo "release-prime-modcache: $dir complete for ${commit:0:12} ($(du -sh "$dir" | cut -f1)); works with no network"
