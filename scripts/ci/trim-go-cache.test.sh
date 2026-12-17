#!/bin/sh
# Test trim-go-cache.sh against FAKE caches in a temp dir only. Run: sh scripts/ci/trim-go-cache.test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
# test-owned temp tree only: -rf is fine here, never on a real path
trap 'rm -rf "$T"' EXIT
unset GITHUB_ACTIONS GITHUB_REF
mkdir -p "$T/stub"
# stub go: `go env GOCACHE` prints $FAKE_GOCACHE, so the real cache is never consulted
printf '#!/bin/sh\nprintf "%%s\\n" "$FAKE_GOCACHE"\n' >"$T/stub/go"
chmod +x "$T/stub/go"
export PATH="$T/stub:$PATH"
S=$here/trim-go-cache.sh
now=$(date +%s)
n=0
fail() { echo "FAIL: $*"; exit 1; }

ts() { date -r "$1" +%Y%m%d%H%M.%S 2>/dev/null || date -d "@$1" +%Y%m%d%H%M.%S; }
# mkcache DIR: an empty but valid-looking Go cache
mkcache() {
  mkdir -p "$1/00" "$1/01" "$1/ff"
  echo 'This directory holds cached build artifacts from the Go build system.' >"$1/README"
}
# ent DIR/xx/name AGE_HOURS: a 1 MiB entry file with that age
ent() {
  dd if=/dev/zero of="$1" bs=1048576 count=1 2>/dev/null
  touch -t "$(ts $((now - $2 * 3600)))" "$1"
}
run() { FAKE_GOCACHE=$1 GO_CACHE_CAP_MB=$2 sh "${3:-$S}"; }
fresh() { n=$((n + 1)); c=$T/c$n; mkcache "$c"; }

# --- over cap: oldest first, stops as soon as under the cap ---
case_oldest() {
  fresh
  i=1
  while [ $i -le 10 ]; do ent "$c/0$((i % 2))/h$i-a" $((21 - i)); i=$((i + 1)); done # h1 oldest (20h) .. h10 (11h)
  run "$c" 6 "$1" >"$T/out"
  [ ! -e "$c/00/h2-a" ] && [ ! -e "$c/01/h1-a" ] && [ ! -e "$c/01/h3-a" ] && [ ! -e "$c/00/h4-a" ] || return 1
  i=5
  while [ $i -le 10 ]; do [ -e "$c/0$((i % 2))/h$i-a" ] || return 1; i=$((i + 1)); done
}
case_oldest "$S" || fail "over cap did not delete exactly the 4 oldest"
grep -q 'selected=4' "$T/out" || fail "summary line wrong: $(cat "$T/out")"
echo "PASS: over cap trims oldest first and stops under the cap"
echo "      $(cat "$T/out")"

# --- recent files survive even when still over cap ---
case_recent() {
  fresh
  i=1; while [ $i -le 4 ]; do ent "$c/00/old$i-a" 10; i=$((i + 1)); done
  i=1; while [ $i -le 6 ]; do ent "$c/01/new$i-d" 1; i=$((i + 1)); done
  run "$c" 2 "$1" >"$T/out"
  i=1; while [ $i -le 4 ]; do [ ! -e "$c/00/old$i-a" ] || return 1; i=$((i + 1)); done
  i=1; while [ $i -le 6 ]; do [ -e "$c/01/new$i-d" ] || return 1; i=$((i + 1)); done
}
case_recent "$S" || fail "a file under 3h old was touched, or old ones kept"
echo "PASS: files under 3h old survive even though the cache stays over cap"

# --- under cap: nothing happens ---
fresh
i=1; while [ $i -le 3 ]; do ent "$c/00/u$i-a" 50; i=$((i + 1)); done
run "$c" 100 >"$T/out"
i=1; while [ $i -le 3 ]; do [ -e "$c/00/u$i-a" ] || fail "under cap deleted u$i"; i=$((i + 1)); done
grep -q 'selected=0' "$T/out" || fail "under cap selected something"
echo "PASS: under cap does nothing"

# --- refusals: cap 0 and old files, so anything the script dared to do would show ---
refused() { grep -q 'refused' "$T/out" || fail "$1: not refused: $(cat "$T/out")"; }
bad=$T/notcache; mkdir -p "$bad/00"; ent "$bad/00/x-a" 50 # no README
run "$bad" 0 >"$T/out"; refused "non-cache dir"; [ -e "$bad/00/x-a" ] || fail "non-cache dir lost a file"
echo "PASS: refuses a dir that is not a Go cache"
nosub=$T/nosub; mkdir -p "$nosub/data"; cp "$bad/00/x-a" "$nosub/data/x-a"
echo 'This directory holds cached build artifacts from the Go build system.' >"$nosub/README"
run "$nosub" 0 >"$T/out"; refused "README but no hex dirs"; [ -e "$nosub/data/x-a" ] || fail "lost a file"
echo "PASS: refuses a README without two-hex-digit subdirectories"
real=$T/real; mkcache "$real"; ent "$real/00/s-a" 50
ln -s "$real" "$T/link"
run "$T/link" 0 >"$T/out"; refused "symlink"; [ -e "$real/00/s-a" ] || fail "symlink target lost a file"
echo "PASS: refuses a symlink even to a valid cache"
run "" 0 >"$T/out"; refused "empty"
echo "PASS: refuses an empty GOCACHE"
mkcache "$T/rel"; ent "$T/rel/00/r-a" 50
(cd "$T" && run rel 0 >"$T/out"); refused "relative"; [ -e "$T/rel/00/r-a" ] || fail "relative path lost a file"
echo "PASS: refuses a relative path"

