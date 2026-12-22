#!/bin/sh
# Stubbed tests for runner-to-ci-user.sh. Every command that could touch the
# host (sudo, launchctl, dscl, tar, ...) is a stub; HOME is a temp folder.
set -eu

me=$(cd "$(dirname "$0")" && pwd)/runner-to-ci-user.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
mkdir "$t/bin"
stub() { { echo '#!/bin/sh'; cat; } > "$t/bin/$1"; chmod +x "$t/bin/$1"; }
stub sudo <<'EOF'
echo "sudo $*" >> "$LOG"
while :; do case $1 in -n|-H|--preserve-env=*) shift ;; -u) shift 2 ;; *) break ;; esac; done
case $1 in # nothing is ever executed
  tar) cat >/dev/null ;;
  test) case "$2 $3" in
      -f\ *no-such-runner*) exit 1 ;;
      -[fx]\ *) ;;
      -e\ *.copying) [ "${MARK:-0}" = 1 ] ;;
      -e\ *) [ "${EXISTS:-0}" = 1 ] ;;
      *) exit 1 ;;
    esac ;;
esac
EOF
stub tar <<'EOF'
exit "${TARFAIL:-0}"
EOF
stub launchctl <<'EOF'
echo "launchctl $*" >> "$LOG"
[ "$1" != print ]
EOF
stub dscl <<'EOF'
echo "PrimaryGroupID: 601"
EOF
stub id <<'EOF'
case $1 in -u) echo 501 ;; -g) echo 601 ;; esac
EOF
stub dseditgroup <<'EOF'
exit 1
EOF
for c in ps sleep plutil; do echo 'exit 0' | stub $c; done

PATH=$t/bin:/usr/bin:/bin
for c in sudo tar launchctl dscl; do
  [ "$(command -v $c)" = "$t/bin/$c" ] || { echo "stub $c not first on PATH" >&2; exit 1; }
done

fails=0
ok() { d=$1; shift; if "$@"; then echo "ok   $d"; else echo "FAIL $d"; fails=1; fi; }
# move <extra args...>: fresh fake home and runner, then an --apply run against the stubs.
move() {
  h=$(mktemp -d "$t/h.XXXXXX"); LOG=$h/log; : > "$LOG"
  mkdir -p "$h/r" "$h/Library/LaunchAgents"; : > "$h/r/config.sh"
  plist=$h/Library/LaunchAgents/actions.runner.SirsiMaster-sirsi-pantheon.n.plist
  case " $* " in *" --resume "*) ;; *) : > "$plist" ;; esac
  rc=0
  out=$(LOG=$LOG HOME=$h RUNNER_BUSY=false ACTIONS_RUNNER_INPUT_TOKEN=dummy \
    sh "$me" --runner-dir "$h/r" --name n --labels x --apply "$@" 2>&1) || rc=$?
}
never() { ! grep -q -- "$1" "$LOG"; }

move
ok "clean move succeeds" [ "$rc" = 0 ]
ok "clean move starts the daemon" grep -q 'launchctl bootstrap system' "$LOG"

TARFAIL=2; export TARFAIL; move; unset TARFAIL
ok "failing tar reader stops the script" [ "$rc" != 0 ]
ok "failing tar reader: no registration" never 'config.sh --unattended'
ok "failing tar reader: no daemon" never 'launchctl bootstrap'

EXISTS=1; export EXISTS; move; unset EXISTS
ok "existing target is refused" [ "$rc" != 0 ]
ok "existing target: old runner not stopped" never 'launchctl bootout'
ok "existing target: old plist stays" [ -e "$plist" ]

MARK=1; export MARK; move --resume; unset MARK
ok "resume refuses an unfinished copy" [ "$rc" != 0 ]
ok "unfinished copy: no registration" never 'config.sh --unattended'

LOG=$t/selftest.log; export LOG
ok "built-in --self-test passes" sh "$me" --self-test
exit $fails
