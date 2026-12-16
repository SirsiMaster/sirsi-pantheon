#!/usr/bin/env bash
# release-train.sh <version> [--deploy-service] [--dry-run]
# One verb for the release: prepare the changelog PR, wait for its single CI run,
# merge, optionally deploy the router service (before clients ship a new Store
# method), tag, wait for the publish, upgrade both Macs. Existing controllers
# adopt the changed image only at their safe consumer boundary; never kill them.
# Every gate is a hard stop (nothing proceeds on a failed, missing or stale result) and
# the M1 must end on the released version. The M5 is best-effort: hostname, then LAN
# address, never a gate, and the final line says what happened to it.
set -uo pipefail
VERSION="${1:-}"; shift || true
DEPLOY=0; DRY=0
for a in "$@"; do case "$a" in --deploy-service) DEPLOY=1;; --dry-run) DRY=1;; esac; done
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "usage: $0 <x.y.z> [--deploy-service] [--dry-run]"; exit 2; }
ROOT="$(git rev-parse --show-toplevel)"; B="release/${VERSION}"
M5_HOST="${M5_HOST:-thekryptodragon@m5}"
step() { echo "== $*"; }
run()  { if [ "$DRY" = 1 ]; then echo "   (dry-run) $*"; else eval "$@"; fi; }
die()  { echo "STOP: $*" >&2; ( cd "$ROOT" 2>/dev/null && printf '%s\n' "$*" | go run ./cmd/maat-advise --step release-train 2>/dev/null ) >&2 || true; exit 1; }
DEPLOYED_REV=""; PREVIOUS_REV=""; RELEASE_PUBLISHED=0; RELEASE_PUBLICATION_UNKNOWN=0; RELEASE_SUCCEEDED=0
rollback_failed_release() {
  rc=$?
  trap - EXIT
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

step "plan"; echo "   prepare $VERSION on $B; CI; merge; deploy-service=$DEPLOY; tag v$VERSION; publish; upgrade M1+$M5_HOST; preserve consumers; audit image adoption separately"
[ "$DRY" = 1 ] && { echo "dry-run complete"; exit 0; }

cd "$ROOT" || die "no repo"
git fetch -q origin main || die "fetch main failed"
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
sleep 15
checks_passed=0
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
for _ in $(seq 1 180); do
  workflows="$(gh api --paginate --slurp "repos/{owner}/{repo}/actions/runs?head_sha=$REVIEWED_HEAD&event=pull_request&per_page=100")" || die "cannot read exact-commit workflow runs"
  selection_state=0
  selection="$(printf '%s\n' "$workflows" | python3 -c "$QUALIFIER" select "$REVIEWED_HEAD" "$PR_NUMBER" "$PREP_BASE")" || selection_state=$?
  [ "$selection_state" != 1 ] || die "workflow run qualification failed or returned invalid data"
  if [ "$selection_state" = 2 ]; then sleep 10; continue; fi
  read -r ci_run ci_attempt canon_run canon_attempt secrets_run secrets_attempt binding_run binding_attempt <<< "$selection"
  checks="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$REVIEWED_HEAD/check-runs?per_page=100")" || die "cannot read exact-commit check runs"
  statuses="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$REVIEWED_HEAD/status?per_page=100")" || die "cannot read exact-commit statuses"
  ci_jobs="$(attempt_jobs "$ci_run" "$ci_attempt")" || die "cannot read CI attempt jobs"
  canon_jobs="$(attempt_jobs "$canon_run" "$canon_attempt")" || die "cannot read canon attempt jobs"
  secrets_jobs="$(attempt_jobs "$secrets_run" "$secrets_attempt")" || die "cannot read secrets attempt jobs"
  binding_jobs="$(attempt_jobs "$binding_run" "$binding_attempt")" || die "cannot read binding attempt jobs"
  check_state=0
  printf '%s\n%s\n%s\n%s\n%s\n%s\n%s\n' "$checks" "$statuses" "$workflows" "$ci_jobs" "$canon_jobs" "$secrets_jobs" "$binding_jobs" | python3 -c "$QUALIFIER" checks "$REVIEWED_HEAD" "$PR_NUMBER" "$PREP_BASE" || check_state=$?
  [ "$check_state" != 1 ] || die "exact-commit checks failed, were cancelled or returned invalid data"
  if [ "$check_state" = 0 ]; then checks_passed=1; break; fi
  sleep 10
