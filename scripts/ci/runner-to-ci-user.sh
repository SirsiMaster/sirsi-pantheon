#!/bin/sh
# Move one self-hosted GitHub Actions runner from the admin account to the
# non-admin macOS user sirsi-ci. Run ON the target Mac as the admin user.
# Dry-run by default; --apply to act. Never touches passwords: the account has
# Password "*" (no login) and the registration token is read from
# ACTIONS_RUNNER_INPUT_TOKEN only (env, never argv, never echoed).
#
# Usage: RUNNER_BUSY=false ACTIONS_RUNNER_INPUT_TOKEN=... \
#   runner-to-ci-user.sh --runner-dir DIR --name NAME --labels L [--env-file F] [--resume] [--apply]
#   --env-file F  lines appended to the new runner .env before it starts (e.g. the quiet-window hooks)
#   --resume      continue after step 4 (old runner stopped, software copied, not yet registered)
#        runner-to-ci-user.sh --self-test
set -eu

CI=sirsi-ci
HOMEDIR=/Users/$CI
URL=https://github.com/SirsiMaster/sirsi-pantheon
DIR= NAME= LABELS= ENVFILE= RESUME=0 APPLY=0 SELFTEST=0
die() { echo "ERROR: $*" >&2; exit 1; }
run() { if [ "$APPLY" = 1 ]; then "$@"; else printf 'DRY: %s\n' "$*"; fi; }

while [ $# -gt 0 ]; do
  case $1 in
    --runner-dir) [ $# -ge 2 ] || die "$1 needs a value"; DIR=$2; shift 2 ;;
    --name) [ $# -ge 2 ] || die "$1 needs a value"; NAME=$2; shift 2 ;;
    --labels) [ $# -ge 2 ] || die "$1 needs a value"; LABELS=$2; shift 2 ;;
    --env-file) [ $# -ge 2 ] || die "$1 needs a value"; ENVFILE=$2; shift 2 ;;
    --resume) RESUME=1; shift ;; # old runner already stopped and software copied
    --apply) APPLY=1; shift ;;
    --self-test) SELFTEST=1; shift ;;
    *) die "unknown argument: $1" ;;
  esac
done

if [ "$SELFTEST" = 1 ]; then
  me=$0; t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
  mkdir "$t/r"; : > "$t/r/config.sh"
  fails=0
  chk() { # description, expected-substring, command...
    d=$1; w=$2; shift 2
    out=$("$@" 2>&1) || true
    case $out in *"$w"*) echo "ok   $d" ;; *) echo "FAIL $d"; fails=1 ;; esac
  }
  chk "missing args rejected" "required" sh "$me"
  chk "bad name rejected" "invalid --name" sh "$me" --runner-dir "$t/r" --name 'a b' --labels x
  chk "missing runner dir rejected" "config.sh" sh "$me" --runner-dir "$t/none" --name n --labels x
  chk "busy runner aborts" "RUNNER_BUSY" env RUNNER_BUSY=true sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "dry-run prints plan" "DRY: " env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "dry-run prints rollback" "ROLLBACK" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "tar excludes .runner_migrated and config-out.txt" "--exclude ./.runner_migrated --exclude ./config-out.txt" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "copy is unpacked as the CI user" 'sudo -n -u "$3" tar' env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "unreadable env file rejected" "not a readable file" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x --env-file "$t/none"
  chk "resume without a copy rejected" "has no copied runner" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name no-such-runner --labels x --resume
  ln -s "$t/old/bin.9" "$t/r/bin"
  chk "self-updated link stays in the new copy" "ln -sfn bin.9 " env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "daemon GroupName is sirsi-ci" "<key>GroupName</key><string>sirsi-ci</string>" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "verify checks admin-home isolation" "cannot enter admin home" env RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x
  chk "apply without token aborts" "ACTIONS_RUNNER_INPUT_TOKEN" env -u ACTIONS_RUNNER_INPUT_TOKEN RUNNER_BUSY=false HOME="$t" sh "$me" --runner-dir "$t/r" --name n --labels x --apply
  exit $fails
fi

[ -n "$DIR" ] && [ -n "$NAME" ] && [ -n "$LABELS" ] || die "--runner-dir, --name and --labels are required"
case $NAME in ''|*[!A-Za-z0-9._-]*) die "invalid --name" ;; esac
case $LABELS in *[!A-Za-z0-9._,-]*) die "invalid --labels" ;; esac
[ -f "$DIR/config.sh" ] || die "$DIR/config.sh not found"
[ "${RUNNER_BUSY:-}" = false ] || die "RUNNER_BUSY must be exactly 'false' (Ra checks the GitHub API first)"
[ "$APPLY" = 0 ] || [ -n "${ACTIONS_RUNNER_INPUT_TOKEN:-}" ] || die "ACTIONS_RUNNER_INPUT_TOKEN unset"

