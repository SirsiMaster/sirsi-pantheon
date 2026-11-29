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
# --get-all so other helpers (e.g. gh's) stay; only add ours if absent.
if git config --global --get-all "$key" | grep -qxF "$want"; then
  echo "unchanged: git $key"
else
  git config --global --add "$key" "$want" && echo "added: git $key = $want"
fi
[ -f "$HOME/.sirsi/fleet-app.pem" ] || echo "note: key not present yet (owner step): $HOME/.sirsi/fleet-app.pem"