done
[ "$checks_passed" = 1 ] || die "release PR checks did not complete before the wait limit"
[ "$(gh pr view "$B" --json headRefOid -q .headRefOid)" = "$REVIEWED_HEAD" ] || die "release PR head changed after checks"
[ "$(gh pr view "$B" --json mergeStateStatus -q .mergeStateStatus)" = CLEAN ] || die "GitHub does not report the release PR clean for merge"
gh pr merge "$B" --squash --match-head-commit "$REVIEWED_HEAD" >/dev/null || die "merge failed"
[ "$(gh pr view "$B" --json state -q .state)" = MERGED ] || die "not merged"
MERGED_SHA="$(gh pr view "$B" --json mergeCommit -q .mergeCommit.oid)" || die "cannot read merge commit"
git fetch -q origin main || die "fetch merged main failed"
git merge-base --is-ancestor "$MERGED_SHA" origin/main || die "release merge is not on main"
MERGED_TREE="$(git rev-parse "$MERGED_SHA^{tree}")" || die "cannot identify merge tree"
python3 -c "$QUALIFIER" binding "$REVIEWED_TREE" "$MERGED_TREE" "$MERGED_SHA" || die "merged source differs from reviewed release tree"
# Qualify the actual immutable merge as well as the PR head. A PR's check runs
# may have executed against a synthetic merge, not the eventual pushed commit.
merge_checks_passed=0
for _ in $(seq 1 180); do
  workflows="$(gh api --paginate --slurp "repos/{owner}/{repo}/actions/runs?head_sha=$MERGED_SHA&event=push&per_page=100")" || die "cannot read merge workflow runs"
  selection_state=0
  selection="$(printf '%s\n' "$workflows" | python3 -c "$QUALIFIER" select-push "$MERGED_SHA")" || selection_state=$?
  [ "$selection_state" != 1 ] || die "merge workflow qualification failed or returned invalid data"
  if [ "$selection_state" = 2 ]; then sleep 10; continue; fi
  read -r ci_run ci_attempt canon_run canon_attempt secrets_run secrets_attempt <<< "$selection"
  checks="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$MERGED_SHA/check-runs?per_page=100")" || die "cannot read merge check runs"
  statuses="$(gh api --paginate --slurp "repos/{owner}/{repo}/commits/$MERGED_SHA/status?per_page=100")" || die "cannot read merge statuses"
  ci_jobs="$(attempt_jobs "$ci_run" "$ci_attempt")" || die "cannot read merge CI attempt jobs"
  canon_jobs="$(attempt_jobs "$canon_run" "$canon_attempt")" || die "cannot read merge canon attempt jobs"
  secrets_jobs="$(attempt_jobs "$secrets_run" "$secrets_attempt")" || die "cannot read merge secrets attempt jobs"
  check_state=0
  printf '%s\n%s\n%s\n%s\n%s\n%s\n' "$checks" "$statuses" "$workflows" "$ci_jobs" "$canon_jobs" "$secrets_jobs" | python3 -c "$QUALIFIER" checks-push "$MERGED_SHA" || check_state=$?
  [ "$check_state" != 1 ] || die "merge checks failed, were cancelled or returned invalid data"
  if [ "$check_state" = 0 ]; then merge_checks_passed=1; break; fi
  sleep 10
