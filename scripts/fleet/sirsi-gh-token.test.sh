#!/bin/sh
# Test sirsi-gh-token with a throwaway key and a stub curl. Run: sh scripts/fleet/sirsi-gh-token.test.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
export HOME=$T; mkdir -p "$T/.sirsi" "$T/stub"
openssl genrsa -out "$T/.sirsi/fleet-app.pem" 2048 2>/dev/null
echo 12345 > "$T/.sirsi/fleet-app.id"
# stub curl: records the stdin header (the JWT), answers by URL (last arg)
cat > "$T/stub/curl" <<'EOF'
#!/bin/sh
for a; do u=$a; done
cat > "$HOME/jwt.hdr"
case "$u" in
  */installation) echo '{"id": 777, "app_id": 12345}' ;;
  */access_tokens) echo '{"token": "ghs_FAKE", "expires_at": "2099-01-01T00:00:00Z"}' ;;
esac
EOF
chmod +x "$T/stub/curl"
export PATH="$T/stub:$PATH"
fail() { echo "FAIL: $*"; exit 1; }
S="$here/sirsi-gh-token"

chmod 644 "$T/.sirsi/fleet-app.pem"
if sh "$S" >/dev/null 2>&1; then fail "accepted 0644 key"; fi
echo "PASS: refuses 0644 key"

