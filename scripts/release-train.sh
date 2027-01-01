#!/usr/bin/env bash
# release-train.sh <version> [--deploy-service] [--dry-run] [--stage NAME]
# One verb for the release: prepare the changelog PR, wait for its single CI run,
# merge, optionally deploy the router service (before clients ship a new Store
# method), tag, wait for the publish, upgrade both Macs. Existing controllers
# adopt the changed image only at their safe consumer boundary; never kill them.
# Every gate is a hard stop (nothing proceeds on a failed, missing or stale result) and
# the M1 cask CLI must report the expected identity. The M5 is best-effort.
#
# --stage runs one step and exits, for callers with a per-command time limit:
#   prepare, pr-ci, merge, main-ci, deploy (needs --deploy-service), tag, publish, cask
# Every stage re-derives the earlier ones from git, GitHub and Cloud Run, writes only
# its own step, and is safe to re-run. Exit 75 = not yet (still waiting, or a read
# failed): run the same stage again. Run all stages from the same checkout, and pass
# --deploy-service to the deploy and tag stages of a release that deploys.
# Unlike the full train, a failure after the deploy stage does not roll the service back.
set -uo pipefail
VERSION="${1:-}"; shift || true
DEPLOY=0; DRY=0; STAGE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --deploy-service) DEPLOY=1 ;;
    --dry-run) DRY=1 ;;
    --stage) STAGE="${2:-missing}"; shift ;;
  esac
  shift
done
case "$STAGE" in ""|prepare|pr-ci|merge|main-ci|deploy|tag|publish|cask) ;; *) echo "unknown stage: $STAGE"; exit 2 ;; esac
[ "$STAGE" != deploy ] || [ "$DEPLOY" = 1 ] || { echo "stage deploy needs --deploy-service"; exit 2; }
[[ "$VERSION" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || { echo "usage: $0 <x.y.z> [--deploy-service] [--dry-run] [--stage NAME]"; exit 2; }
ROOT="$(git rev-parse --show-toplevel)"; B="release/${VERSION}"
step() { echo "== $*"; }
run()  { if [ "$DRY" = 1 ]; then echo "   (dry-run) $*"; else eval "$@"; fi; }
die()  { echo "STOP: $*" >&2; ( cd "$ROOT" 2>/dev/null && printf '%s\n' "$*" | go run ./cmd/maat-advise --step release-train 2>/dev/null ) >&2 || true; exit 1; }
DEPLOYED_REV=""; PREVIOUS_REV=""; RELEASE_PUBLISHED=0; RELEASE_PUBLICATION_UNKNOWN=0; RELEASE_SUCCEEDED=0; FABRIC_DIR=""; FABRIC_RETAIN=0; FABRIC_DEBT=0
rollback_failed_release() {
  rc=$?
  trap - EXIT
  if [ -n "$FABRIC_DIR" ] && [ "$FABRIC_RETAIN" = 1 ]; then
    echo "release: retained private fabric evidence" >&2
  elif [ -n "$FABRIC_DIR" ]; then
    rm -f "$FABRIC_DIR/fabric-run.sh" "$FABRIC_DIR/fabric-endpoints.py" 2>/dev/null
    rmdir "$FABRIC_DIR" 2>/dev/null || echo "release: could not remove private fabric source directory" >&2
  fi
  if [ -n "$DEPLOYED_REV" ] && [ "$RELEASE_SUCCEEDED" -ne 1 ]; then
    if [ "$RELEASE_PUBLISHED" -eq 1 ] || [ "$RELEASE_PUBLICATION_UNKNOWN" -eq 1 ]; then
      echo "release: public tag v$VERSION exists; automatic rollback is suppressed to avoid pairing a published client with the prior service. Reconcile release state before any traffic change." >&2
    else
      echo "release: failure after deploying $DEPLOYED_REV before public tag; attempting version-checked rollback to $PREVIOUS_REV" >&2
      bash "$ROOT/scripts/router-service/rollback-serving.sh" "$DEPLOYED_REV" "$PREVIOUS_REV" sirsi-nexus-live us-central1 || \
        echo "release: rollback is not verified; inspect the live serving revision before any retry" >&2
    fi
  fi
  exit "$rc"
}
trap rollback_failed_release EXIT
stage_done() { RELEASE_SUCCEEDED=1; echo "stage $STAGE: done for v$VERSION"; exit 0; }
# Every wait below sleeps between looks. A stage takes one look: the first sleep ends it.
if [ -n "$STAGE" ]; then
  sleep() { echo "NOT YET: stage $STAGE for v$VERSION is still waiting (or a read failed); run it again"; exit 75; }
fi

step "plan"; echo "   prepare $VERSION on $B; CI; merge; deploy-service=$DEPLOY; tag v$VERSION; publish; attempt cask on M1+M5; audit adoption separately"
[ -z "$STAGE" ] || echo "   only stage $STAGE"
[ "$DRY" = 1 ] && { echo "dry-run complete"; exit 0; }

cd "$ROOT" || die "no repo"
git fetch -q origin main || die "fetch main failed"
PR_NUMBER=""; PR_STATE=OPEN; TAG_DONE=0; TAG_REFS=""
if [ -n "$STAGE" ]; then
  found="$(gh pr list --head "$B" --state all --json number,state,headRefOid,baseRefName,isCrossRepository --jq '[.[]|select((.isCrossRepository|not) and .baseRefName=="main" and .state!="CLOSED")]|if length>1 then error("ambiguous") else .[]|"\(.number) \(.state) \(.headRefOid)" end')" || die "cannot read the release PR"
  if [ -n "$found" ]; then
    [ "$STAGE" != prepare ] || stage_done
    read -r PR_NUMBER PR_STATE REVIEWED_HEAD <<< "$found"
    # The head comes from GitHub, not from this process: accept only a release-notes commit on main.
    git fetch -q origin "pull/$PR_NUMBER/head" || die "cannot fetch the release PR head"
    PREP_BASE="$(git rev-parse "$REVIEWED_HEAD^")" || die "cannot identify release base"
    [ "$(git rev-list --parents -n 1 "$REVIEWED_HEAD" | wc -w | tr -d ' ')" = 2 ] &&
      [ "$(git log -1 --format=%s "$REVIEWED_HEAD")" = "release: prepare Pantheon v$VERSION" ] &&
      git merge-base --is-ancestor "$PREP_BASE" origin/main || die "release PR head is not one release commit on main"
    changed="$(git diff --name-only --no-renames "$PREP_BASE" "$REVIEWED_HEAD")" || die "cannot read the release commit"
    ! printf '%s\n' "$changed" | grep -qvE '^(changelog\.d/.+\.md|VERSION|CHANGELOG\.md|docs/stacklab/pantheon-pt/canon/CHANGELOG\.md)$' || die "release commit changes more than release notes"
    for source in scripts/release-train.sh scripts/release-train-qualify.py scripts/release-gh-observe.py; do
      git show "$PREP_BASE:$source" | cmp - "$ROOT/$source" >/dev/null || die "release control $source differs from the release base"
    done
    REVIEWED_TREE="$(git rev-parse "$REVIEWED_HEAD^{tree}")" || die "cannot identify reviewed tree"
    QUALIFIER="$(git show "$REVIEWED_HEAD:scripts/release-train-qualify.py")" || die "cannot load reviewed release qualifier"
    GH_OBSERVER="$(git show "$REVIEWED_HEAD:scripts/release-gh-observe.py")" || die "cannot load reviewed release observer"
    TAG_REFS="$(git ls-remote origin "refs/tags/v$VERSION" "refs/tags/v$VERSION^{}")" || die "could not verify whether remote tag v$VERSION exists"
    [ -z "$TAG_REFS" ] || TAG_DONE=1
  else
    [ "$STAGE" = prepare ] || die "stage prepare is not done for v$VERSION: no release PR"
  fi
fi
if [ -z "$PR_NUMBER" ]; then
# A developer checkout can legitimately retain divergent historical local tags.
# The release decision is about this exact target name at the publishing
# authority, not whether every old local tag can be force-updated by fetch.
# Refuse a local target collision and an already-published remote target, but
# do not make unrelated stale tags block a new commercial release.
git show-ref --verify --quiet "refs/tags/v$VERSION" && die "local tag v$VERSION already exists"
tag_probe=0
git ls-remote --exit-code --refs origin "refs/tags/v$VERSION" >/dev/null 2>&1 || tag_probe=$?
case "$tag_probe" in
  0) die "remote tag v$VERSION already exists" ;;
  2) ;; # Git reports a successful query with no matching ref as status 2.
  *) die "could not verify whether remote tag v$VERSION exists" ;;
