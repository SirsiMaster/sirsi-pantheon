#!/bin/sh
# Test runner-quiet-window.sh against a FAKE `sirsi` on PATH and a temp HOME: no real Ma'at reservation
# is taken or released. Run: sh scripts/ci/runner-quiet-window.test.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
S=$here/runner-quiet-window.sh
T=$(mktemp -d)
trap 'find "$T" -delete' EXIT
mkdir -p "$T/bin" "$T/home" "$T/empty"
export HOME=$T/home PATH="$T/bin:/usr/bin:/bin" TMPDIR=$T
export MAAT_HOOK_MACHINE=m1 MAAT_HOOK_STATE_DIR=$T/state MAAT_HOOK_POLL_SEC=1 MAAT_HOOK_CALL_SEC=1
unset MAAT_HOOK_DEFER_FILE MAAT_HOOK_DEFER_MAX_AGE_SEC MAAT_HOOK_SIRSI MAAT_HOOK_WAIT_SEC MAAT_HOOK_ASSUMED_TIMEOUT_MIN MAAT_HOOK_RESERVE_MIN
export GITHUB_REPOSITORY=SirsiMaster/sirsi-pantheon GITHUB_WORKFLOW='CI — Sirsi Pantheon' GITHUB_JOB=test-go
export GITHUB_RUN_ID=111 GITHUB_RUN_ATTEMPT=1 RUNNER_NAME=r1
n=0
fail() { echo "FAIL: $*"; exit 1; }
pass() { echo "PASS: $*"; }

# Fake sirsi. Every call is logged to $T/calls. Behaviour per call comes from FAKE_* env:
#   FAKE_DEFER_N   should-defer answers 97 (a quiet holder) this many times, then 0
#   FAKE_NOHOLDER  the 97 answer carries no reservation (host memory pressure)
#   FAKE_DEFER_RC  should-defer exits with this status instead (error); FAKE_HANG: sleep past the cutoff
#   FAKE_RESERVE_RC reserve exits with this status; FAKE_ID the reservation id it grants
cat >"$T/bin/sirsi" <<'EOF'
#!/bin/sh
echo "$*" >>"$T/calls"
[ "$1" = maat ] || exit 2
shift
[ -z "${FAKE_HANG:-}" ] || exec sleep 30
case $1 in
  should-defer)
    c=$(cat "$T/count" 2>/dev/null || echo 0); echo $((c + 1)) >"$T/count"
    [ -z "${FAKE_DEFER_RC:-}" ] || exit "$FAKE_DEFER_RC"
    if [ "$c" -lt "${FAKE_DEFER_N:-0}" ]; then
      if [ -n "${FAKE_NOHOLDER:-}" ]; then echo '{"current": null, "defer": true}'
      else echo '{"current": {"id": "other-1", "thread": "thr-secret", "work": "private", "holder": "claude-inference", "regime": "quiet", "est_end": "2026-12-20T05:00:00Z"}, "defer": true}'; fi
      exit 97
    fi
    echo '{"current": null, "defer": false}' ;;
  reserve)
    [ -z "${FAKE_RESERVE_RC:-}" ] || exit "$FAKE_RESERVE_RC"
    printf '{\n  "granted": true,\n  "reservation": {\n    "id": "%s",\n    "holder": "x"\n  },\n  "conflict": {"id": "not-this-one"}\n}\n' "${FAKE_ID:-res-A}" ;;
  release) echo '{}' ;;
esac
EOF
chmod +x "$T/bin/sirsi"
export T

# run MODE: runs the hook with the current env; sets rc, output in $T/out; clears fake state first
run() { # MODE [VAR=value ...]: the extra variables apply to this one run only
  mode=$1; shift
  [ "$mode" != started ] || echo 0 >"$T/count"
  if [ "$mode" = started-wrapper ] || [ "$mode" = completed-wrapper ]; then # no argument, as GitHub calls it
    [ "$mode" != started-wrapper ] || echo 0 >"$T/count"
    env "$@" sh "$here/runner-quiet-window-${mode%-wrapper}.sh" >"$T/out" 2>&1; rc=$?
  else
    env "$@" sh "${SCRIPT:-$S}" "$mode" >"$T/out" 2>&1; rc=$?
  fi
  [ $rc = 0 ] || fail "hook exited $rc (must always be 0): $(cat "$T/out")"
}
calls() { grep -c "$1" "$T/calls" || :; }
reset() { SCRIPT=; find "$T/state" -type f -delete 2>/dev/null; : >"$T/calls"; unset FAKE_DEFER_N FAKE_NOHOLDER FAKE_DEFER_RC FAKE_HANG FAKE_RESERVE_RC FAKE_ID; }

