#!/bin/bash
# Ma'at consults the known-failure catalog on EVERY failing gate step, before anyone (human or
# model) spends time or tokens on it. Sourced by .githooks/pre-push.
#
#   gate_run <step> <command...>   run the command with output captured; on failure print the
#                                  failure lines, ask Ma'at, and return the command's status
#   gate_advise <step> <file>      ask Ma'at about a captured output file (known -> cause + fix;
#                                  unknown -> how to record it)
#
# The advisor (cmd/maat-advise) imports only the catalog package, so it still builds when the
# code under test does not compile. If it cannot run at all the gate says so and carries on:
# advising never changes the gate's verdict. MAAT_ADVISE=off disables it.

GATE_OUT="${GATE_OUT:-$(mktemp -d)}"

# Run a command without the hook's repository-local git variables. go (module
# fetches) and tests run git on other repositories; an inherited GIT_DIR would
# point that git at the pushed one. Subshell: the hook keeps its own.
without_hook_git() (
    names=$(git rev-parse --local-env-vars) || return 1
    for name in $names; do unset "$name"; done
    "$@"
)

gate_advise() {
    local step="$1" file="$2"
    [ "${MAAT_ADVISE:-}" = "off" ] && return 0
    [ -s "$file" ] || return 0
    local root; root="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
    if ! (cd "$root" && without_hook_git go run ./cmd/maat-advise --step "$step" < "$file") 2>"$GATE_OUT/advise.err"; then
        echo "  𓆄 Ma'at: the advisor could not run ($(head -c 160 "$GATE_OUT/advise.err" | tr '\n' ' ')); read the failure above."
    fi
    return 0
}

# Ma'at build rules — WARN ONLY (owner decision 2026-12-19): reuse first, a different agent
# reviews, one build folder per line of work. `build_rules_warn <range>` prints warnings and
# records them under ~/.sirsi/evidence/build-rules/. It ALWAYS returns 0: a build failure, a
# missing or crashing binary, or a run past its time limit prints one line and the push goes
# on. MAAT_BUILD_RULES=off disables it; MAAT_BUILD_RULES_BIN supplies a prebuilt checker.
_br_timed() {
    local secs="$1" rc=0; shift
    "$@" & local pid=$!
    ( sleep "$secs"; kill "$pid" ) >/dev/null 2>&1 & local watch=$!
    wait "$pid" 2>/dev/null || rc=$?
    kill "$watch" >/dev/null 2>&1 || true
    return "$rc"
}

build_rules_warn() {
    [ "${MAAT_BUILD_RULES:-}" = "off" ] && return 0
    local range="$1" bin="${MAAT_BUILD_RULES_BIN:-}" rc=0
    local root; root="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
    if [ -z "$bin" ]; then
        bin="$GATE_OUT/sirsi-build-rules"
        without_hook_git _br_timed "${MAAT_BUILD_RULES_BUILD_TIMEOUT:-25}" sh -c 'cd "$1" && go build -o "$2" ./cmd/sirsi' _ "$root" "$bin" >/dev/null 2>&1 || rc=$?
        if [ "$rc" -ne 0 ]; then
            echo "  𓆄 build-rules: checker not built (status $rc); skipped, push unaffected"
            return 0
        fi
    fi
    # ponytail: --range empty on a first push of an unbased branch -> the verb falls back itself.
    _br_timed "${MAAT_BUILD_RULES_TIMEOUT:-12}" "$bin" maat build-rules --root "$root" --pushing ${range:+--range "$range"} || rc=$?
    if [ "$rc" -ne 0 ]; then
        echo "  𓆄 build-rules: checker did not finish (status $rc); skipped, push unaffected"
    fi
    return 0
}

gate_show_failure() {
    # The hook removes its temporary log at exit. Emit every retained line
    # before cleanup so later failures and unclassified linker details survive
    # in the caller's ordinary captured stdout/stderr. Never alter the verdict.
    sed 's/^/     /' "$1"
}

gate_run() {
    local step="$1"; shift
    local log="$GATE_OUT/$step.log"
    without_hook_git "$@" >"$log" 2>&1
    local rc=$?
    # The command's own status, captured before anything else runs. (An `if cmd; then ..; fi`
    # with no else yields 0 when cmd fails, which would make every failing step look green.)
    [ "$rc" -eq 0 ] && return 0
    gate_show_failure "$log"
    gate_advise "$step" "$log"
    return "$rc"
}
