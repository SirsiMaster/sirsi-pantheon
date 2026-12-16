#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
source_path="${1:-$root/scripts/release-train.sh}"
verify() {
  if grep -Eq 'launchctl[[:space:]]+(kickstart|bootout|stop|kill)|MAAT_WINDOW_OVERRIDE[[:space:]]*=' "$1"; then
    echo 'release train must not force controller retirement or override a measurement window' >&2
    return 1
  fi
  grep -q 'consumer continuity and loaded-controller adoption require independent verification' "$1" || return 1
  grep -q 'cask CLI self-reported' "$1" || return 1
  grep -q 'sirsi router send --from sirsi-software-admin --to claude-home' "$1" || return 1
  grep -q 'REQUIRE_PREVIOUS=1 bash scripts/router-service/stage.sh' "$1" || return 1
  grep -q 'automatic rollback is suppressed' "$1" || return 1
  grep -q 'RELEASE_PUBLISHED=1' "$1" || return 1
  grep -q 'RELEASE_PUBLICATION_UNKNOWN=1' "$1" || return 1
  grep -q 'reconcile-release-tag.sh' "$1" || return 1
  local unknown push published clear
  unknown="$(grep -n '^RELEASE_PUBLICATION_UNKNOWN=1$' "$1" | tail -1 | cut -d: -f1)"
  push="$(grep -n '^if ! git push -q origin' "$1" | cut -d: -f1)"
  published="$(grep -n '^RELEASE_PUBLISHED=1$' "$1" | tail -1 | cut -d: -f1)"
  clear="$(grep -n '^RELEASE_PUBLICATION_UNKNOWN=0$' "$1" | tail -1 | cut -d: -f1)"
  [ -n "$unknown" ] && [ -n "$push" ] && [ -n "$published" ] && [ -n "$clear" ] && [ "$unknown" -lt "$push" ] && [ "$push" -lt "$published" ] && [ "$published" -lt "$clear" ] || return 1
  grep -q 'attempting version-checked rollback' "$1" || return 1
  grep -q 'rollback-serving.sh' "$1" || return 1
  if grep -q 'sirsi router send --from ra ' "$1"; then
    echo 'release receipt must not impersonate Ra from a scoped publisher session' >&2
    return 1
  fi
}
# Exercise the exact former hazards without invoking launchctl or git push.
for unsafe in 'launchctl kickstart -k gui/501/ai.sirsi.router.wake.example' 'MAAT_WINDOW_OVERRIDE=1 git push origin main'; do
  if verify <(printf '%s\n' "$unsafe") 2>/dev/null; then
    echo 'unsafe release control unexpectedly passed its negative control' >&2
    exit 1
  fi
done
verify "$source_path"
grep -q 'rollback-serving.sh' "$root/scripts/router-service/stage.sh"
echo 'release consumer preservation: PASS'
