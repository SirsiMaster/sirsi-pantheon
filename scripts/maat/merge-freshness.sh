#!/bin/bash
# merge-freshness.sh <owner/repo> <pr> -- WARN (never block) when a PR's green checks were not run
# on the PR combined with today's base branch.
#
# CI uses actions/checkout on `pull_request`, which tests refs/pull/N/merge: the PR merged with
# the base as it was when the workflow run was CREATED. A re-run reuses that merge commit and
# changes run_started_at but not created_at, so created_at is the time that matters. The question
# is only: did the base gain commits after the oldest of the latest per-workflow runs?
#
# Exit 0 for "fresh" and for "WARNING" (warn only). Exit 2 for usage errors or "cannot tell: ...".
# Known limit: the commits API filters on committer date, so a commit made locally earlier and
# pushed to the base later can carry an older date and be missed. GitHub-made squash merges get
# their commit date at merge time.
set -u
cant() { echo "cannot tell: $*"; exit 2; }
[[ ${1:-} == */* && ${2:-} =~ ^[0-9]+$ ]] || { echo "usage: $0 <owner/repo> <pr>" >&2; exit 2; }
r=$1 pr=$2

info=$(gh api "repos/$r/pulls/$pr" --jq '[.state,.head.sha,.base.ref]|join(" ")') || cant "cannot read PR $pr"
read -r state sha base <<<"$info"
[ -n "${base:-}" ] || cant "unexpected PR answer"
[ "$state" = open ] || cant "PR is $state (its own merge commit would count as newer)"

runs=$(gh api --paginate "repos/$r/actions/runs?head_sha=$sha&event=pull_request&per_page=100" \
  --jq '.workflow_runs[] | select(.status=="completed") | "\(.workflow_id) \(.created_at)"') || cant "cannot read workflow runs"
[ -n "$runs" ] || cant "no completed pull_request runs for ${sha:0:7} yet"
# latest run of each workflow, then the oldest of those (ISO timestamps sort as text)
t=$(printf '%s\n' "$runs" | awk '$2>m[$1]{m[$1]=$2} END{for(w in m)if(o==""||m[w]<o)o=m[w]; print o}')

new=$(gh api --paginate "repos/$r/commits?sha=$base&since=$t&per_page=100" \
  --jq '.[] | "\(.sha[0:7]) \(.commit.message | split("\n")[0])"') || cant "cannot read $base commits"
n=$(printf '%s\n' "$new" | grep -c . || true)
if [ "$n" -eq 0 ]; then
  echo "fresh: checks ran on this PR combined with the current $base"
else
  list=$(printf '%s\n' "$new" | head -5 | awk '{printf "%s%s", (NR>1?"; ":""), $0}')
  echo "WARNING: $base gained $n commit(s) since these checks started (oldest run $t): $list. Consider \`gh pr update-branch\` before merging."
fi
