#!/usr/bin/env bash
# Fixtures for scripts/release-check-modcache.sh. Everything lives in a temp dir:
# a fake private module served from a file:// proxy, a temp GOMODCACHE, no network
# and never the real ~/go/pkg/mod or the real release cache.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
T=$(mktemp -d "${TMPDIR:-/tmp}/release-modcache-test.XXXXXXXX")
trap 'chmod -R u+w "$T"; rm -rf "$T"' EXIT
MOD=github.com/SirsiMaster/sirsi-inference
V=$T/proxy/github.com/!sirsi!master/sirsi-inference/@v
mkdir -p "$V" "$T/proj"
printf 'module %s\n\ngo 1.22\n' "$MOD" > "$T/fake.mod"
cp "$T/fake.mod" "$V/v1.0.0.mod"
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}' > "$V/v1.0.0.info"
python3 -I -B - "$V/v1.0.0.zip" "$MOD@v1.0.0" "$T/fake.mod" <<'PY'
import sys, zipfile
out, prefix, mod = sys.argv[1:]
with zipfile.ZipFile(out, 'w') as z:
    z.write(mod, prefix + '/go.mod')
    z.writestr(prefix + '/x.go', 'package inference\n')
PY
printf 'module example.test/fx\n\ngo 1.22\n\nrequire %s v1.0.0\n' "$MOD" > "$T/proj/go.mod"
# Fill a temp cache (and go.sum) through the file proxy: a complete cache.
printf 'package fx\n\nimport _ "%s"\n' "$MOD" > "$T/proj/fx.go"
(cd "$T/proj" && GOMODCACHE="$T/full" GOPROXY="file://$T/proxy" GOSUMDB=off go mod tidy && GOMODCACHE="$T/full" GOPROXY="file://$T/proxy" GOSUMDB=off go mod download)
grep -q "$MOD v1.0.0 h1:" "$T/proj/go.sum"

check() { # check <GOMODCACHE>
  PANTHEON_CI_PRIVATE_CACHE_ONLY=1 GOMODCACHE="$1" bash "$ROOT/scripts/ci-private-sdk.sh" bash "$ROOT/scripts/release-check-modcache.sh" "$T/proj"
}
check "$T/full" > /dev/null || { echo 'FAIL: complete cache must pass' >&2; exit 1; }
if err=$(check "$T/empty" 2>&1); then echo 'FAIL: cache without the private module must fail' >&2; exit 1; fi
grep -q "release preflight: private module $MOD is missing from release module cache $T/empty" <<< "$err" || { echo "FAIL: no clear miss line: $err" >&2; exit 1; }
grep -q 'scripts/release-prime-modcache.sh' <<< "$err" || { echo 'FAIL: miss line does not name the fixing script' >&2; exit 1; }
cp "$T/proj/go.sum" "$T/go.sum.good"
sed -i.bak 's/ h1:[^ ]*$/ h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=/' "$T/proj/go.sum"
if check "$T/full" > /dev/null 2>&1; then echo 'FAIL: go.sum mismatch must fail' >&2; exit 1; fi
cp "$T/go.sum.good" "$T/proj/go.sum"
check "$T/full" > /dev/null || { echo 'FAIL: restored go.sum must pass' >&2; exit 1; }

# release-prime-modcache.sh must refuse, before any priming, when the installed Ma'at
# supervisor is missing, not executable, or differs from the commit's admitted-run.py.
# Temp repo + temp HOME: never the real ~/.local/bin or ~/.sirsi/release-modcache.
# A git hook exports GIT_DIR; without this the fixture commits would hit the real repo.
unset $(git rev-parse --local-env-vars)
P=$T/prime; H=$T/home; mkdir -p "$P/cmd/x" "$P/scripts/maat" "$H/.local/bin"
printf 'module example.test/p\n\ngo 1.22\n' > "$P/go.mod"; : > "$P/go.sum"
printf 'package main\n\nfunc main() {}\n' > "$P/cmd/x/main.go"
printf '#!/bin/sh\necho supervisor\n' > "$P/scripts/maat/admitted-run.py"
git -C "$P" init -q && git -C "$P" add . && git -C "$P" -c user.name=t -c user.email=t@example.invalid commit -qm fx
printf '# dirty working tree must not count\n' >> "$P/scripts/maat/admitted-run.py"
SUP=$H/.local/bin/sirsi-maat-run
prime() { (cd "$P" && HOME="$H" bash "$ROOT/scripts/release-prime-modcache.sh" HEAD 2>&1); }
no_prime() { [[ ! -e $H/.sirsi/release-modcache ]] || { echo "FAIL: $1: priming started" >&2; exit 1; }; }
if err=$(prime); then echo 'FAIL: missing supervisor must fail' >&2; exit 1; fi
grep -q 'sirsi-maat-run' <<< "$err" || { echo "FAIL: missing: no clear line: $err" >&2; exit 1; }
no_prime missing
git -C "$P" show HEAD:scripts/maat/admitted-run.py > "$SUP"; chmod 600 "$SUP"
if err=$(prime); then echo 'FAIL: non-executable supervisor must fail' >&2; exit 1; fi
no_prime non-executable
printf '# old\n' >> "$SUP"; chmod 700 "$SUP"
if err=$(prime); then echo 'FAIL: differing supervisor must fail' >&2; exit 1; fi
grep -q 'does not match' <<< "$err" && grep -q 'scripts/maat/README.md' <<< "$err" || { echo "FAIL: differ: no clear fix line: $err" >&2; exit 1; }
no_prime differing
git -C "$P" show HEAD:scripts/maat/admitted-run.py > "$SUP"
out=$(prime) || { echo "FAIL: matching supervisor must proceed: $out" >&2; exit 1; }
grep -q 'complete for' <<< "$out" || { echo "FAIL: matching: no completion line: $out" >&2; exit 1; }
echo 'release modcache preflight fixtures PASS'
