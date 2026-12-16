#!/usr/bin/env bash
# Remove one staged tag with a resourceVersion compare-and-set. Refuse if the
# service is reconciling, the serving revision changed, or tag ownership is not
# exactly the expected revision.
set -euo pipefail
TAG="${1:-}"; EXPECTED="${2:-}"; PROJECT="${3:-sirsi-nexus-live}"; REGION="${4:-us-central1}"
[[ "$TAG" =~ ^s-[0-9a-f]{24}$ && "$EXPECTED" =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "tag removal: valid staged tag and expected revision required" >&2; exit 2; }
ROOT="$(git rev-parse --show-toplevel)"
RP=(--project="$PROJECT" --region="$REGION")
service="$(gcloud run services describe sirsi-router "${RP[@]}" --format=json)" || { echo "tag removal: service read failed" >&2; exit 1; }
version="$(jq -er '
  if .metadata.name != "sirsi-router" or (.metadata.resourceVersion|type)!="string" or (.metadata.resourceVersion|length)==0 then error("missing resourceVersion") else .metadata.resourceVersion end
' <<<"$service")" || { echo "tag removal: missing resourceVersion" >&2; exit 1; }
jq -e --arg tag "$TAG" --arg expected "$EXPECTED" '
  def coherent_gen:
    ((.metadata.generation|type)=="number" or (.metadata.generation|type)=="string") and
    ((.status.observedGeneration|type)=="number" or (.status.observedGeneration|type)=="string") and
    (.metadata.generation|tostring)==(.status.observedGeneration|tostring);
  def valid_traffic:
    type=="array" and all(.[]; type=="object" and
      (.revisionName|type)=="string" and (.revisionName|test("^[a-z]([-a-z0-9]*[a-z0-9])?$")) and
      (((.percent|type)=="number" and .percent>=0 and .percent<=100 and (.percent|floor)==.percent) or
       .percent==null) and
      ((.tag==null) or ((.tag|type)=="string" and (.tag|length)>0)));
  if (coherent_gen|not) then error("service generation is not observed")
  elif (.spec.traffic|valid_traffic|not) or (.status.traffic|valid_traffic|not) then error("invalid service traffic")
  elif ([.status.traffic[]|select(.percent>0)] as $s | ($s|length)==1 and $s[0].percent==100 and $s[0].revisionName==$expected | not) then error("serving revision changed")
  elif ([.spec.traffic[]|select(.percent>0)] as $s | ($s|length)==1 and $s[0].percent==100 and $s[0].revisionName==$expected | not) then error("desired serving revision changed")
  elif ([.spec.traffic[]|select(.tag==$tag)]|length)!=1 then error("staged tag is absent or ambiguous")
  elif ([.spec.traffic[]|select(.tag==$tag)][0].revisionName)!=$expected then error("staged tag belongs to another revision")
  else . end
' <<<"$service" >/dev/null || { echo "tag removal: state is not safe; no update attempted" >&2; exit 1; }
manifest="$(mktemp)"
trap 'rm -f "$manifest"' EXIT
jq -e --arg tag "$TAG" --arg version "$version" '
  if .metadata.resourceVersion!=$version or .metadata.name!="sirsi-router" then error("stale service snapshot") else . end
  | .spec.traffic |= map(select(.tag!=$tag))
  | {apiVersion:(.apiVersion//"serving.knative.dev/v1"),kind:(.kind//"Service"),metadata:({name:.metadata.name,namespace:.metadata.namespace,resourceVersion:.metadata.resourceVersion,labels:(.metadata.labels//{}),annotations:(.metadata.annotations//{})}|with_entries(select(.value!=null))),spec:.spec}
' <<<"$service" >"$manifest" || { echo "tag removal: cannot build versioned manifest" >&2; exit 1; }
replace_rc=0
gcloud run services replace "$manifest" "${RP[@]}" --quiet || replace_rc=$?
after="$(gcloud run services describe sirsi-router "${RP[@]}" --format=json)" || { echo "tag removal: readback failed (replace exit $replace_rc)" >&2; exit 1; }
jq -e --arg tag "$TAG" --arg expected "$EXPECTED" '
  ((.metadata.generation|tostring)==(.status.observedGeneration|tostring)) and
  ([.status.traffic[]|select(.percent>0)] as $s | ($s|length)==1 and $s[0].percent==100 and $s[0].revisionName==$expected) and
  ([.spec.traffic[]|select(.tag==$tag)]|length)==0 and
  ([.status.traffic[]|select(.tag==$tag)]|length)==0
' <<<"$after" >/dev/null || { echo "tag removal: desired/observed readback not verified (replace exit $replace_rc)" >&2; exit 1; }
echo "tag removal: verified $TAG removed while $EXPECTED remains serving (replace exit $replace_rc)"