# --- only entry files in two-hex subdirs go; everything else survives ---
fresh
mkdir -p "$c/fuzz" "$c/zz" "$c/00/sub" "$c/01/exe-d" "$T/mod"
for f in trim.txt testexpire.txt fuzz/corpus zz/h-a 00/notentry 00/h.tmp 00/sub/deep-a 01/exe-d/bin "../mod/x"; do
  echo keep >"$c/$f"; touch -t "$(ts $((now - 99 * 3600)))" "$c/$f"
done
ent "$c/00/gone-a" 99
run "$c" 0 >"$T/out"
[ ! -e "$c/00/gone-a" ] || fail "old entry kept at cap 0"
for f in README trim.txt testexpire.txt fuzz/corpus zz/h-a 00/notentry 00/h.tmp 00/sub/deep-a 01/exe-d/bin "../mod/x"; do
  [ -e "$c/$f" ] || fail "$f was deleted"
done
echo "PASS: README, trim.txt, testexpire.txt, fuzz, non-entry files, nested files and other dirs survive"

# --- dry run outside main in Actions; applies on main ---
fresh; ent "$c/00/d-a" 50
FAKE_GOCACHE=$c GO_CACHE_CAP_MB=0 GITHUB_ACTIONS=true GITHUB_REF=refs/pull/9/merge sh "$S" >"$T/out"
[ -e "$c/00/d-a" ] || fail "pull request run deleted a file"
grep -q 'dry-run' "$T/out" || fail "not reported as dry-run"
FAKE_GOCACHE=$c GO_CACHE_CAP_MB=0 GITHUB_ACTIONS=true GITHUB_REF=refs/heads/main sh "$S" >"$T/out"
[ ! -e "$c/00/d-a" ] || fail "main run did not delete"
echo "PASS: dry-run on a PR ref, deletes on refs/heads/main"

# --- an entry a build uses between scan and delete survives (the 3h guard holds at delete time) ---
# Hook: a `sort` on PATH that, after the real sort, refreshes the mtime of $RACE_TOUCH. The script
# sorts after its scan and before it deletes, so this is "a runner used it in between".
REAL_SORT=$(command -v sort); export REAL_SORT
mkdir -p "$T/hook"
printf '#!/bin/sh\n"$REAL_SORT" "$@" || exit $?\n[ -z "${RACE_TOUCH:-}" ] || touch "$RACE_TOUCH"\n' >"$T/hook/sort"
chmod +x "$T/hook/sort"
case_race() {
  fresh
  i=1; while [ $i -le 10 ]; do ent "$c/0$((i % 2))/h$i-a" $((21 - i)); i=$((i + 1)); done
  PATH="$T/hook:$PATH" RACE_TOUCH="$c/01/h1-a" run "$c" 6 "$1" >"$T/out"
  [ -e "$c/01/h1-a" ] || return 1                                   # refreshed: must survive
  [ ! -e "$c/00/h2-a" ] && [ ! -e "$c/01/h3-a" ] && [ ! -e "$c/00/h4-a" ] || return 1 # others still go
}
case_race "$S" || fail "an entry refreshed after the scan was deleted"
echo "PASS: an entry whose mtime is refreshed between scan and delete survives"

# --- negative control: break the guards, the same checks must go red ---
sed 's#xargs -0 .*#xargs -0 rm -f 2>/dev/null || :#' "$S" >"$T/mut-rm.sh"
cmp -s "$S" "$T/mut-rm.sh" && fail "negctl: mutation 0 changed nothing"
if case_race "$T/mut-rm.sh"; then fail "negctl: race check stayed green with plain rm"; fi
echo "PASS (negative control): with plain rm instead of the delete-time age check the refreshed entry is deleted"
sed 's/^protect_min=180$/protect_min=0/' "$S" >"$T/mut-recent.sh"
cmp -s "$S" "$T/mut-recent.sh" && fail "negctl: mutation 1 changed nothing"
if case_recent "$T/mut-recent.sh"; then fail "negctl: recent-file check stayed green with the 3h guard removed"; fi
echo "PASS (negative control): with the 3h guard removed the recent-file check goes red"
# (the hex-subdir probe is a second, accidental symlink guard: find does not follow one, so lift both)
grep -v '^\[ ! -L "\$dir" \]' "$S" | sed 's/find "\$dir" -mindepth 1/find -H "$dir" -mindepth 1/' >"$T/mut-link.sh"
cmp -s "$S" "$T/mut-link.sh" && fail "negctl: mutation 2 changed nothing"
FAKE_GOCACHE=$T/link GO_CACHE_CAP_MB=0 sh "$T/mut-link.sh" >/dev/null
[ ! -e "$real/00/s-a" ] || fail "negctl: symlink guard removal had no effect"
echo "PASS (negative control): with the symlink guard removed the symlink target is trimmed"
echo "ALL PASS"
