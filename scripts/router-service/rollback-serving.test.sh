#!/usr/bin/env bash
set -euo pipefail
ROOT="$(git rev-parse --show-toplevel)"
FX="$(mktemp -d)"
trap 'rm -rf "$FX"' EXIT
mkdir -p "$FX/bin"
cat >"$FX/bin/gcloud" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1 $2 $3" = "run services list" ]; then
  if [ "$(<"$MOCK_TRAFFIC_STATE")" = absent ]; then
    printf '[]\n'
  else
    printf '[{"metadata":{"name":"sirsi-router"}}]\n'
  fi
  exit 0
fi
if [ "$1 $2 $3 $4" = "run services describe sirsi-router" ]; then
  rev="$(<"$MOCK_TRAFFIC_STATE")"
  version="$(<"$MOCK_VERSION_STATE")"
  jq -cn --arg rev "$rev" --arg version "$version" '{apiVersion:"serving.knative.dev/v1",kind:"Service",metadata:{name:"sirsi-router",namespace:"demo",resourceVersion:$version,generation:1},spec:{traffic:[{revisionName:$rev,percent:100},{revisionName:"stale-untagged"}]},status:{observedGeneration:1,traffic:[{revisionName:$rev,percent:100},{revisionName:"stale-untagged"}]}}'
  if [ "${MOCK_RACE_AFTER_DESCRIBE:-0}" = 1 ]; then
    printf 'other-rev\n' >"$MOCK_TRAFFIC_STATE"
    printf 'v2\n' >"$MOCK_VERSION_STATE"
  fi
  exit 0
fi
if [ "$1 $2 $3" = "run services replace" ]; then
  manifest="$4"
  supplied="$(jq -r '.metadata.resourceVersion' "$manifest")"
  current="$(<"$MOCK_VERSION_STATE")"
  [ "$supplied" = "$current" ] || { echo 'resourceVersion conflict' >&2; exit 1; }
  target="$(jq -r '.spec.traffic[] | select(.percent == 100) | .revisionName' "$manifest")"
  printf '%s\n' "$target" >"$MOCK_TRAFFIC_STATE"
  printf 'v3\n' >"$MOCK_VERSION_STATE"
  exit 0
fi
if [ "$1 $2 $3" = "run deploy sirsi-router" ]; then
  touch "$MOCK_DEPLOY_CALLED"
  exit 0
fi
echo "unexpected gcloud command: $*" >&2
exit 2
MOCK
chmod +x "$FX/bin/gcloud"
export MOCK_TRAFFIC_STATE="$FX/traffic"
export MOCK_VERSION_STATE="$FX/version"
export MOCK_DEPLOY_CALLED="$FX/deploy-called"
export PATH="$FX/bin:$PATH"
run_case() { printf '%s\n' "$1" >"$MOCK_TRAFFIC_STATE"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

run_case new-rev; printf 'v1\n' >"$MOCK_VERSION_STATE"
bash "$ROOT/scripts/router-service/rollback-serving.sh" new-rev old-rev demo us-central1 | grep -q 'verified old-rev'
[ "$(<"$MOCK_TRAFFIC_STATE")" = old-rev ] || fail 'new revision was not rolled back'

run_case old-rev; printf 'v1\n' >"$MOCK_VERSION_STATE"
bash "$ROOT/scripts/router-service/rollback-serving.sh" new-rev old-rev demo us-central1 | grep -q 'already serves'
[ "$(<"$MOCK_TRAFFIC_STATE")" = old-rev ] || fail 'already-restored route changed'

run_case other-rev; printf 'v1\n' >"$MOCK_VERSION_STATE"
if bash "$ROOT/scripts/router-service/rollback-serving.sh" new-rev old-rev demo us-central1 >/dev/null 2>&1; then
  fail 'rollback overwrote another publisher revision'
fi
[ "$(<"$MOCK_TRAFFIC_STATE")" = other-rev ] || fail 'other publisher revision changed'

# A competing publisher that changes the service after our read invalidates
# resourceVersion; the compare-and-set must not overwrite its serving target.
run_case new-rev; printf 'v1\n' >"$MOCK_VERSION_STATE"
if MOCK_RACE_AFTER_DESCRIBE=1 bash "$ROOT/scripts/router-service/rollback-serving.sh" new-rev old-rev demo us-central1 >/dev/null 2>&1; then
  fail 'rollback accepted a stale service resourceVersion'
fi
[ "$(<"$MOCK_TRAFFIC_STATE")" = other-rev ] || fail 'CAS rollback overwrote interleaving publisher'

# The release train requires an existing rollback target before it can deploy.
run_case absent; printf 'v1\n' >"$MOCK_VERSION_STATE"
if VERSION=1.2.3 REQUIRE_PREVIOUS=1 bash "$ROOT/scripts/router-service/stage.sh" >/dev/null 2>"$FX/stage.err"; then
  fail 'release stage unexpectedly allowed a first deployment without rollback target'
fi
grep -q 'existing serving revision is required' "$FX/stage.err" || fail 'first-deploy refusal did not explain the rollback prerequisite'
[ ! -e "$MOCK_DEPLOY_CALLED" ] || fail 'first-deploy refusal occurred after invoking deploy'

echo 'rollback-serving.test.sh: PASS'
