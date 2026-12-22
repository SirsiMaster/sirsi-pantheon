#!/bin/sh
# Installs the reviewed sirsi_mail.py for the claude-mail lane and verifies the copy.
# Usage: scripts/install_sirsi_mail.sh KEYFILE   (absolute path of the robot service-account JSON; never read here)
set -eu
KEY="${1:-}"
[ -n "$KEY" ] && [ -f "$KEY" ] || { echo "usage: $0 KEYFILE (absolute path of a regular file)" >&2; exit 2; }
case "$KEY" in /*) ;; *) echo "refused: KEYFILE must be an absolute path" >&2; exit 2 ;; esac
case "$KEY" in *\'*) echo "refused: KEYFILE must not contain a single quote" >&2; exit 2 ;; esac
PY="$HOME/.sirsi/mail-venv/bin/python"
[ -x "$PY" ] || { echo "refused: $PY missing; create a venv there with google-auth and google-api-python-client" >&2; exit 2; }
SRC="$(dirname "$0")/sirsi_mail.py"; DST="$HOME/.sirsi/bin/sirsi_mail.py"
install -d -m 700 "$HOME/.sirsi/bin" "$HOME/.sirsi/state" "$HOME/.sirsi/handoff/claude-mail"
install -d "$HOME/.local/bin"
install -m 644 "$SRC" "$DST"
W="$HOME/.local/bin/sirsi-mail"
printf '#!/bin/sh\nSIRSI_MAIL_KEY='"'%s'"' exec "$HOME/.sirsi/mail-venv/bin/python" "$HOME/.sirsi/bin/sirsi_mail.py" "$@"\n' "$KEY" > "$W"
chmod 755 "$W"
cmp "$SRC" "$DST" || { echo "refused: installed copy differs from source" >&2; exit 1; }
echo "installed copy matches source"
shasum -a 256 "$SRC" "$DST"
