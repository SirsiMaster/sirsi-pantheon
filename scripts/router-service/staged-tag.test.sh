#!/usr/bin/env bash
# Entire stage entry point with synthetic commands only; never calls real gcloud.
set -euo pipefail
ROOT=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
export REAL_GIT="$(command -v git)" CALLS="$tmp/calls" DEPLOYED="$tmp/deployed" PROBED="$tmp/probed" TAG_FILE="$tmp/tag" REV_FILE="$tmp/revision" SHIFTED="$tmp/shifted" SPEC_STATE="$tmp/spec" MOCK_VERSION_STATE="$tmp/version" REPLACE_COUNT="$tmp/replace-count"
export PATH="$tmp/bin:$PATH"
cat >"$tmp/bin/git" <<'MOCK'
#!/usr/bin/env bash
if [ "${1:-}" = -C ] && [ "${3:-}" = status ]; then exit 0; fi
exec "$REAL_GIT" "$@"
MOCK
cat >"$tmp/bin/go" <<'MOCK'
#!/usr/bin/env bash
printf 'go %s\n' "$*" >>"$CALLS"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then
    printf '#!/bin/sh\nexit 0\n' >"$2"
    chmod 0700 "$2"
    exit 0
  fi
  shift
done
echo 'mock build omitted -o' >&2
exit 88
MOCK
cat >"$tmp/bin/curl" <<'MOCK'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"$CALLS"
touch "$PROBED"
printf 200
MOCK
cat >"$tmp/bin/gcloud" <<'MOCK'
#!/usr/bin/env bash
printf 'gcloud %s\n' "$*" >>"$CALLS"
case "$*" in
  'run services list '*) if [ "${SERVICE_ABSENT:-0}" = 1 ]; then printf '%s\n' '[]'; else printf '%s\n' '[{"metadata":{"name":"sirsi-router"}}]'; fi ;;
  'run services describe sirsi-router '*)
    if [ -e "$SHIFTED" ]; then
      target="$(<"$SHIFTED")"
      version="$(<"$MOCK_VERSION_STATE")"
      spec="$(<"$SPEC_STATE")"; generation="${version#v}"
      jq -cn --arg target "$target" --arg version "$version" --argjson generation "$generation" --argjson traffic "$spec" '{apiVersion:"serving.knative.dev/v1",kind:"Service",metadata:{name:"sirsi-router",namespace:"demo",resourceVersion:$version,generation:$generation},spec:{traffic:$traffic},status:{observedGeneration:$generation,traffic:$traffic}}'
    elif [ ! -e "$DEPLOYED" ]; then printf '%s\n' "$BEFORE"
    else
      if [ ! -e "$PROBED" ]; then value="$FIRST"; else [ "${FINAL_ERROR:-0}" = 0 ] || exit 1; value="$FINAL"; fi
      tag=$(<"$TAG_FILE"); revision=$(<"$REV_FILE")
      value=${value//__tag__/$tag}; value=${value//__revision__/$revision}
      jq -c '.metadata.resourceVersion="v1"' <<<"$value"
    fi ;;
  'run deploy sirsi-router '*)
    while [ "$#" -gt 0 ]; do
      case "$1" in --tag) printf '%s' "$2" >"$TAG_FILE"; shift ;; --revision-suffix) printf 'sirsi-router-%s' "$2" >"$REV_FILE"; shift ;; esac
      shift
    done
    tag=$(<"$TAG_FILE"); service=sirsi-router
    [ $((${#tag} + ${#service})) -le 46 ] || { echo 'traffic tag and service name exceed Cloud Run limit' >&2; exit 1; }
    touch "$DEPLOYED" ;;
  'run services replace '*)
    manifest="$4"; supplied=$(jq -r '.metadata.resourceVersion' "$manifest")
    current=v1; [ ! -f "$MOCK_VERSION_STATE" ] || current="$(<"$MOCK_VERSION_STATE")"
    count=0; [ ! -f "$REPLACE_COUNT" ] || count="$(<"$REPLACE_COUNT")"; count=$((count + 1)); printf '%s\n' "$count" >"$REPLACE_COUNT"
    if [ "${MOCK_TAG_REMOVE_RACE:-0}" = 1 ] && [ "$count" = 2 ]; then printf 'v99\n' >"$MOCK_VERSION_STATE"; current=v99; fi
    [ "$supplied" = "$current" ] || { echo 'stale resourceVersion' >&2; exit 1; }
    if [ "${MOCK_TAG_REMOVE_EXIT:-0}" = 1 ] && [ "$count" = 2 ]; then exit 1; fi
    jq -c '.spec.traffic' "$manifest" >"$SPEC_STATE"
    jq -r '.spec.traffic[] | select(.percent == 100) | .revisionName' "$manifest" >"$SHIFTED"
    printf 'v%s\n' "$((count + 1))" >"$MOCK_VERSION_STATE"
    ;;
  *) echo 'unexpected gcloud call' >&2; exit 88 ;;
esac
MOCK
chmod +x "$tmp/bin/"*
export BEFORE='{"apiVersion":"serving.knative.dev/v1","kind":"Service","metadata":{"name":"sirsi-router","namespace":"demo","resourceVersion":"v1","generation":1},"spec":{"traffic":[{"revisionName":"previous","percent":100},{"revisionName":"previous","tag":"existing-previous"},{"revisionName":"legacy-tagged","tag":"existing-stage"},{"revisionName":"stale-untagged"}]},"status":{"observedGeneration":1,"traffic":[{"revisionName":"previous","percent":100},{"revisionName":"previous","tag":"existing-previous"},{"revisionName":"legacy-tagged","tag":"existing-stage"},{"revisionName":"stale-untagged"}]}}'
export FIRST='{"apiVersion":"serving.knative.dev/v1","kind":"Service","metadata":{"name":"sirsi-router","namespace":"demo","resourceVersion":"v1","generation":1},"spec":{"traffic":[{"revisionName":"previous","percent":100},{"revisionName":"previous","tag":"existing-previous"},{"revisionName":"legacy-tagged","tag":"existing-stage"},{"revisionName":"stale-untagged"},{"tag":"__tag__","revisionName":"__revision__","percent":0}]},"status":{"observedGeneration":1,"latestReadyRevisionName":"other-latest","traffic":[{"revisionName":"previous","percent":100},{"revisionName":"previous","tag":"existing-previous"},{"revisionName":"legacy-tagged","tag":"existing-stage"},{"revisionName":"stale-untagged"},{"tag":"__tag__","revisionName":"__revision__","percent":0,"url":"https://staged.example.run.app"}]}}'
export FINAL="$FIRST"
reset_fixture() { rm -f "$CALLS" "$DEPLOYED" "$PROBED" "$SHIFTED" "$SPEC_STATE" "$MOCK_VERSION_STATE" "$REPLACE_COUNT"; }
reset_fixture
if ! bash "$ROOT/scripts/router-service/stage.sh" >"$tmp/out" 2>"$tmp/err"; then
  cat "$tmp/err" >&2; cat "$tmp/out" >&2; exit 1
fi
expected=$(<"$REV_FILE")
staged_tag=$(<"$TAG_FILE")
grep -q "^NEW=$expected$" "$tmp/out"
grep -q 'run services replace ' "$CALLS"
grep -q "^TAG_REMOVED=$staged_tag$" "$tmp/out"
jq -e --arg target "$expected" --arg tag "$staged_tag" 'any(.[]; .tag=="existing-stage" and .revisionName=="legacy-tagged" and .percent==null) and any(.[]; .tag=="existing-previous" and .revisionName=="previous" and .percent==null) and any(.[]; .revisionName=="stale-untagged" and .tag==null and .percent==0) and ([.[]|select(.revisionName==$target and .tag==null and .percent==100)]|length)==1 and ([.[]|select(.tag==$tag)]|length)==0' "$SPEC_STATE" >/dev/null || { echo 'traffic update did not preserve other tags and a single untagged serving route' >&2; exit 1; }
! grep -q -- '--to-revisions other-latest=100' "$CALLS"
[ "$(grep -c '^curl ' "$CALLS")" = 3 ]
grep -q 'https://staged.example.run.app/v1/healthz' "$CALLS"
grep -q '^RACE=.*versioned compare-and-set updates; every traffic mutation checks resource version and serving revision$' "$tmp/out"

# A post-promotion tag-removal failure rolls traffic back through the same
# version-checked replace path; the fake server rejects stale resourceVersion.
reset_fixture
if MOCK_TAG_REMOVE_EXIT=1 bash "$ROOT/scripts/router-service/stage.sh" >"$tmp/out" 2>"$tmp/err"; then
  echo 'expected tag-removal failure after promotion' >&2; exit 1
fi
[ "$(<"$SHIFTED")" = previous ] || { echo 'failed tag cleanup did not restore prior revision' >&2; exit 1; }
[ "$(grep -c 'run services replace ' "$CALLS")" = 3 ] || { echo 'expected promotion, failed tag removal, and version-bound rollback replacements' >&2; exit 1; }

# A version change between tag-removal read and replace is rejected; rollback
# performs a new read and uses a fresh version rather than replaying the stale manifest.
reset_fixture
if MOCK_TAG_REMOVE_RACE=1 bash "$ROOT/scripts/router-service/stage.sh" >"$tmp/out" 2>"$tmp/err"; then
  echo 'expected tag-removal CAS refusal after interleaving update' >&2; exit 1
fi
[ "$(<"$SHIFTED")" = previous ] || { echo 'tag-removal race was not recovered to the previous serving revision' >&2; exit 1; }
grep -q 'stale resourceVersion' "$tmp/err" || { echo 'tag-removal CAS race was not reported' >&2; exit 1; }
refuse() {
  reset_fixture
  if bash "$ROOT/scripts/router-service/stage.sh" >"$tmp/out" 2>"$tmp/err"; then echo 'expected stage refusal' >&2; exit 1; fi
  grep -Eq 'refusing traffic shift|traffic shift returned failure' "$tmp/err" || { echo 'unexpected stage failure' >&2; exit 1; }
  if grep -Eq 'run services (replace|update-traffic)' "$CALLS"; then echo 'traffic shift after unsafe readback' >&2; exit 1; fi
}
FINAL=${FIRST//__revision__/changed-revision}; export FINAL; refuse
FINAL=${FIRST//staged.example.run.app/changed.example.run.app}; export FINAL; refuse
FINAL=${FIRST//previous/other-serving}; export FINAL; refuse
FINAL=$(jq -c '.spec.traffic[0].revisionName="other-serving"' <<<"$FIRST"); export FINAL; refuse
FINAL=$(jq -c '.metadata.generation=2' <<<"$FIRST"); export FINAL; refuse
FINAL=$(jq -c '.spec.traffic[0]={"latestRevision":true,"percent":100}' <<<"$FIRST"); export FINAL; refuse
FINAL='{"metadata":{"name":"sirsi-router"},"status":{"traffic":[]}}'; export FINAL; refuse
FINAL="$FIRST"; export FINAL FINAL_ERROR=1; refuse; unset FINAL_ERROR
original_first="$FIRST"
# Retarget before the first tag read: fail before probing or traffic shift.
FIRST=${original_first//__revision__/changed-revision}; export FIRST; refuse
if grep -q '^curl ' "$CALLS"; then echo 'probed a tag retargeted before first read' >&2; exit 1; fi
[ "$(<"$REV_FILE")" != "$expected" ] || { echo 'revision nonce was reused' >&2; exit 1; }
FIRST=${original_first//__revision__/previous}; export FIRST; refuse
FIRST=${original_first//https:\/\/staged.example.run.app/http:\/\/staged.example.run.app}; export FIRST; refuse
FIRST='{"metadata":{"name":"sirsi-router"},"status":{"traffic":[{"revisionName":"previous","percent":100},{"tag":"__tag__","revisionName":"__revision__","url":"https://staged.example.run.app"},{"tag":"__tag__","revisionName":"other","url":"https://other.example.run.app"}]}}'; export FIRST; refuse

# Stage-only retains the verified tagged revision at zero traffic and emits the
# identity tuple needed for a separately owned promotion decision.
FIRST="$original_first"
FINAL="$FIRST"
export FIRST FINAL
reset_fixture
if ! bash "$ROOT/scripts/router-service/stage.sh" --stage-only >"$tmp/out" 2>"$tmp/err"; then
  cat "$tmp/err" >&2; cat "$tmp/out" >&2; exit 1
fi
stage_only_revision=$(<"$REV_FILE")
stage_only_tag=$(<"$TAG_FILE")
[[ "$stage_only_tag" =~ ^s-[0-9a-f]{24}$ ]] || { echo 'stage-only tag lost its 96-bit nonce' >&2; exit 1; }
grep -q "^PREV=previous$" "$tmp/out"
grep -q "^NEW=$stage_only_revision$" "$tmp/out"
grep -q "^TAG=$stage_only_tag$" "$tmp/out"
grep -q '^TURL=https://staged.example.run.app$' "$tmp/out"
grep -q '^PHASE=zero-traffic$' "$tmp/out"
! grep -Eq 'run services (replace|update-traffic)' "$CALLS" || { echo 'stage-only changed traffic or removed its tag' >&2; exit 1; }
[ "$(grep -c '^curl ' "$CALLS")" = 3 ] || { echo 'stage-only skipped health probes' >&2; exit 1; }

# Caller-supplied traffic, tag, and revision identity overrides are rejected
# before any service read, build, or deploy in stage-only mode.
for conflicting_flag in --no-traffic=false --traffic=100 --to-latest --tag=caller-tag --revision-suffix=caller-suffix; do
  reset_fixture
  if bash "$ROOT/scripts/router-service/stage.sh" --stage-only "$conflicting_flag" >"$tmp/out" 2>"$tmp/err"; then
    echo "expected stage-only refusal for $conflicting_flag" >&2; exit 1
  fi
  grep -q 'reserved in --stage-only mode' "$tmp/err"
  [ ! -e "$CALLS" ] || { echo "performed work before rejecting $conflicting_flag" >&2; exit 1; }
done
reset_fixture
if bash "$ROOT/scripts/router-service/stage.sh" --stage-only --tag caller-tag >"$tmp/out" 2>"$tmp/err"; then
  echo 'expected stage-only refusal for split --tag argument' >&2; exit 1
fi
grep -q 'reserved in --stage-only mode' "$tmp/err"
[ ! -e "$CALLS" ] || { echo 'performed work before rejecting split --tag argument' >&2; exit 1; }

# First-service stage-only refusal occurs after listing, before build/deploy.
reset_fixture
SERVICE_ABSENT=1; export SERVICE_ABSENT
if bash "$ROOT/scripts/router-service/stage.sh" --stage-only >"$tmp/out" 2>"$tmp/err"; then
  echo 'expected first-service stage-only refusal' >&2; exit 1
fi
grep -q 'requires an existing service' "$tmp/err"
! grep -q '^go ' "$CALLS" || { echo 'built before refusing first-service stage-only' >&2; exit 1; }
! grep -q 'run deploy sirsi-router' "$CALLS" || { echo 'deployed first service in stage-only mode' >&2; exit 1; }
! grep -q '^curl ' "$CALLS" || { echo 'probed a nonexistent first-service tag' >&2; exit 1; }
unset SERVICE_ABSENT
echo 'PASS: staged tag binding, stage-only handoff, and first-service refusal'
