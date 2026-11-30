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