# --- clear Mac: take a build reservation with an end time and lease, then release that exact id ---
reset
run started
grep -q '^maat reserve m1 .*--regime build' "$T/calls" || fail "no build reservation taken: $(cat "$T/calls")"
grep -q -- '--est-end 20[0-9-]*T[0-9:]*Z' "$T/calls" || fail "reservation has no end time"
grep -q -- '--lease-ttl 5400' "$T/calls" || fail "reservation lease is not 90 min"
[ ! -s "$T/out" ] || fail "a clear Mac printed something: $(cat "$T/out")"
run completed
grep -q '^maat release res-A --json' "$T/calls" || fail "release did not use the exact id res-A"
[ "$(calls '^maat release')" = 1 ] || fail "more than one release"
[ -z "$(ls "$T/state")" ] || fail "state file left behind"
pass "clear Mac: build reservation with end time, released by exact id"

# --- a quiet holder: one plain line naming it, then proceed once clear ---
case_wait() { # SCRIPT under test; returns 1 if it does not wait for the holder
  reset
  SCRIPT=$1
  run started FAKE_DEFER_N=2 || return 1
  [ "$(grep -c '^maat should-defer' "$T/calls")" = 3 ] || return 1
  [ "$(wc -l <"$T/out" | tr -d ' ')" = 1 ] || return 1
  grep -q 'waiting up to 10 min.*m1.*quiet.*claude-inference' "$T/out" || return 1
  [ "$(calls '^maat reserve')" = 1 ] || return 1
}
case_wait "$S" || fail "wait: should-defer not polled until clear / not one line naming the holder: $(cat "$T/out")"
pass "waits while a quiet reservation holds the Mac, names the holder in one line"

# --- the wait bound: 10 min by default, 30 min at most, never past the cutoff ---
reset
run started FAKE_DEFER_N=1 MAAT_HOOK_ASSUMED_TIMEOUT_MIN=200
grep -q 'waiting up to 30 min' "$T/out" || fail "30 min cap not applied"
reset
run started FAKE_DEFER_N=1 MAAT_HOOK_ASSUMED_TIMEOUT_MIN=8
grep -q 'waiting up to 4 min' "$T/out" || fail "half of an 8 min timeout not used"
reset
run started FAKE_DEFER_N=99 MAAT_HOOK_WAIT_SEC=2
grep -q 'starting the job anyway' "$T/out" || fail "did not give up at the bound: $(cat "$T/out")"
[ "$(calls '^maat reserve')" = 1 ] || fail "job did not get its reservation after the bound"
pass "wait is capped (default 10 min, 30 min max, half the assumed timeout) and the job then runs"

# --- host memory pressure alone is not a reservation: no waiting ---
reset
run started FAKE_DEFER_N=99 FAKE_NOHOLDER=1
[ "$(grep -c '^maat should-defer' "$T/calls")" = 1 ] || fail "waited on pressure"
[ ! -s "$T/out" ] || fail "printed a wait line for pressure"
pass "no holder, no wait"

# --- fail open: Ma'at errors or hangs past 10 s (1 s here) ---
reset
run started FAKE_DEFER_RC=1
[ "$(calls '^maat reserve')" = 1 ] || fail "error did not let the job run"
reset
run started FAKE_HANG=1
[ ! -e "$T/state/r1_111_1_test-go" ] || fail "hung reserve produced a reservation"
reset
run started FAKE_RESERVE_RC=1
[ -z "$(ls "$T/state")" ] || fail "failed reserve left a state file"
run completed
[ "$(calls '^maat release')" = 0 ] || fail "released something that was never taken"
pass "Ma'at error or hang: exit 0, job runs, nothing stored, nothing released"

# --- completed without started, and with a damaged state file ---
reset
run completed
[ "$(calls '^maat release')" = 0 ] || fail "released without a started"
case_badid() {
  reset
  SCRIPT=$1
  mkdir -p "$T/state"
  echo 'evil; id' >"$T/state/r1_111_1_test-go"
  run completed || return 1
  [ "$(calls '^maat release')" = 0 ]
}
case_badid "$S" || fail "released a malformed id"
pass "completed without started or with a bad id releases nothing"

# --- only this job's reservation: two jobs, one completes ---
case_own() {
  reset
  SCRIPT=$1
  run started FAKE_ID=res-A || return 1
  run started RUNNER_NAME=r2 GITHUB_JOB=build FAKE_ID=res-B || return 1
  run completed || return 1
  grep -q '^maat release res-A' "$T/calls" || return 1
  ! grep -q 'res-B' "$T/calls" || return 1
  [ "$(ls "$T/state" | wc -l | tr -d ' ')" = 1 ]
}
case_own "$S" || fail "own-id release: wrong id released or other job's state touched (log: $(cat "$T/calls"))"
pass "completed releases only its own reservation"