chmod 600 "$T/.sirsi/fleet-app.pem"
[ "$(sh "$S")" = ghs_FAKE ] || fail "token not printed"
jwt=$(sed 's/^Authorization: Bearer //' "$T/jwt.hdr")
[ "$(printf '%s' "$jwt" | tr -cd . | wc -c | tr -d ' ')" = 2 ] || fail "JWT not 3 parts"
h=$(printf '%s' "$jwt" | cut -d. -f1 | tr '_-' '/+')
case $(( ${#h} % 4 )) in 2) h="$h==" ;; 3) h="$h=" ;; esac
printf '%s' "$h" | openssl base64 -d -A | grep -q '"alg":"RS256"' || fail "header not RS256"
echo "PASS: JWT has 3 parts, header RS256"

out=$(printf 'protocol=https\nhost=github.com\n\n' | sh "$S" git-credential get)
[ "$out" = "username=x-access-token
password=ghs_FAKE" ] || fail "credential output wrong: $out"
out=$(printf 'protocol=https\nhost=example.com\n\n' | sh "$S" git-credential get)
[ -z "$out" ] || fail "emitted creds for other host"
echo "PASS: git-credential github.com only"

# --- cache margin: reuse under 1800s old, re-mint at 1900s (fake token, temp HOME) ---
mkdir -p "$T/.sirsi/cache"
printf '%s ghs_CACHED\n' "$(( $(date +%s) - 1700 ))" > "$T/.sirsi/cache/fleet-gh-token"
[ "$(sh "$S")" = ghs_CACHED ] || fail "1700s-old cache not reused"
printf '%s ghs_CACHED\n' "$(( $(date +%s) - 1900 ))" > "$T/.sirsi/cache/fleet-gh-token"
[ "$(sh "$S")" = ghs_FAKE ] || fail "1900s-old cache reused (under 30 min left)"
echo "PASS: cache reused at 1700s, re-minted at 1900s"

# --- git-credential wants a fresher token than a plain call: git reads it before the push gate ---
cache_aged() { printf '%s ghs_CACHED\n' "$(( $(date +%s) - $1 ))" > "$T/.sirsi/cache/fleet-gh-token"; }
cred() { printf 'protocol=https\nhost=github.com\n\n' | sh "$S" git-credential get | sed -n 's/^password=//p'; }
cache_aged 600
[ "$(sh "$S")" = ghs_CACHED ] || fail "plain call did not reuse a 10-min-old token"
[ "$(cred)" = ghs_FAKE ] || fail "git-credential reused a 10-min-old token"
cache_aged 120
[ "$(sh "$S")" = ghs_CACHED ] || fail "plain call did not reuse a 2-min-old token"
[ "$(cred)" = ghs_CACHED ] || fail "git-credential did not reuse a 2-min-old token"
echo "PASS: git-credential re-mints after 300s, a plain call reuses until 1800s"

# --- install.sh (fresh HOME so the earlier fixtures stay untouched) ---
I="$here/install.sh"
H=$(mktemp -d); trap 'rm -rf "$T" "$H"' EXIT
mkdir -p "$H/.sirsi"
if HOME=$H GIT_CONFIG_GLOBAL=$H/gitconfig sh "$I" >/dev/null 2>&1; then fail "install ran without key"; fi
echo "PASS: install refuses without key"
echo dummy > "$H/.sirsi/fleet-app.pem"; chmod 600 "$H/.sirsi/fleet-app.pem"
printf 'export FOO=1' > "$H/.zshrc"   # no trailing newline on purpose
HOME=$H GIT_CONFIG_GLOBAL=$H/gitconfig sh "$I" >/dev/null 2>&1 || fail "install failed"
HOME=$H GIT_CONFIG_GLOBAL=$H/gitconfig sh "$I" >/dev/null 2>&1 || fail "install rerun failed"
for rc in .zshenv .zprofile .zshrc; do
  [ "$(grep -c 'sirsi-fleet gh wrapper' "$H/$rc")" = 1 ] || fail "$rc: marker not exactly once"
  [ "$(tail -n1 "$H/$rc")" = 'export PATH="$HOME/.sirsi/fleet-bin:$PATH"  # sirsi-fleet gh wrapper' ] || fail "$rc: PATH line not last/exact"
done
for f in gh sirsi-gh-token; do
  [ "$(readlink "$H/.sirsi/fleet-bin/$f")" = "$H/.sirsi/bin/$f" ] || fail "symlink $f wrong"
done
echo "PASS: install appends once to 3 rc files, creates symlinks"

# --- gh wrapper via the fleet-bin symlink: must skip itself, find the stub gh, and the token ---
mkdir -p "$H/real"; printf '#!/bin/sh\necho "real-gh token=$GH_TOKEN $*"\n' > "$H/real/gh"; chmod +x "$H/real/gh"
cp "$S" "$H/.sirsi/bin/sirsi-gh-token"; cp "$T/.sirsi/fleet-app.pem" "$T/.sirsi/fleet-app.id" "$H/.sirsi/"
out=$(HOME=$H PATH="$H/.sirsi/fleet-bin:$H/real:$T/stub:/usr/bin:/bin" "$H/.sirsi/fleet-bin/gh" repo view) || fail "wrapper failed"
[ "$out" = "real-gh token=ghs_FAKE repo view" ] || fail "wrapper output wrong: $out"
echo "PASS: gh wrapper resolves past its own symlink"

# --- sandbox hint: stderr only, on failure, when CODEX_SANDBOX is set or the network flag is 1 ---
mkdir -p "$H/fail"; printf '#!/bin/sh\necho "out $*"; echo Forbidden >&2; exit 3\n' > "$H/fail/gh"; chmod +x "$H/fail/gh"
P="$H/.sirsi/fleet-bin:$H/fail:$T/stub:/usr/bin:/bin"
run() { env -u CODEX_SANDBOX -u CODEX_SANDBOX_NETWORK_DISABLED "$@" HOME=$H PATH=$P "$H/.sirsi/fleet-bin/gh" pr view 2>"$H/err"; }
for v in CODEX_SANDBOX=seatbelt CODEX_SANDBOX_NETWORK_DISABLED=1; do
  rc=0; out=$(run "$v") || rc=$?
  [ "$rc" = 3 ] && [ "$out" = "out pr view" ] || fail "$v: rc/stdout changed ($rc, $out)"
  grep -q 'pr-readback' "$H/err" && grep -q Forbidden "$H/err" || fail "$v: no hint on stderr"
  case $out in *pr-readback*) fail "$v: hint leaked to stdout" ;; esac
done
rc=0; out=$(run CODEX_SANDBOX_NETWORK_DISABLED=0) || rc=$?
[ "$rc" = 3 ] && ! grep -q 'pr-readback' "$H/err" || fail "hint fired outside a sandbox"
echo "PASS: sandbox hint fires on failure for CODEX_SANDBOX or network flag, stderr only, rc/stdout unchanged"
