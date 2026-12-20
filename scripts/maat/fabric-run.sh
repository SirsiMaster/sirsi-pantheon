#!/bin/bash
# Proven same-endpoint/own-UID work uses the normal local executor. Network
# transport defaults to auto; direct never bypasses a runtime-provided proxy.
set -euo pipefail
usage() { printf 'usage: sirsi-fabric-run [--plan] [--transport auto|socks|direct] m1|m5|studio --work ID [--cpu-cores N] [--timeout SECONDS] -- COMMAND [ARG...]\n' >&2; exit 64; }
plan=0
transport_mode=auto
while [[ "${1:-}" == --plan || "${1:-}" == --transport ]]; do
  case "$1" in
    --plan) plan=1; shift;;
    --transport) [[ $# -ge 2 ]] || usage; transport_mode=$2; shift 2;;
  esac
done
[[ "$transport_mode" == auto || "$transport_mode" == socks || "$transport_mode" == direct ]] || usage
host=${1:-}; [[ -n "$host" ]] || usage; shift
case "$host" in m1|m5|studio) ;; *) usage;; esac
work=; cores=1; timeout=90
while [[ $# -gt 0 && "$1" != -- ]]; do
  [[ $# -ge 2 ]] || usage
  case "$1" in
    --work) work=$2;;
    --cpu-cores) cores=$2;;
    --timeout) timeout=$2;;
    *) usage;;
  esac
  shift 2
