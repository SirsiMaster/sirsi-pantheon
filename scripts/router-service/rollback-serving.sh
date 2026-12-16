#!/usr/bin/env bash
# Restore a prior Cloud Run revision only by compare-and-set against the exact
# failed revision read in the same versioned Cloud Run service update.
set -uo pipefail
NEW="${1:-}"; PREV="${2:-}"; PROJECT="${3:-sirsi-nexus-live}"; REGION="${4:-us-central1}"
ROOT="$(git rev-parse --show-toplevel)" || exit 2
valid_revision() { [[ "$1" =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]]; }
valid_revision "$NEW" && valid_revision "$PREV" || { echo "rollback: valid NEW and PREV revisions are required" >&2; exit 2; }
RP=(--project="$PROJECT" --region="$REGION")
bash "$ROOT/scripts/router-service/set-traffic-target.sh" "$NEW" "$PREV" "$PROJECT" "$REGION"
