#!/bin/sh
# GitHub self-hosted runner job hooks: keep CI jobs out of quiet benchmark windows.
#
#   started   (ACTIONS_RUNNER_HOOK_JOB_STARTED)   wait while a quiet/loaded Ma'at reservation covers
#             this Mac, then take a `build` reservation for the job.
#   completed (ACTIONS_RUNNER_HOOK_JOB_COMPLETED) release exactly the reservation this job took.
#
# Never fails the job: every path exits 0 (an unanswered or broken Ma'at lets the job run).
# Every Ma'at call is cut off after MAAT_HOOK_CALL_SEC (10) seconds.
#
# Wait bound. GitHub does not put the job's timeout-minutes in the hook's environment (only GITHUB_*
# and RUNNER_* identity), so it is unknowable here. We assume the smallest timeout this repo sets
# (20 min, MAAT_HOOK_ASSUMED_TIMEOUT_MIN) and wait at most half of it, never more than 30 min:
# default 10 min. Raise MAAT_HOOK_ASSUMED_TIMEOUT_MIN in a runner's .env (60 or more => 30 min wait).
# Waiting only happens while a reservation names a holder; host memory pressure alone never waits.
#
# The reservation has an end time and a lease of MAAT_HOOK_RESERVE_MIN (90; longer than any
# hooked job); a crashed runner frees the Mac when it lapses. Nobody heartbeats it; the lease is the end.
#
# Usage: runner-quiet-window.sh started|completed
# GitHub's hook variables take ONE file path, no arguments. Point them at the two wrapper files
# next to this script, runner-quiet-window-started.sh / -completed.sh (they find this script by
# their own name, so a plain copy of the folder works). The state file is keyed by runner and job,
# not by script name, so started and completed may run from different file names.
# Env knobs: MAAT_HOOK_MACHINE (m1|m5|studio; default from hostname), MAAT_HOOK_SIRSI (binary),
#   MAAT_HOOK_STATE_DIR, MAAT_HOOK_POLL_SEC (30), MAAT_HOOK_WAIT_SEC (override the bound, <=1800).
#
# File mode (MAAT_HOOK_DEFER_FILE=path). Asking Ma'at needs a router login, and CI users such as the
# Studio's sirsi-ci run public-repo PR code, so they must hold NO credential. Set this and the hook
# never runs sirsi: it reads the small JSON that maat-defer-publish.sh (run by a credentialed user)
# writes. A missing, unreadable, unparsable or stale file means "don't wait"; stale is an mtime older
# than MAAT_HOOK_DEFER_MAX_AGE_SEC (120). No `build` reservation is taken or released in this mode.

# One place: "$GITHUB_REPOSITORY|$GITHUB_WORKFLOW" patterns the hook never touches.
# Pantheon release jobs and FinalWishes deploys take their own custody; do not delay them.
exempt() {
  case "${GITHUB_REPOSITORY:-}|${GITHUB_WORKFLOW:-}" in
    "SirsiMaster/sirsi-pantheon|Release "*" Build & Publish" | \
    "SirsiMaster/FinalWishes|FinalWishes CI/CD Pipeline" | \
    "SirsiMaster/FinalWishes|FinalWishes Exact-SHA Production (Self-Hosted)" | \
    "SirsiMaster/FinalWishes|iOS - TestFlight Upload (Self-Hosted M5)" | \
    "SirsiMaster/FinalWishes|Deploy to Firebase Hosting on PR (FinalWishes)") return 0 ;;
  esac
  return 1
}

say() { echo "maat-hook: $*"; }
num() { case $1 in '' | *[!0-9]*) echo "$2" ;; *) echo "$1" ;; esac; }
min() { if [ "$1" -le "$2" ]; then echo "$1"; else echo "$2"; fi; }
# field NAME: first "NAME": "value" in the last Ma'at reply
field() { grep -o "\"$1\": *\"[^\"]*\"" "$out" | head -1 | sed 's/^[^:]*: *"//; s/"$//'; }

# call ARGS...: sirsi maat ARGS, reply in $out, cut off after $call_sec; returns its status
call() {
  if command -v perl >/dev/null 2>&1; then
    perl -e 'alarm shift; exec @ARGV or exit 127' "$call_sec" "$sirsi" maat "$@" >"$out" 2>/dev/null
  else
    "$sirsi" maat "$@" >"$out" 2>/dev/null
  fi
}

# should_defer: reply in $out; returns 97 when the job must wait
should_defer() {
  if [ -z "$defer_file" ]; then
    call should-defer "$machine" --json
    return
  fi
  [ -f "$defer_file" ] || return 0
  mtime=$(stat -c %Y "$defer_file" 2>/dev/null || stat -f %m "$defer_file" 2>/dev/null) || return 0
  [ $(($(date +%s) - $(num "$mtime" 0))) -le "$max_age" ] || return 0
  cat "$defer_file" >"$out" 2>/dev/null || return 0
  case $(cat "$out") in '{'*'}') ;; *) return 0 ;; esac
  grep -q '"defer": *true' "$out" || return 0
  return 97
}