# --- GitHub calls the hooks with a single path and no argument ---
reset
run started-wrapper FAKE_ID=res-W
grep -q '^maat reserve m1' "$T/calls" || fail "started wrapper did not reserve"
run completed-wrapper
grep -q '^maat release res-W' "$T/calls" || fail "completed wrapper did not release res-W"
pass "wrapper files work with no argument"
# a plain copy of the folder, and a copy under an older/other file name for started
mkdir -p "$T/copy"
cp "$here"/runner-quiet-window*.sh "$T/copy/"
reset
echo 0 >"$T/count"
sh "$T/copy/runner-quiet-window-started.sh" >"$T/out" 2>&1 || fail "copied started wrapper failed"
[ "$(calls '^maat reserve')" = 1 ] || fail "copied folder: started did not reserve"
cp "$S" "$T/copy/old-name-completed.sh"
sh "$T/copy/old-name-completed.sh" >"$T/out" 2>&1 || fail "completed under another name failed"
grep -q '^maat release res-A' "$T/calls" || fail "completed under another name did not release"
reset
cp "$S" "$T/copy/old-name-started.sh"
echo 0 >"$T/count"
sh "$T/copy/old-name-started.sh" >"$T/out" 2>&1 || fail "started under another name failed"
sh "$T/copy/runner-quiet-window-completed.sh" >"$T/out" 2>&1 || fail "completed wrapper after another-name started failed"
grep -q '^maat release res-A' "$T/calls" || fail "started under an older name was not released by the current file"
pass "copied folder works; started and completed may come from different file names"

# --- state folder is private ---
reset
find "$T/state" -type d -delete 2>/dev/null
run started
mode=$(stat -c %a "$T/state" 2>/dev/null || stat -f %Lp "$T/state") # GNU first: GNU stat -f prints a filesystem report
[ "$mode" = 700 ] || fail "state folder mode is $mode, not 700"
pass "state folder is mode 700"

# --- exempt jobs never call Ma'at, in either mode ---
exempt() { # repository workflow
  reset
  run started "GITHUB_REPOSITORY=$1" "GITHUB_WORKFLOW=$2" FAKE_DEFER_N=9
  run completed "GITHUB_REPOSITORY=$1" "GITHUB_WORKFLOW=$2"
  [ ! -s "$T/calls" ] || fail "exempt job '$2' called Ma'at: $(cat "$T/calls")"
}
exempt SirsiMaster/sirsi-pantheon 'Release — Build & Publish'
exempt SirsiMaster/FinalWishes 'FinalWishes CI/CD Pipeline'
exempt SirsiMaster/FinalWishes 'FinalWishes Exact-SHA Production (Self-Hosted)'
exempt SirsiMaster/FinalWishes 'iOS - TestFlight Upload (Self-Hosted M5)'
exempt SirsiMaster/FinalWishes 'Deploy to Firebase Hosting on PR (FinalWishes)'
pass "release and FinalWishes deploy workflows are exempt"
reset
run started GITHUB_WORKFLOW='FinalWishes Legal Corpus Ingest' GITHUB_REPOSITORY=SirsiMaster/FinalWishes
[ "$(calls '^maat reserve')" = 1 ] || fail "non-deploy FinalWishes workflow was exempted"
reset
run started GITHUB_REPOSITORY=SirsiMaster/FinalWishes GITHUB_WORKFLOW='Release — Build & Publish'
[ "$(calls '^maat reserve')" = 1 ] || fail "exemption matched on workflow name alone"
pass "exemption needs both repository and workflow"

# --- no sirsi, unknown Mac, bad mode: silent exit 0 ---
reset
run started PATH="$T/empty:/usr/bin:/bin"
[ ! -s "$T/out" ] || fail "missing sirsi printed something"
run started MAAT_HOOK_MACHINE= PATH="$T/bin:/usr/bin:/bin" # hostname here may be a real Mac; only rc matters
run bogus
pass "missing sirsi, odd host or bad mode: exit 0"

