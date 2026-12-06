#!/usr/bin/env bash
set -euo pipefail
: "${BASE_SCHEMA:?set BASE_SCHEMA to the v30 schema file}"
ROOT=$(git rev-parse --show-toplevel)
PGBIN=${PGBIN:-$(dirname "$(command -v pg_ctl)")}
# Never let inherited libpq settings redirect fixture SQL to another server.
for name in $(compgen -e); do
  case "$name" in PG*) [[ "$name" == PGBIN ]] || unset "$name";; esac
done
T=$(mktemp -d /tmp/pantheon-schema-test.XXXXXXXX)
cleanup() { "$PGBIN/pg_ctl" -D "$T/data" stop -m fast -s >/dev/null 2>&1 || true; rm -rf "$T"; }
trap cleanup EXIT
mkdir "$T/socket"
LC_ALL=C "$PGBIN/initdb" -D "$T/data" -U fixture_root -A trust --no-locale >"$T/init.log"
"$PGBIN/pg_ctl" -D "$T/data" -o "-p 55580 -k $T/socket -c listen_addresses=''" -l "$T/pg.log" start -s
export PGHOST="$T/socket" PGPORT=55580 PGUSER=fixture_root PGDATABASE=postgres
q() { "$PGBIN/psql" -X -qtA -v ON_ERROR_STOP=1 -c "$1"; }
q 'CREATE ROLE cloudsqlsuperuser NOLOGIN' >/dev/null
q 'CREATE ROLE postgres LOGIN NOSUPERUSER CREATEROLE CREATEDB' >/dev/null
q 'GRANT cloudsqlsuperuser TO postgres' >/dev/null
# PostgreSQL 16 automatically grants the non-superuser creator admin-only membership.
PGUSER=postgres q 'CREATE ROLE router_migrator LOGIN CREATEROLE CREATEDB' >/dev/null
PGUSER=postgres q 'CREATE ROLE router_service LOGIN' >/dev/null
PGUSER=postgres q 'GRANT router_service TO router_migrator WITH ADMIN OPTION, INHERIT FALSE, SET FALSE' >/dev/null
"$PGBIN/createdb" -O router_migrator router
export PGDATABASE=router
q "SELECT roleid::regrole || ':' || admin_option || ':' || inherit_option || ':' || set_option FROM pg_auth_members WHERE member='postgres'::regrole AND roleid IN ('router_migrator'::regrole,'router_service'::regrole) ORDER BY 1"
[ "$(q "SELECT count(*) FROM pg_auth_members WHERE member='postgres'::regrole AND roleid IN ('router_migrator'::regrole,'router_service'::regrole) AND admin_option AND NOT inherit_option AND NOT set_option")" = 2 ] || { echo 'FAIL creator memberships differ from PostgreSQL 16'; exit 1; }
PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$BASE_SCHEMA" >"$T/base.log"
cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/schema.sql" "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql" >"$T/upgrade.sql"
if ! PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/upgrade.sql" >"$T/upgrade.log" 2>&1; then
 cat "$T/upgrade.log"; echo 'FAIL documented Cloud SQL postgres creator graph refused'; exit 1