rfc3339() { date -u -r "$1" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

started() {
  exempt && return 0
  deadline=$(($(date +%s) + wait_sec))
  announced=0
  while :; do
    should_defer
    [ $? = 97 ] || break # 0 = clear; a timeout or error = fail open
    holder=$(field holder)
    [ -n "$holder" ] || break # no reservation behind it (host memory pressure): do not wait
    if [ "$(date +%s)" -ge "$deadline" ]; then
      say "waited $((wait_sec / 60)) min for $holder on $machine, starting the job anyway"
      break
    fi
    if [ $announced = 0 ]; then
      say "waiting up to $((wait_sec / 60)) min: $machine is under a $(field regime) reservation held by $holder until $(field est_end)"
      announced=1
    fi
    sleep "$(min "$poll_sec" $((deadline - $(date +%s))))"
  done
  if [ -n "$defer_file" ]; then
    say "file mode: no router credential here, so no build reservation is taken"
    return 0
  fi
  end=$(($(date +%s) + reserve_min * 60))
  call reserve "$machine" --holder "github-runner-$machine" --regime build --json \
    --work "ci $GITHUB_REPOSITORY $GITHUB_WORKFLOW/$GITHUB_JOB run $GITHUB_RUN_ID" \
    --est-end "$(rfc3339 "$end")" --lease-ttl $((reserve_min * 60)) || return 0
  grep -q '"granted": *true' "$out" || return 0
  id=$(field id)
  [ -n "$id" ] || return 0
  (umask 077 && mkdir -p "$state" && chmod 700 "$state" && printf '%s\n' "$id" >"$statefile") 2>/dev/null
}

completed() {
  [ -z "$defer_file" ] || return 0 # file mode took nothing
  [ -f "$statefile" ] || return 0 # started never ran, was exempt, or took nothing
  id=$(head -1 "$statefile")
  rm -f "$statefile"
  case $id in '' | *[!A-Za-z0-9._@-]*) return 0 ;; esac
  call release "$id" --json || say "could not release reservation $id (it lapses on its own)"
}

main() {
  trap 'exit 0' INT TERM
  case ${1:-} in started | completed) ;; *) say "usage: runner-quiet-window.sh started|completed"; return 0 ;; esac
  defer_file=${MAAT_HOOK_DEFER_FILE:-}
  max_age=$(num "${MAAT_HOOK_DEFER_MAX_AGE_SEC:-}" 120)
  sirsi=${MAAT_HOOK_SIRSI:-$(command -v sirsi 2>/dev/null)}
  [ -n "$sirsi" ] || sirsi=${HOME:-/nonexistent}/.local/bin/sirsi
  [ -n "$defer_file" ] || [ -x "$sirsi" ] || return 0
  machine=${MAAT_HOOK_MACHINE:-}
  if [ -z "$machine" ]; then # same host -> resource map as scripts/maat/admitted-run.py
    case $(hostname -s 2>/dev/null | tr 'A-Z' 'a-z') in
      m1) machine=m1 ;; m5 | mac) machine=m5 ;; m5-studio) machine=studio ;;
    esac
  fi
  [ -n "$machine" ] || return 0
  call_sec=$(num "${MAAT_HOOK_CALL_SEC:-}" 10)
  poll_sec=$(num "${MAAT_HOOK_POLL_SEC:-}" 30)
  reserve_min=$(num "${MAAT_HOOK_RESERVE_MIN:-}" 90)
  wait_sec=$(min "$(num "${MAAT_HOOK_ASSUMED_TIMEOUT_MIN:-}" 20)" 60)
  wait_sec=$(min $((wait_sec * 30)) 1800) # half the assumed timeout, in seconds, at most 30 min
  [ -z "${MAAT_HOOK_WAIT_SEC:-}" ] || wait_sec=$(min "$(num "$MAAT_HOOK_WAIT_SEC" "$wait_sec")" 1800)
  state=${MAAT_HOOK_STATE_DIR:-${HOME:-/tmp}/.sirsi/ci-hook}
  key=$(printf '%s_%s_%s_%s' "${RUNNER_NAME:-r}" "${GITHUB_RUN_ID:-0}" "${GITHUB_RUN_ATTEMPT:-0}" "${GITHUB_JOB:-j}" | tr -c 'A-Za-z0-9._-' _)
  statefile=$state/$key
  out=$(mktemp "${TMPDIR:-/tmp}/maat-hook.XXXXXX") || return 0
  trap 'rm -f "$out"' EXIT
  "$1"
}

mode=${1:-}
if [ -z "$mode" ]; then # no argument: take the mode from this file's name (a copy or symlink named ...-started.sh)
  case $0 in *-started.sh) mode=started ;; *-completed.sh) mode=completed ;; esac
fi
main "$mode"
exit 0