# --- file mode: no credential, no sirsi call, wait only on a fresh defer=true file ---
D=$T/defer.json
held='{"defer": true, "holder": "claude-inference", "regime": "quiet", "est_end": "2026-12-20T05:00:00Z"}'
file_run() { # CONTENT ('-' = leave the file alone) [VAR=value ...]
  reset
  [ "$1" = - ] || printf '%s\n' "$1" >"$D"
  shift
  run started "MAAT_HOOK_DEFER_FILE=$D" MAAT_HOOK_WAIT_SEC=2 "$@"
  run completed "MAAT_HOOK_DEFER_FILE=$D"
  [ ! -s "$T/calls" ] || fail "file mode called sirsi: $(cat "$T/calls")"
  grep -q 'no build reservation is taken' "$T/out" && fail "completed logged the started line"
  return 0
}
waited() { grep -q 'waiting up to' "$T/out"; }
# run started alone to read its output (completed overwrites $T/out)
reset
printf '%s\n' "$held" >"$D"
run started "MAAT_HOOK_DEFER_FILE=$D" MAAT_HOOK_WAIT_SEC=2 PATH="$T/empty:/usr/bin:/bin"
grep -q 'waiting up to.*m1.*quiet.*claude-inference.*2026-12-20T05' "$T/out" || fail "file mode did not wait on a fresh file: $(cat "$T/out")"
grep -q 'starting the job anyway' "$T/out" || fail "file mode did not keep the wait bound"
grep -q 'no build reservation is taken' "$T/out" || fail "file mode did not say it takes no reservation"
file_run "$held"
file_run '{"defer": false, "holder": "", "regime": "", "est_end": ""}'
reset; run started "MAAT_HOOK_DEFER_FILE=$D"; waited && fail "waited on defer=false"
for bad in 'not json' '"defer": true, "holder": "x"' ''; do
  reset; printf '%s\n' "$bad" >"$D"; run started "MAAT_HOOK_DEFER_FILE=$D"; waited && fail "waited on garbage: $bad"
done
printf '%s\n' "$held" >"$D"; touch -t 202001010000 "$D"
reset; run started "MAAT_HOOK_DEFER_FILE=$D"; waited && fail "waited on a stale file"
reset; run started "MAAT_HOOK_DEFER_FILE=$T/nope.json"; waited && fail "waited on a missing file"
[ ! -s "$T/calls" ] || fail "file mode called sirsi"
file_run -
pass "file mode: waits only on a fresh defer=true file, never calls sirsi"

# --- publisher: only the allowed fields, 0644, nothing written when Ma'at fails ---
P=$here/maat-defer-publish.sh
reset
rm -f "$D"
echo 0 >"$T/count"
FAKE_DEFER_N=1 sh "$P" m1 "$D" || fail "publisher failed"
got=$(sed 's/"checked_at": "20[0-9-]*T[0-9:]*Z"/"checked_at": T/' "$D")
[ "$got" = "${held%\}}, \"checked_at\": T}" ] || fail "publisher wrote: $got"
[ "$(stat -c %a "$D" 2>/dev/null || stat -f %Lp "$D")" = 644 ] || fail "published file is not 0644"
# not 1: the hook counts whole seconds, so a tick right after it starts would end a 1 s wait unseen
run started "MAAT_HOOK_DEFER_FILE=$D" MAAT_HOOK_WAIT_SEC=3
waited || fail "hook did not wait on the publisher's own output"
sh "$P" m1 "$D" || fail "publisher failed on a clear Mac"
grep -q '^{"defer": false, "holder": "", "regime": "", "est_end": "", ' "$D" || fail "clear state wrong: $(cat "$D")"
rm -f "$D"
if FAKE_DEFER_RC=1 sh "$P" m1 "$D"; then fail "publisher reported success on a failed call"; fi
[ ! -e "$D" ] && [ -z "$(ls "$D".* 2>/dev/null)" ] || fail "failed call wrote a file"
pass "publisher writes only the allowed fields, and nothing when the call fails"

# --- negative controls: a broken copy of the script must make the checks above fail ---
mutant() { # NAME sed-expr: a changed copy that must differ from the original
  sed "$2" "$S" >"$T/$1.sh"
  cmp -s "$S" "$T/$1.sh" && fail "negctl $1: mutation changed nothing"
}
mutant never-waits 's/\[ \$? = 97 \] || break/break/'
if case_wait "$T/never-waits.sh"; then fail "negctl: wait check stayed green when the script never waits"; fi
pass "(negative control): a script that never waits fails the wait check"
mutant any-id 's#^  statefile=\$state/\$key#  statefile=$(ls "$state"/* 2>/dev/null | tail -1)#'
if case_own "$T/any-id.sh"; then fail "negctl: own-id check stayed green when releasing any job's id"; fi
pass "(negative control): a script that releases any job's id fails the own-id check"
mutant any-string "s#^  case \$id in '' | \*\[!A-Za-z0-9._@-\]\*) return 0 ;; esac##"
if case_badid "$T/any-string.sh"; then fail "negctl: bad-id check stayed green when any id is released"; fi
pass "(negative control): a script that releases any id string fails the bad-id check"

echo "ALL PASS"
