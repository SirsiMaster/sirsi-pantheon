#!/bin/sh
# Idempotent per-Mac install of the fleet GitHub login helper.
# Does NOT touch the App key: the owner places ~/.sirsi/fleet-app.pem (0600) and ~/.sirsi/fleet-app.id.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
bin=$HOME/.sirsi/bin
mkdir -p "$bin"
for f in sirsi-gh-token gh signin-check.sh; do
  cmp -s "$here/$f" "$bin/$f" 2>/dev/null && { echo "unchanged: $bin/$f"; continue; }
  cp "$here/$f" "$bin/$f" && chmod 755 "$bin/$f" && echo "installed: $bin/$f"
done
key="credential.https://github.com.helper"
want="!$bin/sirsi-gh-token git-credential"
# git runs every matching helper in order and the first password wins, so a stale
# osxkeychain / gh helper would beat ours. Reset the list: ["", ours]. Generic credential.helper untouched.
cur=$(git config --global --get-all "$key" || true)
if [ "$cur" = "
$want" ]; then
  echo "unchanged: git $key"
else
  git config --global --unset-all "$key" || true
  git config --global --add "$key" "" && git config --global --add "$key" "$want" \
    && echo "set: git $key = [\"\", $want] (previous values removed: ${cur:-none})"
fi
[ "$(command -v gh 2>/dev/null)" = "$bin/gh" ] || echo "warning: $bin/gh is not first on PATH; interactive shells and launchd lanes will still use the personal gh (no rc/plist edited)"
[ -f "$HOME/.sirsi/fleet-app.pem" ] || echo "note: key not present yet (owner step): $HOME/.sirsi/fleet-app.pem"