esac
git rev-parse -q --verify "origin/main" >/dev/null || die "no origin/main"
PREP_BASE="$(git rev-parse origin/main)" || die "cannot identify release base"
for source in scripts/release-train.sh scripts/release-train-qualify.py scripts/release-gh-observe.py; do
  git show "$PREP_BASE:$source" | cmp - "$ROOT/$source" >/dev/null || die "release control $source differs from the committed base"
done
# A pre-existing branch or worktree may carry another session's work. Preserve it.
if git rev-parse -q --verify "refs/heads/$B" >/dev/null; then
  die "local branch $B exists; preserve its worktree and reconcile the existing release attempt"
fi
branch_probe=0
git ls-remote --exit-code --heads origin "$B" >/dev/null 2>&1 || branch_probe=$?
case "$branch_probe" in
  0) die "remote branch $B exists; reconcile the existing release attempt" ;;
  2) ;;
  *) die "cannot determine whether remote branch $B exists" ;;
esac
existing_prs="$(gh pr list --head "$B" --state all --json number -q length)" || die "cannot check for an existing release PR"
[ "$existing_prs" = 0 ] || die "a PR already exists for $B; reconcile the existing release attempt"
WT="$(mktemp -d)/rel"; git worktree add -q -b "$B" "$WT" "$PREP_BASE" || die "worktree failed"
cd "$WT" || die "cd failed"
[ "$(git rev-parse HEAD)" = "$PREP_BASE" ] || die "release worktree does not match prepared base"
bash "$WT/scripts/changelog-assemble.sh" || die "changelog assemble failed"
python3 "$WT/scripts/release-prep-changelog.py" "$VERSION" --refresh-unpublished || die "changelog prep failed (no new entries?)"
git add -u -- changelog.d && git add VERSION CHANGELOG.md docs/stacklab/pantheon-pt/canon/CHANGELOG.md && git commit -qm "release: prepare Pantheon v$VERSION" || die "commit failed"
# The empty expected value is a create-only lease: the server must still have
# no branch at this name. It cannot overwrite or fast-forward an existing one.
git push -q --force-with-lease="refs/heads/$B:" -u origin "$B" || die "create-only branch push failed; reconcile remote state"
[ "$(git ls-remote --heads origin "$B" | cut -c1-40)" = "$(git rev-parse HEAD)" ] || die "remote head differs"
REVIEWED_HEAD="$(git rev-parse HEAD)" || die "cannot identify release PR head"
REVIEWED_TREE="$(git rev-parse "$REVIEWED_HEAD^{tree}")" || die "cannot identify reviewed tree"
QUALIFIER="$(git show "$REVIEWED_HEAD:scripts/release-train-qualify.py")" || die "cannot load reviewed release qualifier"
GH_OBSERVER="$(git show "$REVIEWED_HEAD:scripts/release-gh-observe.py")" || die "cannot load reviewed release observer"
gh pr create --base main --head "$B" --title "release: prepare Pantheon v$VERSION" --body "Release prep (changelog, VERSION, canon)." >/dev/null || die "pr create failed"
PR_NUMBER="$(gh pr view "$B" --json number -q .number)" || die "cannot identify release PR"
[ "$STAGE" != prepare ] || stage_done
sleep 15
fi
checks_passed=0
# Waits only, never writes: a failed READ means "not observed yet". 6 failed
# rounds in a row (about a minute) stop the train with that read's message.
read_fails=0
read_retry() {
  read_fails=$((read_fails + 1))
  [ "$read_fails" -lt 6 ] || die "$1"
  sleep 10
}
attempt_jobs() {
  local run="$1" attempts="$2" index payload separator=""
  printf '['
  for ((index=1; index<=attempts; index++)); do
    payload="$(gh api --paginate --slurp "repos/{owner}/{repo}/actions/runs/$run/attempts/$index/jobs?per_page=100")" || return 1
    printf '%s%s' "$separator" "$payload"
    separator=,
  done
  printf ']'
}
if [ "${PR_STATE:-}" != MERGED ]; then
[ -z "${STAGE:-}" ] || [ "$STAGE" = pr-ci ] || [ "$STAGE" = merge ] || die "stage merge is not done for v$VERSION"
for _ in $(seq 1 180); do
  workflows="$(gh api --paginate --slurp "repos/{owner}/{repo}/actions/runs?head_sha=$REVIEWED_HEAD&event=pull_request&per_page=100")" || { read_retry "cannot read exact-commit workflow runs"; continue; }
  selection_state=0
  selection="$(printf '%s\n' "$workflows" | /usr/bin/python3 -I -B -c "$QUALIFIER" select "$REVIEWED_HEAD" "$PR_NUMBER" "$PREP_BASE")" || selection_state=$?
  [ "$selection_state" != 1 ] || die "workflow run qualification failed or returned invalid data"
  if [ "$selection_state" = 2 ]; then read_fails=0; sleep 10; continue; fi
  read -r ci_run ci_attempt canon_run canon_attempt secrets_run secrets_attempt binding_run binding_attempt <<< "$selection"
  checks="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$REVIEWED_HEAD/check-runs?per_page=100")" || { read_retry "cannot read exact-commit check runs"; continue; }
  statuses="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$REVIEWED_HEAD/status?per_page=100")" || { read_retry "cannot read exact-commit statuses"; continue; }
  ci_jobs="$(attempt_jobs "$ci_run" "$ci_attempt")" || { read_retry "cannot read CI attempt jobs"; continue; }
  canon_jobs="$(attempt_jobs "$canon_run" "$canon_attempt")" || { read_retry "cannot read canon attempt jobs"; continue; }
  secrets_jobs="$(attempt_jobs "$secrets_run" "$secrets_attempt")" || { read_retry "cannot read secrets attempt jobs"; continue; }
  binding_jobs="$(attempt_jobs "$binding_run" "$binding_attempt")" || { read_retry "cannot read binding attempt jobs"; continue; }
  read_fails=0
  check_state=0
  printf '%s\n%s\n%s\n%s\n%s\n%s\n%s\n' "$checks" "$statuses" "$workflows" "$ci_jobs" "$canon_jobs" "$secrets_jobs" "$binding_jobs" | /usr/bin/python3 -I -B -c "$QUALIFIER" checks "$REVIEWED_HEAD" "$PR_NUMBER" "$PREP_BASE" || check_state=$?
  [ "$check_state" != 1 ] || die "exact-commit checks failed, were cancelled or returned invalid data"
  if [ "$check_state" = 0 ]; then checks_passed=1; break; fi
  sleep 10
