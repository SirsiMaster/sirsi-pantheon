#!/bin/sh
# Alert-only, read-only sign-in check. One line per service; exit 1 if any present one is DEAD.
rc=0
here=$(cd "$(dirname "$0")" && pwd)
dead() { rc=1; }

if command -v gh >/dev/null 2>&1; then
  # An App installation token gets 403 on `gh api user`; probe a repo instead.
  if gh api "repos/${SIRSI_FLEET_OWNER:-SirsiMaster}/sirsi-pantheon" -q .full_name >/dev/null 2>&1; then echo "github: OK (via $(command -v gh))"
  else echo "github: DEAD (401)"; dead; fi
else echo "github: absent"; fi

if command -v gcloud >/dev/null 2>&1; then
  if gcloud auth print-access-token >/dev/null 2>&1; then
    echo "gcloud: OK ($(gcloud config get-value account 2>/dev/null))"
  else echo "gcloud: DEAD"; dead; fi
else echo "gcloud: absent"; fi

if command -v firebase >/dev/null 2>&1; then
  if firebase projects:list >/dev/null 2>&1; then echo "firebase: OK"
  else echo "firebase: DEAD"; dead; fi
else echo "firebase: absent"; fi

tok=$HOME/.sirsi/bin/sirsi-gh-token; [ -x "$tok" ] || tok=$here/sirsi-gh-token
if [ -f "${SIRSI_FLEET_KEY_FILE:-$HOME/.sirsi/fleet-app.pem}" ]; then
  if "$tok" >/dev/null 2>&1; then echo "fleet-app: OK"; else echo "fleet-app: DEAD"; dead; fi
else echo "fleet-app: absent"; fi

exit $rc
