#!/bin/bash
# Offline test for merge-freshness.sh: a fake `gh` on PATH, no network.
# The fake returns what the script's --jq would print, so this tests the decision logic; the jq
# expressions themselves are checked by running the script against real PRs.
set -u
here="$(cd "$(dirname "$0")" && pwd -P)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/fx"
cat >"$tmp/bin/gh" <<'EOF'
#!/bin/sh
# fake gh: fixtures in $FX. runs: "wf created started"; commits: "date sha subject"
case "$*" in
  *actions/runs*) [ -f "$FX/runs.fail" ] && exit 1
    case "$*" in *run_started_at*) c=3 ;; *) c=2 ;; esac
    [ -f "$FX/runs" ] && awk -v c="$c" '{print $1, $c}' "$FX/runs"; exit 0 ;;
  *commits*) [ -f "$FX/commits.fail" ] && exit 1
    a="$*"; s=${a#*since=}; s=${s%%&*}
    awk -v s="$s" '$1>s{d=$1; $1=""; sub(/^ /,""); print}' "$FX/commits"; exit 0 ;;
  *pulls*) [ -f "$FX/pr.fail" ] && exit 1; cat "$FX/pr"; exit 0 ;;
esac
exit 1
EOF
chmod +x "$tmp/bin/gh"
export FX="$tmp/fx" PATH="$tmp/bin:$PATH"

fails=0
# check <name> <script> <want-exit> <want-substring> <runs> <commits> [fail-flag]
check() {
  rm -f "$FX"/*
  echo "open aaaaaaaaaaaa main" >"$FX/pr"
  [ -n "$5" ] && printf '%b' "$5" >"$FX/runs"
  printf '%b' "$6" >"$FX/commits"
  [ -n "${7:-}" ] && : >"$FX/$7"
  out=$(bash "$2" o/r 1); rc=$?
  if [ "$rc" = "$3" ] && [[ $out == *"$4"* ]]; then echo "ok   $1"; else
    echo "FAIL $1 (exit $rc): $out"; fails=$((fails+1)); fi
}
S="$here/merge-freshness.sh"
C1='2026-12-20T10:30:00Z c1c1c1c1 first\n2026-12-20T11:00:00Z c2c2c2c2 second\n'
R1='1 2026-12-20T10:00:00Z 2026-12-20T10:00:00Z\n'
RERUN='1 2026-12-20T08:00:00Z 2026-12-20T12:00:00Z\n'

check "fresh"                 "$S" 0 "fresh: checks ran" "$R1" '2026-12-20T09:00:00Z old0old0 older\n'
check "stale, 2 commits"      "$S" 0 "WARNING: main gained 2 commit(s)" "$R1" "$C1"
check "older workflow wins"   "$S" 0 "gained 1 commit(s)" '1 2026-12-20T08:00:00Z x\n2 2026-12-20T12:00:00Z x\n' '2026-12-20T10:00:00Z c1c1c1c1 mid\n'
check "latest run per workflow" "$S" 0 "fresh:" '1 2026-12-20T08:00:00Z x\n1 2026-12-20T13:00:00Z x\n2 2026-12-20T09:00:00Z x\n' '2026-12-20T08:30:00Z c1c1c1c1 early\n'
check "re-run: created_at old, run_started_at new" "$S" 0 "WARNING" "$RERUN" '2026-12-20T10:00:00Z c1c1c1c1 mid\n'
check "no runs yet"           "$S" 2 "cannot tell: no completed" "" "$C1"
check "runs API failure"      "$S" 2 "cannot tell: cannot read workflow runs" "$R1" "$C1" runs.fail
check "commits API failure"   "$S" 2 "cannot tell: cannot read main commits" "$R1" "$C1" commits.fail
check "PR API failure"        "$S" 2 "cannot tell: cannot read PR" "$R1" "$C1" pr.fail
bash "$S" bad x >/dev/null 2>&1; [ $? = 2 ] && echo "ok   usage error" || { echo "FAIL usage error"; fails=$((fails+1)); }

# Negative control: a mutant that reads run_started_at must call the re-run case fresh (wrong).
sed 's/\.created_at/.run_started_at/' "$S" >"$tmp/mutant.sh"
if grep -q run_started_at "$tmp/mutant.sh"; then
  check "NEGATIVE CONTROL (mutant misses the re-run)" "$tmp/mutant.sh" 0 "fresh:" "$RERUN" '2026-12-20T10:00:00Z c1c1c1c1 mid\n'
else echo "FAIL mutant not built"; fails=$((fails+1)); fi

[ "$fails" = 0 ] && echo "all passed" || { echo "$fails failed"; exit 1; }