fi
. "$ROOT/scripts/router-service/schema-v32-assert.sh"
verify_schema_v32
[ "$(q 'SELECT version FROM router.schema_version')" = 32 ] || exit 1
echo 'PASS v30 to v32 commits with documented postgres creator graph'
q 'CREATE ROLE unrelated_admin LOGIN NOSUPERUSER CREATEROLE CREATEDB' >/dev/null
q 'GRANT cloudsqlsuperuser TO unrelated_admin' >/dev/null
q 'GRANT router_service TO unrelated_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE' >/dev/null
if verify_schema_v32 >"$T/unrelated.log" 2>&1; then echo 'FAIL other Cloud SQL user accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/unrelated-invariant.log" 2>&1; then echo 'FAIL other Cloud SQL user accepted transactionally'; exit 1; fi
q 'REVOKE router_service FROM unrelated_admin' >/dev/null
echo 'PASS unrelated Cloud SQL admin-only membership refused'
# Isolate the postgres executor check as well as running the full checks. The
# bridge itself is untrusted, so testing only the full gate would not prove
# that it evaluated postgres's indirect path.
python3 - "$ROOT/scripts/router-service/schema-v32-invariants.sql" "$T/postgres-receipt-check.sql" <<'PYTEST'
import pathlib, sys
source = pathlib.Path(sys.argv[1]).read_text()
start = source.index(" SELECT count(*) INTO n FROM unnest(ARRAY['router.refresh_bound_receipt_v2")
end = source.index(" IF n<>0 THEN RAISE EXCEPTION 'unsafe receipt function ownership, definer, search path or grants'; END IF;", start)
end += len(" IF n<>0 THEN RAISE EXCEPTION 'unsafe receipt function ownership, definer, search path or grants'; END IF;")
check = source[start:end]
old = "grantee.rolname NOT IN ('router_migrator','router_service') AND NOT grantee.rolsuper"
assert check.count(old) == 1
check = check.replace(old, "grantee.rolname='postgres' AND " + old)
pathlib.Path(sys.argv[2]).write_text('DO $$ DECLARE n integer; BEGIN\n' + check + '\nEND $$;\n')
PYTEST
q 'CREATE ROLE fixture_bridge NOLOGIN' >/dev/null
for target in router_service router_migrator; do
 for mode in SET INHERIT; do
  if [ "$mode" = SET ]; then
   q "GRANT $target TO fixture_bridge WITH INHERIT FALSE, SET TRUE" >/dev/null
   q 'GRANT fixture_bridge TO postgres WITH INHERIT FALSE, SET TRUE' >/dev/null
   expected_set=t; expected_usage=f
  else
   q "GRANT $target TO fixture_bridge WITH INHERIT TRUE, SET FALSE" >/dev/null
   q 'GRANT fixture_bridge TO postgres WITH INHERIT TRUE, SET FALSE' >/dev/null
   expected_set=f; expected_usage=t
  fi
  [ "$(q "SELECT pg_has_role('postgres','$target','SET')")" = "$expected_set" ] || { echo "FAIL $target indirect $mode SET oracle"; exit 1; }
  [ "$(q "SELECT pg_has_role('postgres','$target','USAGE')")" = "$expected_usage" ] || { echo "FAIL $target indirect $mode inheritance oracle"; exit 1; }
  [ "$(q "SELECT count(*) FROM pg_auth_members WHERE member='postgres'::regrole AND roleid='$target'::regrole AND admin_option AND NOT inherit_option AND NOT set_option")" = 1 ] || { echo 'FAIL original exempt edge changed'; exit 1; }
  if "$PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -f "$T/postgres-receipt-check.sql" >"$T/postgres-$target-$mode.log" 2>&1; then echo "FAIL postgres-specific invariant accepted indirect $mode to $target"; exit 1; fi
  if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/indirect-invariant.log" 2>&1; then echo "FAIL full invariant accepted indirect $mode to $target"; exit 1; fi
  if verify_schema_v32 >"$T/indirect-readback.log" 2>&1; then echo "FAIL readback accepted indirect $mode to $target"; exit 1; fi
  q 'REVOKE fixture_bridge FROM postgres' >/dev/null
  q "REVOKE $target FROM fixture_bridge" >/dev/null
  verify_schema_v32 >"$T/restored.log"
  echo "PASS postgres indirect $mode to $target rejected; original graph restored"
 done
done
q 'GRANT router_service TO postgres WITH ADMIN TRUE, INHERIT FALSE, SET TRUE' >/dev/null
if verify_schema_v32 >"$T/set.log" 2>&1; then echo 'FAIL postgres SET-enabled membership accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/set-invariant.log" 2>&1; then echo 'FAIL postgres SET-enabled membership accepted transactionally'; exit 1; fi
q 'GRANT router_service TO postgres WITH ADMIN TRUE, INHERIT FALSE, SET FALSE' >/dev/null
q 'REVOKE cloudsqlsuperuser FROM postgres' >/dev/null
if verify_schema_v32 >"$T/no-cloud.log" 2>&1; then echo 'FAIL postgres without Cloud SQL identity accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/no-cloud-invariant.log" 2>&1; then echo 'FAIL postgres without Cloud SQL identity accepted transactionally'; exit 1; fi
echo 'PASS postgres exception requires documented identity and admin-only edge'
