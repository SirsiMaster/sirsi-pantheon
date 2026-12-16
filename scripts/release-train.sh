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
# A previous run that stopped before its push leaves a local release branch (and a temp worktree)
# behind, and `git worktree add -b` then fails on it. Clear that leftover only when it is provably
# abandoned: never pushed, no PR in any state, and nothing on it beyond its own single prep commit.
# Anything else is real history: STOP and say exactly what to look at.
if git rev-parse -q --verify "refs/heads/$B" >/dev/null; then
  [ -z "$(git ls-remote --heads origin "$B")" ] || die "branch $B exists on origin: inspect it, this run will not touch it"
  [ -z "$(gh pr list --head "$B" --state all --json number -q '.[].number')" ] || die "a PR exists for $B: inspect it, this run will not touch it"
  [ "$(git rev-list --count "origin/main..$B")" -le 1 ] && git log --format=%s "origin/main..$B" | grep -qvx "release: prepare Pantheon v$VERSION" && die "local $B carries commits beyond its prep commit: inspect it"
  echo "   clearing the abandoned local $B left by a run that stopped before its push"
  for w in $(git worktree list --porcelain | awk -v b="refs/heads/$B" '/^worktree /{p=$2} $0=="branch "b{print p}'); do git worktree remove --force "$w" || die "could not remove stale worktree $w"; done
  git branch -D "$B" >/dev/null || die "could not delete stale branch $B"
fi
WT="$(mktemp -d)/rel"; git worktree add -q -b "$B" "$WT" origin/main || die "worktree failed"
cd "$WT" || die "cd failed"
bash "$WT/scripts/changelog-assemble.sh" || die "changelog assemble failed"
python3 "$WT/scripts/release-prep-changelog.py" "$VERSION" --refresh-unpublished || die "changelog prep failed (no new entries?)"
git add -u -- changelog.d && git add VERSION CHANGELOG.md docs/stacklab/pantheon-pt/canon/CHANGELOG.md && git commit -qm "release: prepare Pantheon v$VERSION" || die "commit failed"
git push -q -u origin "$B" || die "push failed"
[ "$(git ls-remote --heads origin "$B" | cut -c1-40)" = "$(git rev-parse HEAD)" ] || die "remote head differs"
gh pr create --base main --head "$B" --title "release: prepare Pantheon v$VERSION" --body "Release prep (changelog, VERSION, canon)." >/dev/null || die "pr create failed"
sleep 15
for _ in $(seq 1 180); do s="$(gh pr checks "$B" 2>&1)"; echo "$s" | grep -qE "no checks|pending|in_progress|queued" && { sleep 10; continue; }; break; done
echo "$s" | grep -qE "fail" && die "CI failed"
gh pr merge "$B" --squash >/dev/null; [ "$(gh pr view "$B" --json state -q .state)" = MERGED ] || die "not merged"
if [ "$DEPLOY" = 1 ]; then
  # Built locally and staged by stage.sh (no-traffic revision, health check, then 100%): Cloud Build cannot
  # compile cmd/sirsi, which imports a private module. stage.sh reports the revision that served before.
  git fetch -q origin; D="$(mktemp -d)/deploy"; git worktree add -q --detach "$D" origin/main || die "deploy worktree"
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
  RCPT="$(mktemp)"; printf 'Router service deploy receipt for v%s.\n\nrevision: %s\nimage: %s\ngit sha: %s\nrollback target revision: %s\nrollback target image: %s\n\nRollback: gcloud run services update-traffic sirsi-router --to-revisions %s=100 %s\n' "$VERSION" "$REV" "$IMG" "$(git rev-parse origin/main)" "${PREV:-none}" "${PIMG:-none}" "${PREV:-none}" "$RP" > "$RCPT"
  # The release train is operated by the registered software-admin publisher.
  # A lane-scoped router session may not impersonate Ra; name the actual sender
  # so the service can bind this receipt to the authenticated publisher session.
  sirsi router send --from sirsi-software-admin --to claude-home --type decision --title "Router service deploy receipt: $REV (v$VERSION)" --instructions @"$RCPT" >/dev/null || die "deploy receipt not recorded"
fi
git fetch -q origin main; SHA="$(git rev-parse origin/main)"
git tag -a "v$VERSION" "$SHA" -m "v$VERSION" || die "tag creation failed"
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
sleep 20; RID="$(gh run list --workflow 'Release — Build & Publish' --branch "v$VERSION" --limit 1 --json databaseId -q '.[0].databaseId')"
[ -n "$RID" ] || die "no release run found"
while :; do s="$(gh run view "$RID" --json status,conclusion -q '.status+" "+.conclusion')"; case "$s" in "completed success") break;; completed*) die "release run: $s";; esac; sleep 10; done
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
