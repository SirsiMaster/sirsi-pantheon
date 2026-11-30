#!/usr/bin/env bash
# ci-postgres.sh — the Postgres leg of the router store suite (ADR-062 rs-07b).
#
# CLAIM (A35): on this runner, a fresh PostgreSQL 16 cluster accepts
# pg/roles.sql + pg/schema.sql as router_migrator (structure, trigger
# behaviour, router_service least privilege — scripts/check-pg-schema.sh, which
# includes its own negative controls), and the entire internal/routerstore
# suite passes against it under SIRSI_TEST_PG_DSN. PostgreSQL 16 specifically:
# check-pg-schema.sh's ADMIN OPTION negative control relies on PostgreSQL 16's
# ALTER ROLE enforcement (pg/roles.sql) — PostgreSQL 14 does not enforce it,
# so the same negative control silently fails to observe a refusal on 14.
# Runs on the hosted macos-14 GitHub Actions runner (ci.yml provisions
# postgresql@16 onto PATH beforehand). PostgreSQL tools must be on PATH;
# missing tools fail this required leg instead of reporting unexecuted tests
# as green.
#
# Usage: bash scripts/ci-postgres.sh          (start → checks → tests → stop)
set -euo pipefail
for name in $(compgen -e); do
  case "$name" in PG*) unset "$name";; esac
done
export LC_ALL=C   # macOS: under a Unicode locale the postmaster "becomes multithreaded during startup" and refuses to start

ROOT="$(git rev-parse --show-toplevel)"
PORT="${SIRSI_CI_PG_PORT:-54331}"
DATA="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/sirsi-ci-pg-$$"
export PGPORT="$PORT" PGUSER=sirsi

for bin in initdb pg_ctl psql; do
  command -v "$bin" >/dev/null || {
    echo "::error title=PostgreSQL CI prerequisite missing::$bin is not on PATH; required PostgreSQL tests did not run. Provision PostgreSQL before this step." >&2
    exit 1
  }
done

SOCK="$(mktemp -d /tmp/sirsi-pg-sock.XXXXXXXX)"
export PGHOST="$SOCK"
cleanup() { pg_ctl -D "$DATA" -m fast stop >/dev/null 2>&1 || true; rm -rf "$DATA" "$SOCK"; }
trap cleanup EXIT

initdb -D "$DATA" -U sirsi --auth=trust -E UTF8 >/dev/null
if ! pg_ctl -D "$DATA" -o "-p $PORT -k $SOCK -c listen_addresses=''" -l "$DATA/pg.log" start >/dev/null; then
  echo "::error title=PostgreSQL CI startup failed::Temporary PostgreSQL server did not start; database tests did not run." >&2
  if [[ -f "$DATA/pg.log" ]]; then
    cat "$DATA/pg.log" >&2
  else
    echo "PostgreSQL did not create a startup log." >&2
  fi
  exit 1
fi
for i in $(seq 1 30); do psql -X -d postgres -qtAc 'select 1' >/dev/null 2>&1 && break; sleep 1; done
psql -X -d postgres -qtAc 'select 1' >/dev/null || { echo "FAIL: postgres did not come up"; cat "$DATA/pg.log"; exit 1; }
echo "postgres $(psql -X -d postgres -qtAc 'show server_version') on :$PORT"

# 1. schema + behaviour + least-privilege (with its negative controls)
bash "$ROOT/scripts/check-pg-schema.sh"

# 2. the whole routerstore suite on the Postgres driver
psql -X -d postgres -qtAc "CREATE DATABASE routerstore_test ENCODING 'UTF8' TEMPLATE template0" >/dev/null
( cd "$ROOT" && SIRSI_TEST_PG_DSN="postgres://sirsi@/routerstore_test?host=$SOCK&port=$PORT" go test ./internal/routerstore/ -count=1 )
echo "OK: routerstore suite green on PostgreSQL"

