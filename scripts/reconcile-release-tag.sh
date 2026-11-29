#!/usr/bin/env bash
# Return 0 for exact publication, 3 for confirmed absence, 4 for a conflicting
# tag object, and 5 when remote state cannot be established.
set -u
REMOTE="${1:-}"; REF="${2:-}"; EXPECTED="${3:-}"
[[ "$REF" =~ ^refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$ && "$EXPECTED" =~ ^[0-9a-f]{40}$ ]] || exit 5
out="$(git ls-remote --refs "$REMOTE" "$REF" 2>/dev/null)" || exit 5
if [ -z "$out" ]; then echo absent; exit 3; fi
if [ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" != 1 ]; then exit 5; fi
actual="$(printf '%s\n' "$out" | awk 'NR==1 {print $1}')"
if [ "$actual" = "$EXPECTED" ]; then echo published; exit 0; fi
echo conflict
exit 4