done
[[ "${1:-}" == -- ]] || usage; shift
[[ $# -gt 0 && "$work" =~ ^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$ ]] || usage
[[ "$cores" =~ ^[1-9][0-9]?$ && "$timeout" =~ ^[1-9][0-9]{0,4}$ ]] || usage
(( cores <= 64 && timeout <= 86400 )) || usage
agent=${SIRSI_ROUTER_AGENT:-${SIRSI_AGENT_ID:-}}
[[ "$agent" =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]] || { printf 'REFUSED: own logical lane identity missing\n' >&2; exit 78; }
if [[ -n "${SIRSI_AGENT_ID:-}" && "${SIRSI_AGENT_ID}" != "$agent" ]]; then
  printf 'REFUSED: conflicting lane identities\n' >&2; exit 78
fi
script_dir=$(CDPATH= cd -- "$(/usr/bin/dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
selector="$script_dir/fabric-endpoints.py"
[[ -f "$selector" && ! -L "$selector" ]] || { printf 'REFUSED: shared endpoint selector absent\n' >&2; exit 78; }
# --plan makes no native/network observations. A real dispatch compares the
# exact enrolled endpoint to kernel ownership, not names or ambient identity.
# Invoke directly (no command substitution): selector PPID is this shell PID,
# retained by exec as the normal supervisor PID. Diagnostics stay on stderr.
if [[ "$plan" != 1 ]]; then
  if /usr/bin/python3 "$selector" dispatch "$host"; then
    local_runner="$HOME/.local/bin/sirsi-maat-run"
    test -x "$local_runner" || { printf 'REFUSED: installed local supervisor absent\n' >&2; exit 78; }
    exec "$local_runner" --agent "$agent" --register-executor --work "$work" --cpu-cores "$cores" --timeout "$timeout" -- "$@"
  else
    dispatch_status=$?
    # 3 is the closed unknown/remote result, not a failed admission or SSH retry.
    [[ "$dispatch_status" == 3 ]] || exit "$dispatch_status"
  fi
fi
proxy_url=${ALL_PROXY:-${all_proxy:-}}
if [[ -n "${ALL_PROXY:-}" && -n "${all_proxy:-}" && "$ALL_PROXY" != "$all_proxy" ]]; then
  printf 'REFUSED: conflicting runtime proxy settings\n' >&2; exit 78
fi
# The transport only uses the SOCKS proxy; HTTP(S)_PROXY (e.g. Codex sandbox) may
# differ but still counts as "configured" so direct can never bypass it.
configured_proxy=${ALL_PROXY:-${all_proxy:-${HTTP_PROXY:-${http_proxy:-${HTTPS_PROXY:-${https_proxy:-}}}}}}
if [[ "$transport_mode" == auto ]]; then
  if [[ -n "$configured_proxy" ]]; then transport_mode=socks; else transport_mode=direct; fi
fi
if [[ "$transport_mode" == socks ]]; then
  case "$proxy_url" in socks5://*|socks5h://*) ;; *) printf 'REFUSED: supported runtime SOCKS proxy required\n' >&2; exit 78;; esac
  proxy=${proxy_url#*://}
  [[ "$proxy" =~ ^127\.0\.0\.1:[0-9]+$ ]] || { printf 'REFUSED: proxy must be loopback\n' >&2; exit 78; }
  port=${proxy#127.0.0.1:}
  [[ ${#port} -le 16 ]] || { printf 'REFUSED: invalid proxy port\n' >&2; exit 78; }
  while [[ "$port" == 0* && ${#port} -gt 1 ]]; do port=${port#0}; done
  [[ ${#port} -le 5 ]] && (( 10#$port >= 1 && 10#$port <= 65535 )) || { printf 'REFUSED: invalid proxy port\n' >&2; exit 78; }
else
  [[ -z "$configured_proxy" ]] || { printf 'REFUSED: configured runtime proxy must not be bypassed\n' >&2; exit 78; }
  # Prevent ambient SSH config from silently adding a proxy/jump to an explicit
  # direct transaction. Host authentication and known_hosts stay unchanged.
fi
trust=(-oUserKnownHostsFile="$HOME/.ssh/sirsi_known_hosts" -oGlobalKnownHostsFile=/dev/null
  -oKnownHostsCommand=none -oVerifyHostKeyDNS=no -oUpdateHostKeys=no
  -oHostKeyAlias="sirsi-$host" -oHostKeyAlgorithms=ssh-ed25519)
case "$host" in
  m1)
    destination=sirsimasterdev@sirsi-m1
    remote_runner=/Users/sirsimasterdev/.local/bin/sirsi-maat-run;;
  studio)
    destination=sirsimasterdev@sirsi-studio
    remote_runner=/Users/sirsimasterdev/.local/bin/sirsi-maat-run;;
  m5)
    destination=thekryptodragon@sirsi-m5
    remote_runner=/Users/thekryptodragon/.local/bin/sirsi-maat-run
    # M5 is enrolled under its stable logical identity, not its current
    # tailnet address. Keep the address for transport only; strict host-key
    # verification must use the existing named pin and its dedicated store.
    ;;
  *) usage;;
esac
# OpenSSH passes one command through the destination shell. Quote EVERY argv
# element as POSIX literal data, including the actual payload's arguments.
quote() { local value=${1//\'/\'\\\'\'}; printf "'%s'" "$value"; }
remote_command=
for arg in "$remote_runner" --agent "$agent" --register-executor --work "$work" --cpu-cores "$cores" --timeout "$timeout" -- "$@"; do
  remote_command+="$(quote "$arg") "
done
proxy_command="$(quote /usr/bin/python3) $(quote "$selector") connect $(quote "$host") --transport $(quote "$transport_mode")"
transport=(/usr/bin/ssh -oBatchMode=yes -oPasswordAuthentication=no -oKbdInteractiveAuthentication=no -oPreferredAuthentications=publickey
  -oStrictHostKeyChecking=yes -oConnectTimeout=45 -oServerAliveInterval=15 -oServerAliveCountMax=4
  -oProxyJump=none -oControlMaster=no -oControlPath=none -o "ProxyCommand=$proxy_command"
  "${trust[@]}" "$destination" "$remote_command")
# The wrapper caps --work at 128 chars of [A-Za-z0-9_.-]. Over the cap, only this
# ORIGIN label is bounded: prefix + head of id + '-' + 12 hex of sha256(id). $work stays exact.
origin_work="fabric-ssh-$work"
if (( ${#origin_work} > 128 )); then
  digest=$(printf %s "$work" | /usr/bin/shasum -a 256); digest=${digest:0:12}
  head=${work:0:$((128 - 11 - 1 - 12))}
  origin_work="fabric-ssh-${head//:/_}-$digest"
fi
origin=("$HOME/.local/bin/sirsi-maat-run" --agent "$agent" --register-executor --work "$origin_work" --cpu-cores 1 --timeout "$((timeout+120))" --)
if [[ "$plan" == 1 ]]; then
  printf 'PLAN_ONLY_NO_EXECUTION\n'
  printf 'SELF_DISPATCH=conditional exact enrolled endpoint kernel ownership + own UID; otherwise strict SSH\n'
  printf 'LOCAL_COMMAND='
  for arg in "$HOME/.local/bin/sirsi-maat-run" --agent "$agent" --register-executor --work "$work" --cpu-cores "$cores" --timeout "$timeout" -- "$@"; do quote "$arg"; printf ' '; done; printf '\n'
  printf 'ENDPOINT_POLICY=thunderbolt,thunderbolt-relay,classified-lan,tailscale; selection only inside admitted transport\n'
  printf 'REMOTE_COMMAND=%s\n' "$remote_command"
  printf '%q ' "${origin[@]}" "${transport[@]}"; printf '\n'
  exit 0
fi
test -x "${origin[0]}" || { printf 'REFUSED: installed local supervisor absent\n' >&2; exit 78; }
exec "${origin[@]}" "${transport[@]}"
