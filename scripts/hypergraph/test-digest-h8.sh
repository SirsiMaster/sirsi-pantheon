#!/bin/bash
# Regression check for the H8 guard: a LOCAL_ONLY field and the anchor reason that
# name paths under $HOME must not stop the local digest, and nothing EGRESS_SAFE
# may carry the home path. Usage: test-digest-h8.sh [path-to-digest-script]
set -u
SCRIPT="${1:-$(cd "$(dirname "$0")" && pwd)/sirsi-hypergraph-digest.sh}"
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
H="$T/h8user"
mkdir -p "$H/.local/bin"
cat >"$H/.local/bin/hypergraph" <<'STUB'
#!/bin/sh
case "$1 $2" in
  "status --repo") echo '{"events":3,"projected_repos":{"sirsi://x":3},"projected_types":{"a":3},"structure_freshness":[{"repo":"'"$HOME"'/Development/x","age_days":1}]}' ;;
  "hcs check") echo '{"healthy":false,"reason":"node refused; see '"$HOME"'/.sirsi/hedera.log","projection_path":"'"$HOME"'/.sirsi/hypergraph/projection.db"}' ;;
  "hcs status") echo "2 / 3 events anchored" ;;
esac
STUB
chmod +x "$H/.local/bin/hypergraph"

HOME="$H" bash "$SCRIPT" 2>"$T/stderr"
RC=$?
D="$H/.sirsi/hypergraph/digest.json"
fail() { echo "FAIL: $*"; cat "$H/.sirsi/logs/hypergraph-digest.log" "$T/stderr" 2>/dev/null; exit 1; }
[ "$RC" -eq 0 ] || fail "digest exited $RC"
[ -f "$D" ] || fail "no digest.json written"
python3 - "$D" "$H" <<'PY' || fail "egress-safe field leaks home"
import json, sys
body, home = json.load(open(sys.argv[1])), sys.argv[2]
safe = {"schema","produced_at","totals","per_type_event_counts","anchors","anchor_health","step_cost_ms","digest_sha256","structure_summary"}
leak = json.dumps({k: v for k, v in body.items() if k in safe})
assert home not in leak and "h8user" not in leak, leak
assert body["anchor_health"]["reason"] == "node refused; see ~/.sirsi/hedera.log", body["anchor_health"]
assert body["anchor_health"]["projection_path"] == "~/.sirsi/hypergraph/projection.db", body["anchor_health"]
PY

# Negative: the home path in an EGRESS_SAFE field must still be refused.
rm -f "$D"
sed -i '' 's|"projected_types":{"a":3}|"projected_types":{"'"'"'"$HOME"'"'"'":3}|' "$H/.local/bin/hypergraph"
HOME="$H" bash "$SCRIPT" 2>/dev/null && fail "guard let an EGRESS_SAFE home path through"
[ -f "$D" ] && fail "digest written despite leak"
echo "PASS: digest written; no home path in EGRESS_SAFE fields; real leak still refused"
