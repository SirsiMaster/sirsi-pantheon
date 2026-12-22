#!/bin/sh
# Publish this Mac's Ma'at defer state for runner-quiet-window.sh's file mode (MAAT_HOOK_DEFER_FILE),
# so CI users need no router credential. Run by a user who has one: under launchd every 30 s, or with
# --loop. Writes only defer, holder, regime, est_end and checked_at, atomically, mode 0644.
# If the Ma'at call fails nothing is written: the file goes stale and hooks stop waiting.
#
# Usage: maat-defer-publish.sh <machine> <out-path> [--loop]
# Env: MAAT_HOOK_SIRSI (binary).

machine=${1:-}
dest=${2:-}
[ -n "$machine" ] && [ -n "$dest" ] || { echo "usage: maat-defer-publish.sh <machine> <out-path> [--loop]" >&2; exit 2; }
sirsi=${MAAT_HOOK_SIRSI:-$(command -v sirsi 2>/dev/null)}
[ -n "$sirsi" ] || sirsi=$HOME/.local/bin/sirsi

# field NAME: first "NAME": "value" in $reply (empty when there is no reservation)
field() { printf '%s\n' "$reply" | grep -o "\"$1\": *\"[^\"]*\"" | head -1 | sed 's/^[^:]*: *"//; s/"$//' | tr -d '\\'; }

publish() {
  # cut off after 20 s so a hung call cannot wedge the loop or launchd
  reply=$(perl -e 'alarm 20; exec @ARGV or exit 127' "$sirsi" maat should-defer "$machine" --json 2>/dev/null)
  case $? in 0) defer=false ;; 97) defer=true ;; *) return 1 ;; esac
  tmp=$(mktemp "$dest.XXXXXX") || return 1
  printf '{"defer": %s, "holder": "%s", "regime": "%s", "est_end": "%s", "checked_at": "%s"}\n' \
    "$defer" "$(field holder)" "$(field regime)" "$(field est_end)" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$tmp" &&
    chmod 644 "$tmp" && mv -f "$tmp" "$dest" || { rm -f "$tmp"; return 1; }
}

if [ "${3:-}" = --loop ]; then
  while :; do
    publish
    sleep 30
  done
fi
publish