done
[ "$checks_passed" = 1 ] || die "release PR checks did not complete before the wait limit"
[ "${STAGE:-}" != pr-ci ] || stage_done
[ "$(gh pr view "$B" --json headRefOid -q .headRefOid)" = "$REVIEWED_HEAD" ] || die "release PR head changed after checks"
[ "$(gh pr view "$B" --json mergeStateStatus -q .mergeStateStatus)" = CLEAN ] || die "GitHub does not report the release PR clean for merge"
gh pr merge "$B" --squash --match-head-commit "$REVIEWED_HEAD" >/dev/null || die "merge failed"
fi
[ "${STAGE:-}" != pr-ci ] || stage_done
[ "$(gh pr view "$B" --json state -q .state)" = MERGED ] || die "not merged"
MERGED_SHA="$(gh pr view "$B" --json mergeCommit -q .mergeCommit.oid)" || die "cannot read merge commit"
git fetch -q origin main || die "fetch merged main failed"
git merge-base --is-ancestor "$MERGED_SHA" origin/main || die "release merge is not on main"
MERGED_TREE="$(git rev-parse "$MERGED_SHA^{tree}")" || die "cannot identify merge tree"
/usr/bin/python3 -I -B -c "$QUALIFIER" binding "$REVIEWED_TREE" "$MERGED_TREE" "$MERGED_SHA" || die "merged source differs from reviewed release tree"
[ "${STAGE:-}" != merge ] || stage_done
# Qualify the actual immutable merge as well as the PR head. A PR's check runs
# may have executed against a synthetic merge, not the eventual pushed commit.
merge_checks_passed=0
for _ in $(seq 1 180); do
  workflows="$(gh api --paginate --slurp "repos/{owner}/{repo}/actions/runs?head_sha=$MERGED_SHA&event=push&per_page=100")" || { read_retry "cannot read merge workflow runs"; continue; }
  selection_state=0
  selection="$(printf '%s\n' "$workflows" | /usr/bin/python3 -I -B -c "$QUALIFIER" select-push "$MERGED_SHA")" || selection_state=$?
  [ "$selection_state" != 1 ] || die "merge workflow qualification failed or returned invalid data"
  if [ "$selection_state" = 2 ]; then read_fails=0; sleep 10; continue; fi
  read -r ci_run ci_attempt canon_run canon_attempt secrets_run secrets_attempt <<< "$selection"
  checks="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$MERGED_SHA/check-runs?per_page=100")" || { read_retry "cannot read merge check runs"; continue; }
  statuses="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$MERGED_SHA/status?per_page=100")" || { read_retry "cannot read merge statuses"; continue; }
  ci_jobs="$(attempt_jobs "$ci_run" "$ci_attempt")" || { read_retry "cannot read merge CI attempt jobs"; continue; }
  canon_jobs="$(attempt_jobs "$canon_run" "$canon_attempt")" || { read_retry "cannot read merge canon attempt jobs"; continue; }
  secrets_jobs="$(attempt_jobs "$secrets_run" "$secrets_attempt")" || { read_retry "cannot read merge secrets attempt jobs"; continue; }
  read_fails=0
  check_state=0
  printf '%s\n%s\n%s\n%s\n%s\n%s\n' "$checks" "$statuses" "$workflows" "$ci_jobs" "$canon_jobs" "$secrets_jobs" | /usr/bin/python3 -I -B -c "$QUALIFIER" checks-push "$MERGED_SHA" || check_state=$?
  [ "$check_state" != 1 ] || die "merge checks failed, were cancelled or returned invalid data"
  if [ "$check_state" = 0 ]; then merge_checks_passed=1; break; fi
  sleep 10
