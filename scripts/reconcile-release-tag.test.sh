#!/usr/bin/env bash
set -euo pipefail
root="$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cat >"$tmp/bin/git" <<'MOCK'
#!/usr/bin/env bash
if [ "$1" = ls-remote ]; then
  case "${MOCK_REMOTE_MODE:-absent}" in
    exact) printf '%s\t%s\n' "$MOCK_REMOTE_SHA" "$4" ;;
    conflict) printf '%s\t%s\n' "ffffffffffffffffffffffffffffffffffffffff" "$4" ;;
    unknown) exit 1 ;;
    duplicate) printf '%s\t%s\n%s\t%s\n' "$MOCK_REMOTE_SHA" "$4" "$MOCK_REMOTE_SHA" "$4" ;;
    absent) : ;;
    *) exit 2 ;;
  esac
else echo "unexpected git command: $*" >&2; exit 2; fi
MOCK
chmod +x "$tmp/bin/git"
export PATH="$tmp/bin:$PATH" MOCK_REMOTE_SHA=0123456789abcdef0123456789abcdef01234567
check() {
  mode="$1" expected="$2"; rc=0
  output="$(MOCK_REMOTE_MODE="$mode" bash "$root/scripts/reconcile-release-tag.sh" origin refs/tags/v1.2.3 "$MOCK_REMOTE_SHA")" || rc=$?
  [ "$rc" = "$expected" ] || { echo "mode $mode: expected $expected got $rc ($output)" >&2; exit 1; }
}
check exact 0
check absent 3
check conflict 4
check unknown 5
check duplicate 5
echo 'release tag reconciliation: PASS'
