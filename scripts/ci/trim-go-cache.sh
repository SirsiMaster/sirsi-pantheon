#!/bin/sh
# Keep the Go build cache under a cap on shared self-hosted CI runners.
#
# Go only trims entries unused for 5 days (cmd/go/internal/cache: trimLimit), so
# four runners sharing one cache grow it without bound inside that window. This
# deletes the least-recently-used entry files (oldest mtime first) until the
# cache is under the cap. It never touches a file modified in the last 3 hours:
# Go refreshes an entry's mtime on use at most once an hour (mtimeInterval), so
# anything a live build used is younger than that.
#
# Safe by construction: the directory comes from `go env GOCACHE` and must be an
# absolute, non-symlink directory holding Go's README and its two-hex-digit
# subdirectories. Only regular files named <hash>-a / <hash>-d directly inside
# those subdirectories are ever removed (what Go's own trim removes, minus
# executable-entry directories). README, trim.txt, testexpire.txt, fuzz/ and
# GOMODCACHE are never touched. No recursive delete anywhere.
#
# Never fails the job: refusals and vanished files (other runners trimming at
# the same time) print a line and exit 0.
#
# Deletes only on a push to main (or outside GitHub Actions). In any other
# Actions run (pull requests, forks, branches) it only reports what it would do.
#
# Usage: sh scripts/ci/trim-go-cache.sh      env: GO_CACHE_CAP_MB (default 20480)
# Sizes are allocated disk blocks (what actually frees space), not apparent bytes.

cap_mb=${GO_CACHE_CAP_MB:-20480}
protect_min=180

say() { echo "trim-go-cache: $*"; }
refuse() { say "refused: $*"; exit 0; }

case $cap_mb in '' | *[!0-9]*) refuse "GO_CACHE_CAP_MB is not a number: $cap_mb" ;; esac

dir=$(go env GOCACHE 2>/dev/null) || refuse "go env GOCACHE failed"
[ -n "$dir" ] || refuse "GOCACHE is empty"
case $dir in
  /*) ;;
  *) refuse "GOCACHE is not an absolute path: $dir" ;;
esac
case $dir in */.. | */../*) refuse "GOCACHE contains '..': $dir" ;; esac
[ ! -L "$dir" ] || refuse "GOCACHE is a symlink: $dir"
[ -d "$dir" ] || refuse "GOCACHE is not a directory: $dir"
grep -q 'cached build artifacts from the Go build system' "$dir/README" 2>/dev/null ||
  refuse "no Go cache README in $dir"
[ -n "$(find "$dir" -mindepth 1 -maxdepth 1 -type d -name '[0-9a-f][0-9a-f]' -print -quit 2>/dev/null)" ] ||
  refuse "no two-hex-digit subdirectories in $dir"

apply=1
if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${GITHUB_REF:-}" != refs/heads/main ]; then apply=0; fi

if stat -c %Y / >/dev/null 2>&1; then sflag=-c sfmt='%Y %b %n'; else sflag=-f sfmt='%m %b %N'; fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/trim-go-cache.XXXXXX") || refuse "cannot make a temp dir"
cleanup() { rm -f "$tmp/all" "$tmp/old" "$tmp/del" "$tmp/after"; rmdir "$tmp" 2>/dev/null; }
trap cleanup EXIT
trap 'exit 0' INT TERM

cd "$dir" || refuse "cannot enter $dir"

# "mtime 512-byte-blocks path" for every cache entry file; files that vanish mid-scan are skipped.
scan() {
  find . -mindepth 2 -maxdepth 2 -type f \( -name '*-a' -o -name '*-d' \) \
    -path './[0-9a-f][0-9a-f]/*' -exec stat "$sflag" "$sfmt" {} + 2>/dev/null >"$1" || :
}
stats() { awk '{ n++; b += $2 } END { printf "%d files %d MB", n, b / 2048 }' "$1"; }

scan "$tmp/all"
before=$(stats "$tmp/all")
total=$(awk '{ b += $2 } END { print b + 0 }' "$tmp/all")
cap=$((cap_mb * 2048))
cut=$(($(date +%s) - protect_min * 60))

removed=0
after=$before
if [ "$total" -gt "$cap" ]; then
  awk -v cut="$cut" '$1 < cut' "$tmp/all" | sort -n >"$tmp/old"
  awk -v tot="$total" -v cap="$cap" 'tot > cap { print $2, $3; tot -= $2 }' "$tmp/old" >"$tmp/del"
  removed=$(wc -l <"$tmp/del" | tr -d ' ')
  if [ "$removed" -gt 0 ]; then
    if [ "$apply" = 1 ]; then
      # Re-test age at delete time (a runner may have used an entry since the scan). Gap left: find's
      # stat to rm's unlink, inside one batch of 100 (~tens of ms, measured in the PR); a use in it still loses.
      awk '{ print $2 }' "$tmp/del" | tr '\n' '\0' | xargs -0 -n 100 sh -c 'm=$1; shift; find "$@" -type f -mmin +"$m" -exec rm -f {} +' sh "$protect_min" 2>/dev/null || :
      scan "$tmp/after"
      after=$(stats "$tmp/after")
    else
      after=$(awk -v t="$total" -v n="$(wc -l <"$tmp/all" | tr -d ' ')" \
        '{ t -= $1; n-- } END { printf "%d files %d MB, predicted", n, t / 2048 }' "$tmp/del")
    fi
  fi
fi

mode=apply
[ "$apply" = 1 ] || mode=dry-run
say "$mode cap=${cap_mb}MB before=[$before] after=[$after] selected=$removed"
exit 0