done
[ "$merge_checks_passed" = 1 ] || die "merge checks did not complete before the wait limit"
# The M1 release job reads only its own module cache and never holds private-SDK credentials; prime it before anything is deployed or tagged.
[ "${TAG_DONE:-0}" = 1 ] || [ "$(/usr/sbin/sysctl -n hw.model)" != MacBookPro18,1 ] || bash "$ROOT/scripts/release-prime-modcache.sh" "$MERGED_SHA" || die "release module cache is not primed; the M1 release job would fail after burning the version"
[ "${STAGE:-}" != main-ci ] || stage_done
# A staged deploy labels the service with the merge commit; that label on the serving revision is the proof.
if [ -n "${STAGE:-}" ] && [ "$DEPLOY" = 1 ]; then
  if [ "$STAGE" = deploy ] || [ "$TAG_DONE" = 0 ]; then
    SERVING="$(bash "$ROOT/scripts/router-service/traffic-target.sh" --region=us-central1 --project=sirsi-nexus-live)" || die "cannot read the serving revision"
    LABEL="$(gcloud run revisions describe "$SERVING" --region us-central1 --project sirsi-nexus-live --format="value(metadata.labels.release-sha)")" || die "cannot read the serving revision label"
    if [ "$LABEL" = "$MERGED_SHA" ]; then DEPLOY=0
    else [ "$STAGE" = deploy ] && [ "$TAG_DONE" = 0 ] || die "stage deploy is not done for v$VERSION"
    fi
  else DEPLOY=0
  fi
fi
if [ "$DEPLOY" = 1 ]; then
  # Built locally and staged by stage.sh (no-traffic revision, health check, then 100%): Cloud Build cannot
  # compile cmd/sirsi, which imports a private module. stage.sh reports the revision that served before.
  D="$(mktemp -d)/deploy"; git worktree add -q --detach "$D" "$MERGED_SHA" || die "deploy worktree"
  RP="--region us-central1 --project sirsi-nexus-live"
  SOUT="$(mktemp)"
  if ! (cd "$D" && VERSION="$VERSION" REQUIRE_PREVIOUS=1 bash scripts/router-service/stage.sh ${STAGE:+--update-labels release-sha=$MERGED_SHA}) | tee "$SOUT"; then
    # stage.sh prints PREV/NEW before attempting any traffic update, so a failed
    # rollback can be retried safely by this EXIT trap using fresh ownership readback.
    DEPLOYED_REV="$(sed -n 's/^NEW=//p' "$SOUT")"
    PREVIOUS_REV="$(sed -n 's/^PREV=//p' "$SOUT")"
    die "staged deploy failed; inspect the stage receipt and rollback readback"
  fi
  # ADR-062 §4 audit receipt: a deploy without one is unrecorded.
  REV="$(sed -n "s/^NEW=//p" "$SOUT")"; PREV="$(sed -n "s/^PREV=//p" "$SOUT")"; [ -n "$REV" ] && [ -n "$PREV" ] || die "missing new or previous revision; first-deploy rollback is not qualified"
  DEPLOYED_REV="$REV"; PREVIOUS_REV="$PREV"
  IMG="$(gcloud run revisions describe "$REV" $RP --format="value(spec.containers[0].image)")"; [ -n "$IMG" ] || die "no image for $REV"
  PIMG=""; [ -n "$PREV" ] && PIMG="$(gcloud run revisions describe "$PREV" $RP --format="value(spec.containers[0].image)")"
  RCPT="$(mktemp)"; printf 'Router service deploy receipt for v%s.\n\nrevision: %s\nimage: %s\ngit sha: %s\nrollback target revision: %s\nrollback target image: %s\n\nRollback: gcloud run services update-traffic sirsi-router --to-revisions %s=100 %s\n' "$VERSION" "$REV" "$IMG" "$MERGED_SHA" "${PREV:-none}" "${PIMG:-none}" "${PREV:-none}" "$RP" > "$RCPT"
  # The release train is operated by the registered software-admin publisher.
  # A lane-scoped router session may not impersonate Ra; name the actual sender
  # so the service can bind this receipt to the authenticated publisher session.
  sirsi router send --from sirsi-software-admin --to claude-home --type decision --title "Router service deploy receipt: $REV (v$VERSION)" --instructions @"$RCPT" >/dev/null || die "deploy receipt not recorded"
fi
[ "$STAGE" != deploy ] || stage_done
if [ "$TAG_DONE" = 0 ]; then
[ -z "$STAGE" ] || [ "$STAGE" = tag ] || die "stage tag is not done for v$VERSION"
git tag -a "v$VERSION" "$MERGED_SHA" -m "v$VERSION" || die "tag creation failed"
# Start in an uncertain state before the network write. An interrupt or shell
# failure after the server accepts the tag but before its response cannot trigger
# service rollback. Confirmed success advances to PUBLISHED below.
RELEASE_PUBLICATION_UNKNOWN=1
if ! git push -q origin "v$VERSION"; then
  # A failed client response does not prove the remote rejected the tag. Reconcile
  # the exact tag object before the EXIT trap decides whether service rollback is safe.
  # Even a successful read of absence is only a snapshot after an ambiguous write;
  # retain the unknown marker so no automatic rollback can race delayed publication.
  local_tag="$(git rev-parse "refs/tags/v$VERSION")" || die "cannot identify local release tag"
  tag_state=0
  bash "$ROOT/scripts/reconcile-release-tag.sh" origin "refs/tags/v$VERSION" "$local_tag" || tag_state=$?
  case "$tag_state" in
    0) RELEASE_PUBLISHED=1; die "tag push returned failure but exact release tag exists remotely; automatic service rollback suppressed" ;;
    3) die "tag push failed and tag is absent in current readback; publication remains uncertain and automatic service rollback is suppressed" ;;
    *) RELEASE_PUBLICATION_UNKNOWN=1; die "tag push failed and remote publication state is conflicting or unknown; automatic service rollback suppressed" ;;
  esac
fi
else
  [ "$(printf '%s\n' "$TAG_REFS" | awk -v r="refs/tags/v$VERSION^{}" '$2==r{print $1}')" = "$MERGED_SHA" ] || die "tag v$VERSION exists but is not the release merge"
