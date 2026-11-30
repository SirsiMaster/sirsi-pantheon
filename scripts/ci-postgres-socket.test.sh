#!/usr/bin/env bash
# Two isolated clusters must coexist on the same PostgreSQL port number.
set -euo pipefail
for name in $(compgen -e); do
  case "$name" in PG*) unset "$name";; esac
done
export LC_ALL=C
root="$(mktemp -d /tmp/sirsi-pg-test.XXXXXXXX)"
cleanup() {
  for n in 1 2; do pg_ctl -D "$root/data$n" -m fast stop >/dev/null 2>&1 || true; done
  rm -rf "$root"
}
trap cleanup EXIT
for n in 1 2; do
  mkdir "$root/socket$n"
  initdb -D "$root/data$n" -U sirsi --auth=trust -E UTF8 >/dev/null
  pg_ctl -D "$root/data$n" -o "-p 54331 -k $root/socket$n -c listen_addresses=''" -l "$root/log$n" start >/dev/null
  if [[ "$n" == 1 ]]; then
    mkdir "$root/empty-sysconf"
    printf '\\! touch "%s"\n' "$root/positive-executed" > "$root/positive-rc"
    PGHOST="$root/socket$n" PGPORT=54331 PGUSER=sirsi PGSYSCONFDIR="$root/empty-sysconf" PSQLRC="$root/positive-rc" psql -d postgres -c 'SELECT 1' >/dev/null
    test -e "$root/positive-executed"
  fi
  PGHOST="$root/socket$n" PGPORT=54331 PGUSER=sirsi psql -X -d postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE fixture$n" >/dev/null
done
for n in 1 2; do
  test "$(PGHOST="$root/socket$n" PGPORT=54331 PGUSER=sirsi psql -X -d postgres -Atc "SELECT count(*) FROM pg_database WHERE datname = 'fixture$n'")" = 1
  test "$(PGHOST="$root/socket$n" PGPORT=54331 PGUSER=sirsi psql -X -d postgres -Atc "SELECT count(*) FROM pg_database WHERE datname LIKE 'fixture%' ")" = 1
done
echo 'OK: isolated PostgreSQL sockets coexist on one port number'
