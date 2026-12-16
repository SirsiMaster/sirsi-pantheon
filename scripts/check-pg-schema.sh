#!/usr/bin/env bash
# check-pg-schema.sh — apply the Postgres router schema to a fresh database and
# prove it behaves (ADR-062 rs-05).
#
# CLAIM (A35): internal/routerstore/pg/{roles,schema}.sql apply cleanly as
# router_migrator on an empty database; every table, partial unique index and
# required v32 safety triggers exist and are enabled; a wake_event is emitted in the same
# transaction as an item insert; router_service cannot run DDL.
#
# Needs a reachable Postgres. Connection comes from PGHOST/PGPORT/PGUSER (a
# superuser or CREATEDB+CREATEROLE role), e.g. the scratch server:
#   PGHOST=127.0.0.1 PGPORT=54329 PGUSER=sirsi bash scripts/check-pg-schema.sh
set -euo pipefail

ROOT="$(git rev-parse --show-toplevel)"
DB="routerstore_check_$$"
# This destructive fixture is explicitly addressed by PGHOST/PGPORT/PGUSER.
# Reject libpq alternatives that can silently redirect that connection.
if [[ -n "${PGHOSTADDR:-}" || -n "${PGSERVICE:-}" ]]; then
  echo "ERROR: unset PGHOSTADDR and PGSERVICE; select the test server with PGHOST/PGPORT/PGUSER" >&2
  exit 1
fi
export PGHOST="${PGHOST:-127.0.0.1}" PGPORT="${PGPORT:-5432}" PGUSER="${PGUSER:-postgres}"
psqlq() { psql -X -v ON_ERROR_STOP=1 -qtA "$@"; }

cleanup() { psqlq -d postgres -c "DROP DATABASE IF EXISTS $DB;" >/dev/null 2>&1 || true; }
trap cleanup EXIT

psqlq -d postgres -c "CREATE DATABASE $DB;"
# Model Cloud SQL exactly: both users pre-exist, created by `gcloud sql users create` (LOGIN CREATEDB
# CREATEROLE, non-superuser), and the WHOLE bundle — roles.sql then schema.sql — runs as router_migrator
# in one transaction, as apply-schema-job.sh runs it. Roles are cluster-wide: start from none.
psqlq -d "$DB" -c "DROP ROLE IF EXISTS router_service; DROP ROLE IF EXISTS router_migrator;" >/dev/null
psqlq -d "$DB" -c "CREATE ROLE router_migrator LOGIN CREATEDB CREATEROLE; CREATE ROLE router_service LOGIN CREATEDB CREATEROLE;" >/dev/null
psqlq -d "$DB" -c "ALTER DATABASE $DB OWNER TO router_migrator;" >/dev/null
attrs() { psqlq -d "$DB" -c "SELECT rolsuper||' '||rolcreaterole||' '||rolcreatedb||' '||rolbypassrls FROM pg_roles WHERE rolname='router_service';"; }
bundle="$(mktemp)"; cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/roles.sql" "$ROOT/internal/routerstore/pg/schema.sql" "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql" > "$bundle"
# Negative control first: without ADMIN OPTION on router_service the migrator's ALTER ROLE is refused
# (PostgreSQL 16 user.c AlterRole) and, because the bundle is one transaction, nothing lands.
if PGUSER=router_migrator psqlq -1 -d "$DB" -f "$bundle" >/dev/null 2>&1; then
  echo "FAIL: the bundle must be refused when router_migrator lacks ADMIN OPTION on router_service"; exit 1
fi
[ "$(attrs)" = "false true true false" ] || { echo "FAIL: a refused bundle must leave router_service untouched, got [$(attrs)]"; exit 1; }
[ "$(psqlq -d "$DB" -c "SELECT count(*) FROM information_schema.tables WHERE table_schema='router';")" = 0 ] || { echo "FAIL: a refused bundle must leave no tables"; exit 1; }
# The one-time owner grant the job names, then the real apply as the migrator.
psqlq -d "$DB" -c "GRANT router_service TO router_migrator WITH ADMIN OPTION, INHERIT FALSE, SET FALSE;" >/dev/null
PGUSER=router_migrator psqlq -1 -d "$DB" -f "$bundle" >/dev/null
rm -f "$bundle"
[ "$(attrs)" = "false false false false" ] || { echo "FAIL: roles.sql must strip router_service CREATEDB/CREATEROLE on an existing role, got [$(attrs)]"; exit 1; }

tables=$(psqlq -d "$DB" -c "SELECT count(*) FROM information_schema.tables WHERE table_schema='router' AND table_type='BASE TABLE';")
triggers=$(psqlq -d "$DB" -c "SELECT count(*) FROM information_schema.triggers WHERE trigger_schema='router';")
partial=$(psqlq -d "$DB" -c "SELECT count(*) FROM pg_indexes WHERE schemaname='router' AND indexdef LIKE '%WHERE%';")
version=$(psqlq -d "$DB" -c "SELECT version FROM router.schema_version;")
# information_schema.triggers lists one row per (trigger, event); count distinct names.
trigger_names=$(psqlq -d "$DB" -c "SELECT count(DISTINCT trigger_name) FROM information_schema.triggers WHERE trigger_schema='router';")

# Use the same post-commit verifier as the deployed schema job.
q() { psqlq -d "$DB" -c "$1"; }
. "$ROOT/scripts/router-service/schema-v32-assert.sh"
verify_schema_v32

# Behaviour: an open item emits exactly one wake event (trigger), as
# router_service, and a duplicate event_key is ignored (ON CONFLICT DO NOTHING).
got=$(PGUSER=router_service psqlq -d "$DB" <<'SQL'
SET search_path = router;
INSERT INTO items(id,from_agent,to_agent,title,opened) VALUES('it-1','a','b','t','2026-01-01T00:00:00Z');
INSERT INTO wake_events(event_id,event_key,agent,source_kind,source_id,reason,created,updated)
  VALUES('dup','item:create:it-1','b','router_item','it-1','dup',router.now_rfc3339(),router.now_rfc3339())
  ON CONFLICT DO NOTHING;
SELECT count(*) FROM wake_events WHERE source_id='it-1' AND event_key='item:create:it-1';
SQL
)
[ "$got" = 1 ] || { echo "FAIL: item insert did not emit exactly one wake event (got $got)"; exit 1; }

# Claim acks the leased wake event (ack_wake_on_item_claim).
got=$(PGUSER=router_service psqlq -d "$DB" <<'SQL'
SET search_path = router;
INSERT INTO items(id,from_agent,to_agent,title,opened) VALUES('it-2','a','b','t','2026-01-01T00:00:00Z');
UPDATE wake_events SET status='leased' WHERE source_id='it-2';
UPDATE items SET status='claimed',lease_token='tok',lease_expires='2099-01-01T00:00:00Z' WHERE id='it-2';
SELECT status||':'||ack_ref FROM wake_events WHERE source_id='it-2';
SQL
)
[ "$got" = "acked:router-lease:it-2:tok" ] || { echo "FAIL: claim did not ack the wake event (got '$got')"; exit 1; }

# Least privilege: the service role cannot run DDL in the router schema.
if PGUSER=router_service psql -X -qtA -d "$DB" -c "CREATE TABLE router.should_fail(x int);" >/dev/null 2>&1; then
  echo "FAIL: router_service was able to CREATE TABLE — least privilege is not enforced"; exit 1
fi

echo "OK: pg schema applies as router_migrator; $tables tables, $trigger_names triggers, $partial partial indexes, version $version; wake trigger + claim ack behave; router_service is DML-only."