fi
RELEASE_PUBLISHED=1
RELEASE_PUBLICATION_UNKNOWN=0
[ "$STAGE" != tag ] || stage_done
# The signal handler uses the marker and, for cask work, a pre-opened
# nonblocking private control FIFO. It never signals a numeric PID.
OBS_CANCEL=""; OBS_CANCELLED=0; OBS_SIGNAL_COUNT=0; OBS_MARKER_FAILED=0; OBS_MARKER_ATTEMPTED=0
FABRIC_CONTROL_READY=0; FABRIC_CONTROL_SENT=0; FABRIC_CONTROL_FAILED=0
write_cancel_marker() {
  [ -z "$OBS_CANCEL" ] && return 0
  [ "$OBS_MARKER_ATTEMPTED" = 0 ] || return 0
  OBS_MARKER_ATTEMPTED=1
  { : > "$OBS_CANCEL"; } 2>/dev/null || { OBS_MARKER_FAILED=1; return 1; }
}
send_fabric_cancel() {
  [ "$FABRIC_CONTROL_READY" = 1 ] && [ "$FABRIC_CONTROL_SENT" = 0 ] || return 0
  FABRIC_CONTROL_SENT=1
  { printf x >&9; } 2>/dev/null || { FABRIC_CONTROL_FAILED=1; return 1; }
}
cancel_release_observation() {
  OBS_CANCELLED=1; OBS_SIGNAL_COUNT=$((OBS_SIGNAL_COUNT + 1))
  send_fabric_cancel || true
  write_cancel_marker || true
}
trap cancel_release_observation INT TERM
gh_timed() {
  local obs_dir obs_pid obs_rc=0 signal_count
  [ "$OBS_CANCELLED" = 0 ] || return 130
  obs_dir="$(mktemp -d)" || return 126
  OBS_CANCEL="$obs_dir/cancel"
  if [ "$OBS_CANCELLED" != 0 ]; then write_cancel_marker || true; fi
  python3 -B -c "$GH_OBSERVER" --cancel-file "$OBS_CANCEL" "$@" > "$obs_dir/output" &
  obs_pid=$!
  while :; do
    signal_count="$OBS_SIGNAL_COUNT"; obs_rc=0
    wait "$obs_pid" || obs_rc=$?
    [ "$signal_count" != "$OBS_SIGNAL_COUNT" ] || break
  done
  [ "$OBS_CANCELLED" = 0 ] || obs_rc=130
  [ "$OBS_MARKER_FAILED" = 0 ] || obs_rc=126
  if [ "$obs_rc" = 0 ] && [ "$OBS_CANCELLED" = 0 ]; then
    OBS_RESPONSE="$(cat "$obs_dir/output")" || obs_rc=126
  fi
  OBS_CANCEL=""
  rm -f "$obs_dir/output" "$obs_dir/cancel"
  rmdir "$obs_dir" || obs_rc=126
  [ "$OBS_CANCELLED" = 0 ] || obs_rc=130
  [ "$OBS_MARKER_FAILED" = 0 ] || obs_rc=126
  return "$obs_rc"
}
RID=""
observe_release_run() {
  local selection result=0
  OBS_RESPONSE=""
  gh_timed 30 api --hostname github.com --paginate --slurp "repos/SirsiMaster/sirsi-pantheon/actions/workflows/release.yml/runs?branch=v$VERSION&per_page=100" || {
    result=$?
    echo "release observation failed, timed out, was interrupted, or cleanup is unverified" >&2
    # 125 is the observer's "gh failed and was cleaned up": the only retryable read.
    [ "$result" != 125 ] || return 4
    return 1
  }
  selection="$(printf '%s\n' "$OBS_RESPONSE" | /usr/bin/python3 -I -B -c "$QUALIFIER" select-release-run "$MERGED_SHA" "v$VERSION")" || result=$?
  [ "$result" = 0 ] || return "$result"
  observation="$selection"
}
for _ in $(seq 1 12); do
  observation=""; observation_state=0
  observe_release_run || observation_state=$?
  if [ "$observation_state" = 4 ]; then read_retry "cannot read the release run from GitHub; reconcile the existing tag and run before retrying"; continue; fi
  read_fails=0
  [ "$observation_state" != 1 ] || die "release run identity is conflicting or invalid; reconcile the existing tag and workflow before retrying"
  if [ "$observation_state" = 0 ]; then read -r RID run_status run_conclusion <<< "$observation"; break; fi
  sleep 10
done
[ -n "$RID" ] || die "tag v$VERSION was pushed but its release run was not observed; reconcile the existing tag and workflow before retrying"
release_complete=0
# Up to 4 hours: the self-hosted jobs run in turn and may each wait for a measurement window.
for _ in $(seq 1 1440); do
  observation=""; observation_state=0
  observe_release_run || observation_state=$?
  if [ "$observation_state" = 4 ]; then read_retry "cannot read the release run from GitHub; reconcile the existing tag and run before retrying"; continue; fi
  read_fails=0
  [ "$observation_state" != 1 ] || die "release run $RID identity changed or conflicts; reconcile the existing tag and run before retrying"
  [ "$observation_state" != 2 ] || die "release run $RID is no longer uniquely observed; reconcile the existing tag and run before retrying"
  if [ "$observation_state" = 3 ]; then sleep 10; continue; fi
  read -r observed_id run_status run_conclusion <<< "$observation"
  [ "$observed_id" = "$RID" ] || die "release run $RID changed to $observed_id; reconcile the existing tag and run before retrying"
  case "$run_status $run_conclusion" in
    "completed success") release_complete=1; break ;;
    completed*) die "release run $RID: $run_status $run_conclusion; reconcile the existing tag and run before retrying" ;;
  esac
  sleep 10
done
[ "$release_complete" = 1 ] || die "release run $RID did not complete within the wait limit; reconcile the existing tag and run before retrying"
[ "$OBS_CANCELLED" = 0 ] || die "release observation interrupted; reconcile the existing tag and run before retrying"
[ "${STAGE:-}" != publish ] || stage_done
# BEGIN RELEASE CASK OBSERVATION (also used by inert shell fixtures)
# Materialize the reviewed adjacent pair into a private evidence directory.
# Retain it after any attempt; recheck both files before each invocation.
mkdir -p -m 700 "$HOME/.sirsi/evidence" 2>/dev/null || die "cannot create private evidence directory"
FABRIC_DIR="$(umask 077; mktemp -d "$HOME/.sirsi/evidence/release-fabric.XXXXXXXX" 2>/dev/null)" || die "cannot create private fabric source directory"
for source in fabric-run.sh fabric-endpoints.py; do
  { git show "$REVIEWED_HEAD:scripts/maat/$source" > "$FABRIC_DIR/$source"; } 2>/dev/null || die "cannot load reviewed fabric source"
