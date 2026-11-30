#!/usr/bin/env bash
# Compare-and-set a single 100% Cloud Run serving revision. The replace request
# carries metadata.resourceVersion from the same read used to validate EXPECTED,
# so a competing service update is rejected instead of overwritten.
set -euo pipefail
EXPECTED="${1:-}"; TARGET="${2:-}"; PROJECT="${3:-sirsi-nexus-live}"; REGION="${4:-us-central1}"
valid_revision() { [[ "$1" =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]]; }
valid_revision "$EXPECTED" && valid_revision "$TARGET" || { echo "traffic: valid expected and target revisions are required" >&2; exit 2; }
ROOT="$(git rev-parse --show-toplevel)"
RP=(--project="$PROJECT" --region="$REGION")
service="$(gcloud run services describe sirsi-router "${RP[@]}" --format=json)" || { echo "traffic: service read failed" >&2; exit 1; }
version="$(jq -er '
  if .metadata.name != "sirsi-router" or (.metadata.resourceVersion | type) != "string" or (.metadata.resourceVersion | length) == 0 then error("missing service version") else .metadata.resourceVersion end
' <<<"$service")" || { echo "traffic: missing service version; no update attempted" >&2; exit 1; }
current="$(jq -er '
  if (.status.traffic | type) != "array" then error("missing status traffic") else .status.traffic end
  | if all(.[]; type == "object" and (.revisionName | type == "string" and length > 0) and (((.percent | type) == "number" and .percent >= 0 and .percent <= 100 and (.percent | floor) == .percent) or .percent == null) and ((.tag == null) or (.tag | type == "string" and length > 0))) then . else error("invalid status traffic") end
  | [ .[] | select((.percent // 0) > 0) ]
  | if length == 1 and .[0].percent == 100 and (.[0].revisionName | type == "string") then .[0].revisionName else error("serving target is split or unknown") end
' <<<"$service")" || { echo "traffic: serving target is split or unknown; no update attempted" >&2; exit 1; }
generation_ok="$(jq -er '
  if ((.metadata.generation | type) == "string" or (.metadata.generation | type) == "number") and
     ((.status.observedGeneration | type) == "string" or (.status.observedGeneration | type) == "number") and
     (.metadata.generation | tostring) == (.status.observedGeneration | tostring)
  then "yes" else error("service reconciliation is incomplete") end
' <<<"$service")" || { echo "traffic: desired and observed service generations differ; no update attempted" >&2; exit 1; }
spec_current="$(jq -er '
  if (.spec.traffic | type) != "array" then error("missing desired traffic") else .spec.traffic end
  | if all(.[]; type == "object" and (.revisionName | type == "string" and length > 0) and (((.percent | type) == "number" and .percent >= 0 and .percent <= 100 and (.percent | floor) == .percent) or .percent == null) and ((.tag == null) or (.tag | type == "string" and length > 0))) then . else error("invalid desired traffic") end
  | [ .[] | select((.percent // 0) > 0 and .tag == null) ]
  | if length == 1 and .[0].percent == 100 then .[0].revisionName else error("desired traffic is split or floating") end
' <<<"$service")" || { echo "traffic: desired traffic is not a fixed 100% revision; no update attempted" >&2; exit 1; }
[ "$spec_current" = "$current" ] || { echo "traffic: desired revision $spec_current disagrees with serving revision $current; no update attempted" >&2; exit 1; }
[ "$current" = "$TARGET" ] && { echo "traffic: target $TARGET already serves 100% with reconciled desired state"; exit 0; }
[ "$current" = "$EXPECTED" ] || { echo "traffic: expected $EXPECTED, observed $current; no update attempted" >&2; exit 1; }
manifest="$(mktemp)"
trap 'rm -f "$manifest"' EXIT
jq -e --arg expected "$EXPECTED" --arg target "$TARGET" --arg version "$version" '
  if .metadata.name != "sirsi-router" or .metadata.resourceVersion != $version or (.spec.traffic | type) != "array" then error("invalid service spec") else . end
  | .spec.traffic as $traffic
  | if ($traffic | all(.[]; type == "object" and (.revisionName | type == "string" and length > 0) and (((.percent | type == "number" and . >= 0 and . <= 100 and floor == .)) or .percent == null) and ((.tag == null) or (.tag | type == "string" and length > 0)))) then . else error("invalid configured traffic") end
  | if ([ $traffic[] | select(.revisionName == $expected and .tag == null and .percent == 100) ] | length) != 1 then error("expected untagged serving revision absent from spec") else . end
  | .spec.traffic = ([ $traffic[] | if .tag != null then . else .percent = (if .revisionName == $target then 100 else 0 end) end ] | if any(.[]; .revisionName == $target and .tag == null) then . else . + [{revisionName:$target,percent:100}] end)
  | {apiVersion:(.apiVersion // "serving.knative.dev/v1"),kind:(.kind // "Service"),metadata:({name:.metadata.name,namespace:.metadata.namespace,resourceVersion:.metadata.resourceVersion,labels:(.metadata.labels // {}),annotations:(.metadata.annotations // {})}|with_entries(select(.value != null))),spec:.spec}
' <<<"$service" >"$manifest" || { echo "traffic: cannot construct version-bound update; no update attempted" >&2; exit 1; }
replace_rc=0
gcloud run services replace "$manifest" "${RP[@]}" --quiet || replace_rc=$?
observed="$(bash "$ROOT/scripts/router-service/traffic-target.sh" "${RP[@]}")" || { echo "traffic: post-update readback failed (replace exit $replace_rc)" >&2; exit 1; }
if [ "$observed" != "$TARGET" ]; then
  echo "traffic: expected $TARGET after version-bound update, observed $observed (replace exit $replace_rc)" >&2
  exit 1
fi
echo "traffic: verified $TARGET serves 100% (replace exit $replace_rc)"