done
[ "$merge_checks_passed" = 1 ] || die "merge checks did not complete before the wait limit"
if [ "$DEPLOY" = 1 ]; then
  # Built locally and staged by stage.sh (no-traffic revision, health check, then 100%): Cloud Build cannot
  # compile cmd/sirsi, which imports a private module. stage.sh reports the revision that served before.
  D="$(mktemp -d)/deploy"; git worktree add -q --detach "$D" "$MERGED_SHA" || die "deploy worktree"
  RP="--region us-central1 --project sirsi-nexus-live"
  SOUT="$(mktemp)"
  if ! (cd "$D" && VERSION="$VERSION" REQUIRE_PREVIOUS=1 bash scripts/router-service/stage.sh) | tee "$SOUT"; then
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
RELEASE_PUBLISHED=1
RELEASE_PUBLICATION_UNKNOWN=0
# The signal handler only writes a private cancellation marker; it never signals
# a possibly recycled PID. The observer owns its child's process group.
OBS_CANCEL=""; OBS_CANCELLED=0; OBS_SIGNAL_COUNT=0
cancel_release_observation() { OBS_CANCELLED=1; OBS_SIGNAL_COUNT=$((OBS_SIGNAL_COUNT + 1)); [ -z "$OBS_CANCEL" ] || : > "$OBS_CANCEL"; }
trap cancel_release_observation INT TERM
gh_timed() {
  local obs_dir obs_pid obs_rc=0 signal_count
  [ "$OBS_CANCELLED" = 0 ] || return 130
  obs_dir="$(mktemp -d)" || return 126
  OBS_CANCEL="$obs_dir/cancel"
  if [ "$OBS_CANCELLED" != 0 ]; then : > "$OBS_CANCEL"; fi
  python3 -B -c "$GH_OBSERVER" --cancel-file "$OBS_CANCEL" "$@" > "$obs_dir/output" &
  obs_pid=$!
  while :; do
    signal_count="$OBS_SIGNAL_COUNT"; obs_rc=0
    wait "$obs_pid" || obs_rc=$?
    [ "$signal_count" != "$OBS_SIGNAL_COUNT" ] || break
  done
  [ "$OBS_CANCELLED" = 0 ] || obs_rc=130
  if [ "$obs_rc" = 0 ] && [ "$OBS_CANCELLED" = 0 ]; then
    OBS_RESPONSE="$(cat "$obs_dir/output")" || obs_rc=126
  fi
  OBS_CANCEL=""
  rm -f "$obs_dir/output" "$obs_dir/cancel"
  rmdir "$obs_dir" || obs_rc=126
  [ "$OBS_CANCELLED" = 0 ] || obs_rc=130
  return "$obs_rc"
}
RID=""
observe_release_run() {
  local selection result=0
  OBS_RESPONSE=""
  gh_timed 30 api --hostname github.com --paginate --slurp "repos/SirsiMaster/sirsi-pantheon/actions/workflows/release.yml/runs?branch=v$VERSION&per_page=100" || {
    echo "release observation failed, timed out, was interrupted, or cleanup is unverified" >&2
    return 1
  }
  selection="$(printf '%s\n' "$OBS_RESPONSE" | python3 -c "$QUALIFIER" select-release-run "$MERGED_SHA" "v$VERSION")" || result=$?
  [ "$result" = 0 ] || return "$result"
  observation="$selection"
}
for _ in $(seq 1 12); do
  observation=""; observation_state=0
  observe_release_run || observation_state=$?
  [ "$observation_state" != 1 ] || die "release run identity is conflicting or invalid; reconcile the existing tag and workflow before retrying"
  if [ "$observation_state" = 0 ]; then read -r RID run_status run_conclusion <<< "$observation"; break; fi
  sleep 10
done
[ -n "$RID" ] || die "tag v$VERSION was pushed but its release run was not observed; reconcile the existing tag and workflow before retrying"
release_complete=0
for _ in $(seq 1 120); do
  observation=""; observation_state=0
  observe_release_run || observation_state=$?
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
trap 'exit 130' INT TERM
[ "$OBS_CANCELLED" = 0 ] || die "release observation interrupted; reconcile the existing tag and run before retrying"
export PATH=/opt/homebrew/bin:$PATH
brew update -q >/dev/null 2>&1; brew upgrade --cask sirsimaster/tools/sirsi-pantheon >/dev/null 2>&1
sirsi version | grep -q "v$VERSION" || die "M1 not on v$VERSION"
# M5 is best-effort, never a gate (owner rule): it may be asleep or off the network. Try the
# hostname, then an explicit M5_FALLBACK if set; report what happened instead of claiming it, and exit 0.
M5_STATUS="unreachable"
for h in "$M5_HOST" "${M5_FALLBACK:-}"; do  # no hardcoded LAN address (it went stale); set M5_FALLBACK=user@host (e.g. the Tailscale address) to add one
  [ -n "$h" ] || continue
  out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$h" "export PATH=/opt/homebrew/bin:\$HOME/.local/bin:\$PATH; brew update -q >/dev/null 2>&1; brew upgrade --cask sirsimaster/tools/sirsi-pantheon >/dev/null 2>&1; sirsi version | head -1" 2>/dev/null)" && {
    if printf '%s' "$out" | grep -q "v$VERSION"; then M5_STATUS="installed v$VERSION via $h; loaded-image adoption remains unverified"; else M5_STATUS="reached via $h but NOT on v$VERSION (brew has not caught up)"; fi
    break; }
done
echo "RELEASED v$VERSION, installed on the M1. M5: $M5_STATUS"
echo "Existing consumers were not signaled. Loaded-controller adoption and per-lane queue work require independent readback on every enrolled host; installation alone is not rollout completion."
case "$M5_STATUS" in unreachable) echo "WARN: M5 not reached. Install through its managed lifecycle when reachable; preserve active consumers and verify actual loaded-image adoption at a safe boundary." >&2;; esac
RELEASE_SUCCEEDED=1