done

FABRIC_PAYLOAD=$(cat <<'FABRIC_PAYLOAD_END'
set -eu
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
[ "$(/usr/bin/uname -s)" = Darwin ] && [ "$(/usr/bin/uname -m)" = arm64 ] &&
  [ "$(/usr/sbin/sysctl -n hw.model)" = "$1" ] || { echo 'unexpected native model; cask action not started' >&2; exit 1; }
export HOMEBREW_NO_AUTO_UPDATE=1
/opt/homebrew/bin/brew upgrade --cask sirsimaster/tools/sirsi-pantheon >&2 || exit 1
exec /opt/homebrew/bin/sirsi version --json
FABRIC_PAYLOAD_END
)

# The caller-side ceiling covers admission/transport and payload execution.
# SIGTERM requests the native supervisor's cleanup; no force-kill or retry.
FABRIC_BOUND=$(cat <<'FABRIC_BOUND_END'
import ctypes, json, os, selectors, signal, stat, subprocess, sys, time

def exited(pid):
    if all(hasattr(os, name) for name in ('waitid', 'P_PID', 'WEXITED', 'WNOHANG', 'WNOWAIT')):
        return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
    if sys.platform != 'darwin':
        raise OSError('non-reaping child observation unavailable')
    libc = ctypes.CDLL(None, use_errno=True)
    libc.waitid.argtypes = [ctypes.c_int, ctypes.c_uint, ctypes.c_void_p, ctypes.c_int]
    libc.waitid.restype = ctypes.c_int
    info = ctypes.create_string_buffer(256)
    if libc.waitid(1, pid, info, 0x01 | 0x04 | 0x20) != 0:
        raise OSError(ctypes.get_errno(), 'waitid failed')
    observed = ctypes.c_int.from_buffer(info, 12).value
    if observed not in (0, pid):
        raise OSError('waitid returned unexpected child')
    return observed == pid

def cancelled(path):
    try:
        os.lstat(path)
        return True
    except FileNotFoundError:
        return False

def control_cancelled(fd):
    try:
        chunk = os.read(fd, 4096)
    except BlockingIOError:
        return False
    if not chunk:
        raise OSError('control channel closed')
    return True

def observe(marker, evidence, control_fd, timeout, command):
    if (not marker or not evidence or not command or not 0 < timeout <= 86400 or
            control_fd < 3 or not stat.S_ISFIFO(os.fstat(control_fd).st_mode) or
            signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL or
            (not hasattr(os, 'waitid') and sys.platform != 'darwin')):
        return 126, b''
    pending, previous = [], {}
    for sig in (signal.SIGINT, signal.SIGTERM):
        previous[sig] = signal.getsignal(sig)
        signal.signal(sig, lambda number, _frame: pending.append(number))
    process = None
    evidence_fd = None
    evidence_size = 0
    stderr_truncated = False
    evidence_broken = False
    stdout_invalid = False
    direct_child_reaped = False
    cleanup_pipes_open = False
    stop_reason = 'not_started'
    output = bytearray()
    outcome = 126

    def save_stderr(chunk, strict):
        nonlocal evidence_size, stderr_truncated, evidence_broken
        remaining = 262144 - evidence_size
        if len(chunk) > remaining:
            stderr_truncated = True
        if not evidence_broken:
            view = memoryview(chunk[:remaining])
            try:
                while view:
                    written = os.write(evidence_fd, view)
                    if written <= 0:
                        raise OSError('evidence write failed')
                    evidence_size += written
                    view = view[written:]
                os.fsync(evidence_fd)
            except OSError:
                evidence_broken = True
                if strict:
                    raise
        if stderr_truncated and strict:
            raise ValueError('fabric stderr exceeded limit')

    try:
        os.set_blocking(control_fd, False)
        if pending or cancelled(marker) or control_cancelled(control_fd):
            return 130, b''
        env = {key: value for key, value in os.environ.items()
               if key not in ('BASH_ENV', 'ENV', 'SHELLOPTS', 'BASHOPTS')
               and not key.startswith(('PYTHON', 'DYLD_', 'BASH_FUNC_'))}
        env['PYTHONNOUSERSITE'] = '1'
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, 'O_NOFOLLOW', 0)
        evidence_fd = os.open(evidence, flags, 0o600)
        os.fchmod(evidence_fd, 0o600)
        os.fsync(evidence_fd)
        process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, env=env)
        stop_reason = 'running'
        deadline = time.monotonic() + timeout
        failure = None
        eof = set()
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(process.stdout, selectors.EVENT_READ, 'stdout')
                selector.register(process.stderr, selectors.EVENT_READ, 'stderr')
                selector.register(control_fd, selectors.EVENT_READ, 'control')
                while True:
                    if pending or cancelled(marker) or control_cancelled(control_fd):
                        raise InterruptedError('cancelled')
                    if len(eof) == 2 and exited(process.pid):
                        break
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise TimeoutError('timed out')
                    for key, _ in selector.select(min(0.2, remaining)):
                        if key.data == 'control':
                            if control_cancelled(control_fd):
                                raise InterruptedError('cancelled')
                            continue
                        chunk = os.read(key.fd, 65536)
                        if not chunk:
                            selector.unregister(key.fileobj)
                            eof.add(key.data)
                        elif key.data == 'stdout':
                            output.extend(chunk)
                            if len(output) > 262144 or b'\0' in output:
                                stdout_invalid = True
                                raise ValueError('invalid or oversized fabric stdout')
                        else:
                            save_stderr(chunk, True)
            output.decode('utf-8')
        except (OSError, ValueError, UnicodeError, TimeoutError, InterruptedError) as error:
            failure = error
            stop_reason = ('cancelled' if isinstance(error, InterruptedError) else
                           'timeout' if isinstance(error, TimeoutError) else
                           'evidence_failure' if evidence_broken else
                           'stderr_truncated' if stderr_truncated else
                           'invalid_output' if stdout_invalid or isinstance(error, UnicodeError) else 'observation_failure')
            # waitid leaves the child unreaped: its PID cannot be reused while
            # we signal it. Only SIGTERM is sent to the owned direct child.
            try:
                if not exited(process.pid):
                    os.kill(process.pid, signal.SIGTERM)
            except OSError:
                print('fabric cleanup signal unverified', file=sys.stderr)
            # Continue draining both pipes while the supervisor handles SIGTERM.
            # Discard excess, but preserve any remaining stderr prefix; no
            # cleanup output can fill a pipe and block the supervisor forever.
            try:
                cleanup_deadline = time.monotonic() + 60
                ended_at = None
                cleanup_pipes_open = True
                with selectors.DefaultSelector() as drain:
                    if 'stdout' not in eof:
                        drain.register(process.stdout, selectors.EVENT_READ, 'stdout')
                    if 'stderr' not in eof:
                        drain.register(process.stderr, selectors.EVENT_READ, 'stderr')
                    while time.monotonic() < cleanup_deadline:
                        now = time.monotonic()
                        if exited(process.pid) and ended_at is None:
                            ended_at = now
                        if ended_at is not None and (not drain.get_map() or now - ended_at >= 0.5):
                            break
                        if not drain.get_map():
                            time.sleep(0.05)
                            continue
                        for key, _ in drain.select(min(0.1, max(0, cleanup_deadline - now))):
                            chunk = os.read(key.fd, 65536)
                            if not chunk:
                                drain.unregister(key.fileobj)
                            elif key.data == 'stderr':
                                save_stderr(chunk, False)
                    cleanup_pipes_open = bool(drain.get_map())
                process.wait(timeout=max(0.01, cleanup_deadline - time.monotonic()))
                direct_child_reaped = True
            except (OSError, ValueError, subprocess.TimeoutExpired):
                print('fabric cleanup unconfirmed', file=sys.stderr)
            print('fabric observation stopped; outcome unknown', file=sys.stderr)
        else:
            # Reap only outside the block which can signal the child.
            status = process.wait(timeout=5)
            direct_child_reaped = True
            if status == 0:
                outcome = 0
                stop_reason = 'completed_before_final_cancellation_check'
            else:
                stop_reason = 'nonzero'
                print('fabric returned failure; outcome unknown', file=sys.stderr)
        if failure is not None:
            outcome = 130 if isinstance(failure, InterruptedError) or pending else 126
    except (OSError, ValueError, subprocess.TimeoutExpired):
        print('fabric observation failed; outcome unknown', file=sys.stderr)
        stop_reason = 'observation_failure'
        outcome = 126
    finally:
        if process is not None and process.stdout is not None:
            process.stdout.close()
        if process is not None and process.stderr is not None:
            process.stderr.close()
        if evidence_fd is not None:
            try:
                os.fsync(evidence_fd)
            except OSError:
                outcome = 126
                evidence_broken = True
                print('fabric evidence sync failed; outcome unknown', file=sys.stderr)
            finally:
                os.close(evidence_fd)
            # A create-only private sidecar describes capture limits and the
            # direct child only. The sidecar and directory are not fsynced;
            # file fsync alone does not prove crash durability. A missing or
            # partial sidecar means unknown.
            try:
                flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, 'O_NOFOLLOW', 0)
                fd = os.open(evidence + '.outcome.json', flags, 0o600)
                try:
                    os.fchmod(fd, 0o600)
                    record = json.dumps({'reason': stop_reason, 'stderr_bytes': evidence_size,
                                         'stderr_truncated': stderr_truncated,
                                         'evidence_write_failed': evidence_broken,
                                         'stdout_invalid': stdout_invalid,
                                         'cleanup_pipes_open': cleanup_pipes_open,
                                         'direct_child_reaped': direct_child_reaped}, sort_keys=True).encode() + b'\n'
                    view = memoryview(record)
                    while view:
                        written = os.write(fd, view)
                        if written <= 0:
                            raise OSError('metadata write failed')
                        view = view[written:]
                finally:
                    os.close(fd)
            except OSError:
                outcome = 126
                print('fabric evidence metadata failed; outcome unknown', file=sys.stderr)
        old = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
        try:
            for sig, handler in previous.items():
                signal.signal(sig, handler)
        finally:
            signal.pthread_sigmask(signal.SIG_SETMASK, old)
    try:
        if pending or cancelled(marker) or control_cancelled(control_fd):
            return 130, b''
    except OSError:
        return 126, b''
    return (outcome, bytes(output)) if outcome == 0 else (outcome, b'')

