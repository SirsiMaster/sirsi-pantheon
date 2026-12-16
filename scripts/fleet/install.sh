#!/bin/sh
# Idempotent per-Mac install of the fleet GitHub login helper.
# Does NOT touch the App key: the owner places ~/.sirsi/fleet-app.pem (0600) and ~/.sirsi/fleet-app.id.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
bin=$HOME/.sirsi/bin
[ -f "$HOME/.sirsi/fleet-app.pem" ] || { echo "refusing: $HOME/.sirsi/fleet-app.pem missing; resetting the git credential helper without a key would break pushes" >&2; exit 1; }
mkdir -p "$bin"
for f in sirsi-gh-token gh signin-check.sh; do
  cmp -s "$here/$f" "$bin/$f" 2>/dev/null && { echo "unchanged: $bin/$f"; continue; }
  cp "$here/$f" "$bin/$f" && chmod 755 "$bin/$f" && echo "installed: $bin/$f"
done
fb=$HOME/.sirsi/fleet-bin
mkdir -p "$fb"
for f in gh sirsi-gh-token; do
  ln -sfn "$bin/$f" "$fb/$f" && echo "linked: $fb/$f -> $bin/$f"
done
# Last line of every zsh rc: Homebrew shellenv in .zprofile/.zshrc re-prepends /opt/homebrew/bin.
# Only fleet-bin goes on PATH, never ~/.sirsi/bin (stale binaries).
for rc in .zshenv .zprofile .zshrc; do
  if grep -q "sirsi-fleet gh wrapper" "$HOME/$rc" 2>/dev/null; then echo "unchanged: ~/$rc"; continue; fi
  if [ -s "$HOME/$rc" ] && [ -n "$(tail -c1 "$HOME/$rc")" ]; then echo >> "$HOME/$rc"; fi
  echo 'export PATH="$HOME/.sirsi/fleet-bin:$PATH"  # sirsi-fleet gh wrapper' >> "$HOME/$rc"
  echo "appended PATH line: ~/$rc"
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
got=$(zsh -lc 'command -v gh' 2>/dev/null | tail -n1 || true)
if [ "$got" = "$fb/gh" ]; then echo "login shell: fleet-bin/gh wins ($got)"
else echo "warning: login shell resolves gh to ${got:-nothing}, not $fb/gh"; fi