case $DIR in /*) ;; *) die "--runner-dir must be absolute" ;; esac
case $ENVFILE in ''|/*) ;; *) die "--env-file must be absolute" ;; esac
[ -z "$ENVFILE" ] || { [ -f "$ENVFILE" ] && [ -r "$ENVFILE" ]; } || die "--env-file $ENVFILE is not a readable file"
cd / # $CI cannot stand in the admin home

NEW=$HOMEDIR/actions-runner/$NAME
OLDPLIST=$HOME/Library/LaunchAgents/actions.runner.SirsiMaster-sirsi-pantheon.$NAME.plist
LABEL=$(basename "$OLDPLIST" .plist)
DPLIST=/Library/LaunchDaemons/ci.actions.runner.$NAME.plist
# gui/<uid> only exists with a logged-in session (e.g. not over bare ssh); else user/<uid>
if launchctl print "gui/$(id -u)" >/dev/null 2>&1; then DOM=gui/$(id -u); else DOM=user/$(id -u); fi

rollback() { cat <<EOF
=== ROLLBACK (restores the old admin-account runner) ===
sudo -n launchctl bootout system/ci.actions.runner.$NAME
sudo -n rm $DPLIST
mv $OLDPLIST.pre-ci-user $OLDPLIST
launchctl bootstrap $DOM $OLDPLIST
# Old dir was left intact, but the runner was re-registered with --replace, so
# its old credentials are dead: run config.sh in $DIR with a NEW token and --replace.
EOF
}
trap '[ $? = 0 ] || { echo "FAILED; state may be partial." >&2; rollback >&2; }' EXIT

ensure_user() {
  g=$(dscl . -read /Groups/$CI PrimaryGroupID 2>/dev/null | awk '{print $2}')
  if [ -z "$g" ]; then
    g=601
    used=$(dscl . -list /Groups PrimaryGroupID | awk '{print $2}')
    while echo "$used" | grep -qx "$g"; do g=$((g + 1)); done
    run sudo -n dscl . -create /Groups/$CI
    run sudo -n dscl . -create /Groups/$CI PrimaryGroupID "$g"
    run sudo -n dscl . -create /Groups/$CI RealName "Sirsi CI runner"
  fi
  if id "$CI" >/dev/null 2>&1; then
    if dseditgroup -o checkmember -m "$CI" admin >/dev/null 2>&1; then die "$CI is in group admin"; fi
    if [ "$(id -g "$CI")" = 20 ]; then # staff can traverse the admin home (0750 staff)
      run sudo -n dscl . -create /Users/$CI PrimaryGroupID "$g"
      run sudo -n chown -R "$CI:$CI" $HOMEDIR
    fi
    echo "user $CI exists and is not admin"; return
  fi
  uid=601
  used=$(dscl . -list /Users UniqueID | awk '{print $2}')
  while echo "$used" | grep -qx "$uid"; do uid=$((uid + 1)); done
  u=/Users/$CI
  run sudo -n dscl . -create $u
  run sudo -n dscl . -create $u UserShell /bin/zsh
  run sudo -n dscl . -create $u RealName "Sirsi CI runner"
  run sudo -n dscl . -create $u UniqueID "$uid"
  run sudo -n dscl . -create $u PrimaryGroupID "$g"
  run sudo -n dscl . -create $u NFSHomeDirectory $HOMEDIR
  run sudo -n dscl . -create $u Password '*'
  run sudo -n dscl . -create $u IsHidden 1
  run sudo -n mkdir -p $HOMEDIR
  run sudo -n chown "$CI:$CI" $HOMEDIR
  run sudo -n chmod 0700 $HOMEDIR
}

plist_xml() { cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>ci.actions.runner.$NAME</string>
<key>UserName</key><string>$CI</string>
<key>GroupName</key><string>$CI</string>
<key>ProgramArguments</key><array><string>$NEW/runsvc.sh</string></array>
<key>WorkingDirectory</key><string>$NEW</string>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>EnvironmentVariables</key><dict>
<key>ACTIONS_RUNNER_SVC</key><string>1</string>
<key>PATH</key><string>/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
<key>HOME</key><string>$HOMEDIR</string>
</dict>
<key>StandardOutPath</key><string>$NEW/_diag/launchd.out.log</string>
<key>StandardErrorPath</key><string>$NEW/_diag/launchd.err.log</string>
</dict></plist>
EOF
}

echo "== 1. user"; ensure_user
echo "== 2. runner idle: RUNNER_BUSY=false"
if [ "$RESUME" = 1 ]; then
  if [ -e "$OLDPLIST" ] || launchctl print "$DOM/$LABEL" >/dev/null 2>&1; then die "--resume: old runner is still installed; run without --resume"; fi
  sudo -n test -f "$NEW/config.sh" || die "--resume: $NEW has no copied runner"
  if sudo -n test -e "$NEW.copying"; then die "--resume: copy into $NEW did not finish; remove it and $NEW.copying by hand"; fi
fi
if [ "$RESUME" = 0 ]; then
# Never merge into an existing runner; check before anything stops. Admin can't stat inside 0700 /Users/sirsi-ci,
# so this asks via sudo, and a sudo that fails must not read as "absent".
if [ "$APPLY" = 1 ]; then sudo -n true || die "sudo -n failed; cannot check $NEW"; fi
# ponytail: abort if NEW exists; Ra removes a half-copied dir by hand (no rm -rf here)
if sudo -n test -e "$NEW" || sudo -n test -L "$NEW"; then die "$NEW exists; inspect, remove by hand, retry"; fi
echo "== 3. stop old runner"
run launchctl bootout "$DOM/$LABEL"
run mv "$OLDPLIST" "$OLDPLIST.pre-ci-user"
echo "== 4. copy runner software"
# $HOMEDIR belongs to $CI, whose jobs may run right now: root never writes in it (a planted link would redirect root).
run sudo -n -u "$CI" mkdir -p "$NEW"
run sudo -n -u "$CI" touch "$NEW.copying" # stays behind if the copy dies; --resume refuses it
# bash for pipefail: a failure on the reading tar must stop the script.
run bash -c 'set -o pipefail; tar -C "$1" -cf - --exclude ./.runner --exclude ./.runner_migrated --exclude ./config-out.txt --exclude ./.credentials --exclude ./.credentials_rsaparams --exclude ./_work --exclude ./_diag --exclude ./.env --exclude ./.path --exclude ./.service . | sudo -n -u "$3" tar -C "$2" -xf -' _ "$DIR" "$NEW" "$CI"
run sudo -n -u "$CI" rm -f "$NEW.copying"
fi
run sudo -n -u "$CI" mkdir -p "$NEW/_diag"
# A self-updated runner has absolute bin/externals links into the OLD home; keep them inside $NEW.
for l in bin externals; do
  if t=$(readlink "$DIR/$l"); then run sudo -n -u "$CI" ln -sfn "$(basename "$t")" "$NEW/$l"; fi
done
if [ "$APPLY" = 1 ]; then sudo -n -u "$CI" test -x "$NEW/bin/Runner.Listener" || die "$NEW/bin/Runner.Listener is not runnable by $CI"; fi
echo "== 5. register as $CI (token via env only)"
set +x
run sudo -n --preserve-env=ACTIONS_RUNNER_INPUT_TOKEN -H -u "$CI" sh -c 'cd "$1" && PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin ./config.sh --unattended --url "$2" --name "$3" --labels "$4" --replace --work _work' _ "$NEW" "$URL" "$NAME" "$LABELS"
# As the CI user, never root: a CI job could have planted $NEW/.env as a link.
if [ -n "$ENVFILE" ]; then run sudo -n -u "$CI" sh -c "cat >> \"\$1/.env\"" _ "$NEW" < "$ENVFILE"; fi
echo "== 6. LaunchDaemon $DPLIST"
if [ "$APPLY" = 1 ]; then
  tmp=$(mktemp); plist_xml > "$tmp"; plutil -lint "$tmp" >/dev/null
  sudo -n install -m 0644 -o root -g wheel "$tmp" "$DPLIST"; rm -f "$tmp"
  sudo -n launchctl bootstrap system "$DPLIST" || { sleep 3; sudo -n launchctl bootstrap system "$DPLIST"; } # EIO 5 right after bootout
else plist_xml; echo "DRY: sudo -n launchctl bootstrap system $DPLIST"; fi
echo "== 7. verify"
if [ "$APPLY" = 1 ]; then
  sleep 5; ps -o user=,pid=,command= -U "$CI" | grep Runner.Listener || echo "WARNING: no Runner.Listener yet"
  if dseditgroup -o checkmember -m "$CI" admin >/dev/null 2>&1; then echo "WARNING: $CI IS admin"; else echo "$CI is not an admin member"; fi
  if sudo -n -u "$CI" ls "$HOME" >/dev/null 2>&1; then echo "WARNING: $CI CAN enter $HOME"; else echo "ok: cannot enter admin home"; fi
  if sudo -n -u "$CI" sudo -n true >/dev/null 2>&1; then echo "WARNING: $CI has sudo"; else echo "ok: $CI has no sudo"; fi
else echo "DRY: ps -o user=,pid=,command= -U $CI | grep Runner.Listener; dseditgroup checkmember admin"
  echo "DRY: sudo -n -u $CI ls $HOME must fail (ok: cannot enter admin home); sudo -n -u $CI sudo -n true must fail"; fi
rollback