try:
    if len(sys.argv) < 9 or sys.argv[1] != '--cancel-file' or sys.argv[3] != '--stderr-file' or sys.argv[5] != '--control-fd':
        raise ValueError('expected --cancel-file PATH --stderr-file PATH --control-fd FD TIMEOUT COMMAND [ARG...]')
    code, data = observe(sys.argv[2], sys.argv[4], int(sys.argv[6]), float(sys.argv[7]), sys.argv[8:])
    if code == 0:
        sys.stdout.buffer.write(data)
    sys.exit(code)
except (OSError, ValueError, OverflowError):
    print('fabric observation failed; outcome unknown', file=sys.stderr)
    sys.exit(126)
FABRIC_BOUND_END
)

run_fabric_cask() {
  local target="$1" expected_model="$2" out rc=0 source obs_dir obs_pid signal_count name
  FABRIC_RESULT="not invoked: reviewed fabric source binding failed"
  for source in fabric-run.sh fabric-endpoints.py; do
    git show "$REVIEWED_HEAD:scripts/maat/$source" 2>/dev/null | cmp - "$FABRIC_DIR/$source" >/dev/null 2>&1 || {
      echo "$target: reviewed fabric source binding failed before invocation" >&2
      return 1
    }
  done
  FABRIC_RESULT="invocation outcome unknown; reconcile before retry"
  [ "$OBS_CANCELLED" = 0 ] || return 1
  obs_dir="$(umask 077; mktemp -d 2>/dev/null)" || return 1
  OBS_CANCEL="$obs_dir/cancel"
  if [ "$OBS_CANCELLED" != 0 ]; then write_cancel_marker || true; fi
  # FD 9 is reserved only if it was not inherited from the caller. Open the
  # private FIFO read/write, then make its shared description nonblocking before
  # the signal handler may write its single byte.
  if { : <&9; } 2>/dev/null || ! /usr/bin/mkfifo -m 600 "$obs_dir/control" 2>/dev/null; then
    FABRIC_RESULT="not invoked: cancellation channel unavailable"
    OBS_CANCEL=""
    rm -f "$obs_dir/control" "$obs_dir/cancel" 2>/dev/null
    rmdir "$obs_dir" 2>/dev/null || true
    echo "$target: cancellation channel unavailable; no invocation started" >&2
    return 1
  fi
  if ! { exec 9<> "$obs_dir/control"; } 2>/dev/null; then
    FABRIC_RESULT="not invoked: cancellation channel unavailable"
    OBS_CANCEL=""
    rm -f "$obs_dir/control" "$obs_dir/cancel" 2>/dev/null
    rmdir "$obs_dir" 2>/dev/null || true
    echo "$target: cancellation channel unavailable; no invocation started" >&2
    return 1
  fi
  if ! (
    for name in $(compgen -A variable); do
      case "$name" in BASH_ENV|ENV|PYTHON*|DYLD_*) unset "$name" ;; esac
    done
    exec /usr/bin/python3 -I -B -c 'import os,stat; assert stat.S_ISFIFO(os.fstat(9).st_mode); os.set_blocking(9,False)'
  ) 2>/dev/null; then
    FABRIC_RESULT="not invoked: cancellation channel unavailable"
    exec 9>&-
    OBS_CANCEL=""
    rm -f "$obs_dir/control" "$obs_dir/cancel" 2>/dev/null
    rmdir "$obs_dir" 2>/dev/null || true
    echo "$target: cancellation channel unavailable; no invocation started" >&2
    return 1
  fi
  FABRIC_CONTROL_SENT=0; FABRIC_CONTROL_READY=1
  if [ "$OBS_CANCELLED" != 0 ]; then
    FABRIC_RESULT="not invoked: cancellation requested"
    send_fabric_cancel || true
    FABRIC_CONTROL_READY=0
    exec 9>&-
    OBS_CANCEL=""
    rm -f "$obs_dir/control" "$obs_dir/cancel" 2>/dev/null
    rmdir "$obs_dir" 2>/dev/null || true
    return 1
  fi
  FABRIC_RETAIN=1
  (
    exec 3>&2
    exec 2>/dev/null
    exec > "$obs_dir/output"
    exec 2>&3 3>&-
    for name in $(compgen -A variable); do
      case "$name" in BASH_ENV|ENV|PYTHON*|DYLD_*) unset "$name" ;; esac
    done
    exec /usr/bin/python3 -I -B -c "$FABRIC_BOUND" --cancel-file "$OBS_CANCEL" --stderr-file "$FABRIC_DIR/$target.stderr" --control-fd 9 1200 \
      /bin/bash "$FABRIC_DIR/fabric-run.sh" "$target" \
      --work "release-cask-$VERSION-$target" --cpu-cores 1 --timeout 900 -- \
      /usr/bin/env -u BASH_ENV -u ENV /bin/bash --noprofile --norc -c "$FABRIC_PAYLOAD" -- "$expected_model"
  ) &
  obs_pid=$!
  while :; do
    signal_count="$OBS_SIGNAL_COUNT"; rc=0
    wait "$obs_pid" || rc=$?
    [ "$signal_count" != "$OBS_SIGNAL_COUNT" ] || break
  done
  [ "$OBS_CANCELLED" = 0 ] || rc=130
  [ "$OBS_MARKER_FAILED" = 0 ] || rc=126
  [ "$FABRIC_CONTROL_FAILED" = 0 ] || rc=126
  out=""
  if [ "$rc" = 0 ] && [ "$OBS_CANCELLED" = 0 ]; then
    out="$(cat "$obs_dir/output" 2>/dev/null)" || rc=126
  fi
  FABRIC_CONTROL_READY=0
  exec 9>&-
  OBS_CANCEL=""
  rm -f "$obs_dir/output" "$obs_dir/cancel" "$obs_dir/control" 2>/dev/null
  rmdir "$obs_dir" 2>/dev/null || rc=126
  [ "$OBS_CANCELLED" = 0 ] || rc=130
  [ "$OBS_MARKER_FAILED" = 0 ] || rc=126
  [ "$FABRIC_CONTROL_FAILED" = 0 ] || rc=126
  if [ "$rc" != 0 ]; then
    FABRIC_DEBT=1; FABRIC_RETAIN=1
    echo "$target: one fabric invocation returned $rc; cask outcome unknown; reconcile before retry" >&2
    return 1
  fi
  if ! printf '%s\n' "$out" | /usr/bin/python3 -I -B -c "$QUALIFIER" verify-version-json "v$VERSION" "$MERGED_SHA"; then
    FABRIC_DEBT=1; FABRIC_RETAIN=1
    FABRIC_RESULT="invocation returned but version JSON did not match exactly; reconcile before retry"
    echo "$target: invocation returned but version JSON did not match exactly; reconcile before retry" >&2
    return 1
  fi
  FABRIC_RETAIN=1
  FABRIC_RESULT="cask CLI self-reported the exact requested version and source commit"
  echo "$target: cask CLI self-reported the exact requested version and source commit"
}

M1_OK=1
run_fabric_cask m1 MacBookPro18,1 || M1_OK=0
M1_STATUS="$FABRIC_RESULT"
[ "$OBS_CANCELLED" = 0 ] || die "cask observation interrupted; reconcile the target outcome before retry"
run_fabric_cask m5 Mac17,6 || true
M5_STATUS="$FABRIC_RESULT"
trap 'exit 130' INT TERM
[ "$OBS_CANCELLED" = 0 ] || die "cask observation interrupted; reconcile the target outcome before retry"
echo "Cask identity observations — M1: $M1_STATUS. M5: $M5_STATUS."
echo "Artifact provenance, consumer continuity and loaded-controller adoption require independent verification on each host."
[ "$M1_OK" = 1 ] || die "M1 cask outcome or identity is unverified; reconcile before another attempt"
echo "Release workflow completed for v$VERSION."
RELEASE_SUCCEEDED=1
# END RELEASE CASK OBSERVATION
