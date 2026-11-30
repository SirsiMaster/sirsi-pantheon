#!/usr/bin/env bash
# Isolated causal check: BASE_SCHEMA must be the actual v30 schema SQL file.
set -euo pipefail
: "${BASE_SCHEMA:?set BASE_SCHEMA to the v30 schema SQL file}"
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
LC_ALL=C "$PGBIN/initdb" -D "$T/data" -U postgres -A trust --no-locale >"$T/init.log"
"$PGBIN/pg_ctl" -D "$T/data" -o "-p 55579 -k $T/socket -c listen_addresses=''" -l "$T/pg.log" start -s
export PGHOST="$T/socket" PGPORT=55579 PGUSER=postgres PGDATABASE=router
q() { "$PGBIN/psql" -X -qtA -v ON_ERROR_STOP=1 -c "$1"; }
"$PGBIN/createdb" router
"$PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -f "$ROOT/internal/routerstore/pg/roles.sql" >/dev/null
q 'ALTER DATABASE router OWNER TO router_migrator' >/dev/null
# Two first creators, one of which does not use the preflight protocol.
# Its v33 namespace remains uncommitted while our preflight starts.
"$PGBIN/createdb" -O router_migrator router_empty
PGDATABASE=router_empty PGUSER=router_migrator PGAPPNAME=future-first-creator "$PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -c "BEGIN; CREATE SCHEMA router; CREATE TABLE router.schema_version(singleton boolean PRIMARY KEY DEFAULT true,version integer NOT NULL,applied_at text NOT NULL); INSERT INTO router.schema_version(version,applied_at) VALUES(33,'fixture'); SELECT pg_sleep(2); COMMIT;" >"$T/empty-writer.log" 2>&1 &
firstwriter=$!
ready=0
for _ in $(seq 1 100); do
 if [ "$(q "SELECT count(*) FROM pg_stat_activity WHERE application_name='future-first-creator' AND wait_event='PgSleep'")" = 1 ]; then ready=1; break; fi
 sleep 0.05
done
[ "$ready" = 1 ] || { echo 'FAIL first creator did not reach uncommitted namespace'; exit 1; }
if PGDATABASE=router_empty PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/scripts/router-service/schema-v32-preflight.sql" >"$T/empty-preflight.log" 2>&1; then echo 'FAIL preflight accepted concurrent first creator'; exit 1; fi
wait "$firstwriter"
[ "$(PGDATABASE=router_empty q 'SELECT version FROM router.schema_version')" = 33 ] && [ "$(PGDATABASE=router_empty q "SELECT count(*) FROM information_schema.tables WHERE table_schema='router' AND table_name='tasks'")" = 0 ] || { echo 'FAIL first-creator race changed future schema'; exit 1; }
echo 'PASS concurrent first creator wins at v33 without v32 DDL'
# Reverse the interleaving: our complete v32 transaction owns the new
# namespace before a competing non-cooperating first creator tries to create it.
"$PGBIN/createdb" -O router_migrator router_ours
{ cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/schema.sql" "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql"; echo 'SELECT pg_sleep(2);'; } >"$T/first-v32.sql"
PGDATABASE=router_ours PGUSER=router_migrator PGAPPNAME=v32-first-creator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/first-v32.sql" >"$T/ours-writer.log" 2>&1 &
ourswriter=$!
ready=0
for _ in $(seq 1 100); do
 if [ "$(q "SELECT count(*) FROM pg_stat_activity WHERE application_name='v32-first-creator' AND wait_event='PgSleep'")" = 1 ]; then ready=1; break; fi
 sleep 0.05
done
[ "$ready" = 1 ] || { echo 'FAIL v32 first creator did not reach uncommitted namespace'; cat "$T/ours-writer.log"; exit 1; }
if PGDATABASE=router_ours PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -c 'CREATE SCHEMA router' >"$T/second-creator.log" 2>&1; then echo 'FAIL competing first creator succeeded'; exit 1; fi
wait "$ourswriter"
[ "$(PGDATABASE=router_ours q 'SELECT version FROM router.schema_version')" = 32 ] || { echo 'FAIL v32 first creation did not commit'; exit 1; }
echo 'PASS v32 first creator excludes competing namespace creation'
PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$BASE_SCHEMA" >"$T/base.log"
[ "$(q 'SELECT version FROM router.schema_version')" = 30 ] || { echo 'FAIL fixture is not v30'; exit 1; }
q "INSERT INTO router.state(key,value) VALUES ('fixture:before','preserved')" >/dev/null
# A concurrent version writer holds the row until v33 commits. The preflight
# must wait, then reject v33 rather than validating the previous snapshot.
PGAPPNAME=schema-race-fixture "$PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -c "BEGIN; UPDATE router.schema_version SET version=33; SELECT pg_sleep(2); COMMIT;" >"$T/race-writer.log" 2>&1 &
writer=$!
ready=0
for _ in $(seq 1 100); do
 if [ "$(q "SELECT count(*) FROM pg_stat_activity WHERE application_name='schema-race-fixture' AND wait_event='PgSleep'")" = 1 ]; then ready=1; break; fi
 sleep 0.05
done
[ "$ready" = 1 ] || { echo 'FAIL concurrent writer did not reach locked state'; exit 1; }
if PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/scripts/router-service/schema-v32-preflight.sql" >"$T/race-preflight.log" 2>&1; then echo 'FAIL preflight accepted concurrent v33'; exit 1; fi
wait "$writer"
[ "$(q 'SELECT version FROM router.schema_version')" = 33 ] || { echo 'FAIL concurrent v33 did not commit'; exit 1; }
q 'UPDATE router.schema_version SET version=30' >/dev/null
echo 'PASS concurrent v33 writer is serialized and refused'
# An unsupported future version must be refused before any v32 DDL.
q 'UPDATE router.schema_version SET version=33' >/dev/null
cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/schema.sql" "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql" >"$T/upgrade.sql"
if PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/upgrade.sql" >"$T/v33.log" 2>&1; then echo 'FAIL v33 was accepted'; exit 1; fi
[ "$(q 'SELECT version FROM router.schema_version')" = 33 ] && [ "$(q "SELECT count(*) FROM information_schema.columns WHERE table_schema='router' AND table_name='tasks' AND column_name='row_identity'")" = 0 ] || { echo 'FAIL v33 refusal left v32 DDL'; exit 1; }
echo 'PASS v33 refused before v32 DDL'
q 'UPDATE router.schema_version SET version=30' >/dev/null
# A safety assertion failure must roll back the whole v30->v32 transaction.
{ cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/schema.sql"; echo 'GRANT CREATE ON SCHEMA router TO router_service;'; cat "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql"; } >"$T/unsafe.sql"
if PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/unsafe.sql" >"$T/unsafe.log" 2>&1; then echo 'FAIL unsafe bundle committed'; exit 1; fi
[ "$(q 'SELECT version FROM router.schema_version')" = 30 ] && [ "$(q "SELECT count(*) FROM information_schema.columns WHERE table_schema='router' AND table_name='tasks' AND column_name='row_identity'")" = 0 ] && [ "$(q "SELECT value FROM router.state WHERE key='fixture:before'")" = preserved ] || { echo 'FAIL assertion failure was not rolled back'; exit 1; }
echo 'PASS in-transaction safety assertion rolls back upgrade'
PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/upgrade.sql" >"$T/upgrade.log"
[ "$(q 'SELECT version FROM router.schema_version')" = 32 ] && [ "$(q "SELECT value FROM router.state WHERE key='fixture:before'")" = preserved ] || { echo 'FAIL v32 did not commit preserving row'; exit 1; }
tables=$(q "SELECT count(*) FROM information_schema.tables WHERE table_schema='router' AND table_type='BASE TABLE'")
triggers=$(q "SELECT count(DISTINCT trigger_name) FROM information_schema.triggers WHERE trigger_schema='router'")
partial=$(q "SELECT count(*) FROM pg_indexes WHERE schemaname='router' AND indexdef LIKE '%WHERE%'")
version=$(q 'SELECT version FROM router.schema_version')
# Exact old post-commit assertion from apply-schema-job.sh: negative control.
if [ "$tables" = 20 ] && [ "$triggers" = 12 ] && [ "$partial" -ge 5 ] && [ "$version" = 30 ]; then
  echo 'FAIL old assertion unexpectedly accepted v32'; exit 1
fi
[ "$(q 'SELECT version FROM router.schema_version')" = 32 ] || { echo 'FAIL old rejection rolled back successful commit'; exit 1; }
echo "PASS old assertion rejects committed v32: tables=$tables triggers=$triggers partial=$partial version=$version"
. "$ROOT/scripts/router-service/schema-v32-assert.sh"
verify_schema_v32
q 'ALTER TABLE router.tasks DISABLE TRIGGER tasks_identity_guard' >/dev/null
if verify_schema_v32 >"$T/disabled.log" 2>&1; then echo 'FAIL disabled required trigger accepted'; exit 1; fi
q 'ALTER TABLE router.tasks ENABLE TRIGGER tasks_identity_guard' >/dev/null
for trigger in tasks_reject_moved_blocker_delete receipt_generation_task_change; do
 q "ALTER TABLE router.tasks DISABLE TRIGGER $trigger" >/dev/null
 if verify_schema_v32 >"$T/$trigger.log" 2>&1; then echo "FAIL disabled $trigger accepted"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-$trigger.log" 2>&1; then echo "FAIL transaction invariant accepted disabled $trigger"; exit 1; fi
 q "ALTER TABLE router.tasks ENABLE TRIGGER $trigger" >/dev/null
done
q 'CREATE ROLE fixture_reader NOLOGIN INHERIT' >/dev/null
q 'GRANT router_reader TO fixture_reader' >/dev/null
for sig in 'router.refresh_bound_receipt_v2(text,text,text,text,text,text,text)' 'router.complete_task_with_bound_receipt(text,text,text,text,text,text,boolean)'; do
 q "GRANT EXECUTE ON FUNCTION $sig TO router_reader" >/dev/null
 [ "$(q "SELECT has_function_privilege('fixture_reader','$sig','EXECUTE')")" = t ] || { echo 'FAIL inherited reader fixture'; exit 1; }
 if verify_schema_v32 >"$T/named-reader.log" 2>&1; then echo "FAIL named reader execute accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-reader.log" 2>&1; then echo "FAIL transaction invariant accepted named reader execute"; exit 1; fi
 q "REVOKE EXECUTE ON FUNCTION $sig FROM router_reader" >/dev/null
 q "GRANT EXECUTE ON FUNCTION $sig TO PUBLIC" >/dev/null
 if verify_schema_v32 >"$T/public.log" 2>&1; then echo "FAIL PUBLIC execute accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-public.log" 2>&1; then echo "FAIL transaction invariant accepted PUBLIC execute"; exit 1; fi
 q "REVOKE EXECUTE ON FUNCTION $sig FROM PUBLIC" >/dev/null
 q "ALTER FUNCTION $sig SECURITY INVOKER" >/dev/null
 if verify_schema_v32 >"$T/invoker.log" 2>&1; then echo "FAIL SECURITY INVOKER accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-invoker.log" 2>&1; then echo "FAIL transaction invariant accepted SECURITY INVOKER"; exit 1; fi
 q "ALTER FUNCTION $sig SECURITY DEFINER" >/dev/null
 q "REVOKE EXECUTE ON FUNCTION $sig FROM router_service" >/dev/null
 if verify_schema_v32 >"$T/service-execute.log" 2>&1; then echo "FAIL missing service execute accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-service-execute.log" 2>&1; then echo "FAIL transaction invariant accepted missing service execute"; exit 1; fi
 q "GRANT EXECUTE ON FUNCTION $sig TO router_service" >/dev/null
 q "ALTER FUNCTION $sig SET search_path = public" >/dev/null
 if verify_schema_v32 >"$T/searchpath.log" 2>&1; then echo "FAIL unsafe search_path accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-searchpath.log" 2>&1; then echo "FAIL transaction invariant accepted unsafe search_path"; exit 1; fi
 q "ALTER FUNCTION $sig SET search_path = pg_catalog,router" >/dev/null
 q "ALTER FUNCTION $sig OWNER TO postgres" >/dev/null
 if verify_schema_v32 >"$T/owner.log" 2>&1; then echo "FAIL wrong function owner accepted: $sig"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-owner.log" 2>&1; then echo "FAIL transaction invariant accepted wrong owner"; exit 1; fi
 q "ALTER FUNCTION $sig OWNER TO router_migrator" >/dev/null
done
q 'REVOKE router_reader FROM fixture_reader' >/dev/null
q 'DROP ROLE fixture_reader' >/dev/null
# PostgreSQL 16 NOINHERIT + SET TRUE must be rejected even though ordinary
# inherited EXECUTE is false. Exercise both service and migrator identities.
q 'CREATE ROLE fixture_noinherit NOLOGIN NOINHERIT' >/dev/null
for trusted in router_service router_migrator pg_write_all_data; do
 q "GRANT $trusted TO fixture_noinherit WITH INHERIT FALSE, SET TRUE" >/dev/null
 [ "$(q "SELECT has_function_privilege('fixture_noinherit','router.refresh_bound_receipt_v2(text,text,text,text,text,text,text)','EXECUTE')")" = f ] || { echo 'FAIL NOINHERIT fixture inherits EXECUTE'; exit 1; }
 [ "$(q "SELECT pg_has_role('fixture_noinherit','$trusted','SET')")" = t ] || { echo 'FAIL NOINHERIT fixture cannot SET ROLE'; exit 1; }
 [ "$(q "SET SESSION AUTHORIZATION fixture_noinherit; SET ROLE $trusted; SELECT current_user")" = "$trusted" ] || { echo 'FAIL SET ROLE positive control'; exit 1; }
 if verify_schema_v32 >"$T/noinherit-$trusted.log" 2>&1; then echo "FAIL NOINHERIT SET ROLE into $trusted accepted"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-noinherit-$trusted.log" 2>&1; then echo "FAIL transaction invariant accepted NOINHERIT into $trusted"; exit 1; fi
 q "REVOKE $trusted FROM fixture_noinherit" >/dev/null
done
# Even a membership currently disabling both SET and inheritance is rejected;
# it may be administratively enabled later. Also cover a transitive SET chain.
q 'GRANT router_service TO fixture_noinherit WITH INHERIT FALSE, SET FALSE' >/dev/null
[ "$(q "SELECT pg_has_role('fixture_noinherit','router_service','SET')")" = f ] || { echo 'FAIL disabled-SET fixture'; exit 1; }
if verify_schema_v32 >"$T/no-set.log" 2>&1; then echo 'FAIL disabled-SET trusted membership accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-no-set.log" 2>&1; then echo 'FAIL invariant accepted disabled-SET trusted membership'; exit 1; fi
q 'REVOKE router_service FROM fixture_noinherit' >/dev/null
q 'CREATE ROLE fixture_intermediate NOLOGIN NOINHERIT' >/dev/null
q 'GRANT router_service TO fixture_intermediate WITH INHERIT FALSE, SET TRUE' >/dev/null
q 'GRANT fixture_intermediate TO fixture_noinherit WITH INHERIT FALSE, SET TRUE' >/dev/null
[ "$(q "SELECT pg_has_role('fixture_noinherit','router_service','SET')")" = t ] || { echo 'FAIL transitive SET ROLE fixture'; exit 1; }
if verify_schema_v32 >"$T/transitive-set.log" 2>&1; then echo 'FAIL transitive SET ROLE accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-transitive-set.log" 2>&1; then echo 'FAIL invariant accepted transitive SET ROLE'; exit 1; fi
q 'REVOKE fixture_intermediate FROM fixture_noinherit' >/dev/null
q 'REVOKE router_service FROM fixture_intermediate' >/dev/null
q 'DROP ROLE fixture_intermediate' >/dev/null
q 'DROP ROLE fixture_noinherit' >/dev/null
echo 'PASS disabled-SET and transitive trusted-role membership rejected'
echo 'PASS NOINHERIT principals that can SET ROLE into trusted and predefined writer roles are rejected'
echo 'PASS both triggers and receipt owner/definer/PUBLIC/named inherited reader negative controls'
q 'GRANT CREATE ON SCHEMA router TO router_service' >/dev/null
if verify_schema_v32 >"$T/priv.log" 2>&1; then echo 'FAIL elevated service privilege accepted'; exit 1; fi
q 'REVOKE CREATE ON SCHEMA router FROM router_service' >/dev/null
q 'REVOKE SELECT ON router.tasks FROM router_service' >/dev/null
if verify_schema_v32 >"$T/dml.log" 2>&1; then echo 'FAIL missing required service SELECT accepted'; exit 1; fi
q 'GRANT SELECT ON router.tasks TO router_service' >/dev/null
q 'GRANT UPDATE ON router.task_transfer_custody TO router_service' >/dev/null
if verify_schema_v32 >"$T/protected.log" 2>&1; then echo 'FAIL writable custody accepted'; exit 1; fi
q 'REVOKE UPDATE ON router.task_transfer_custody FROM router_service' >/dev/null
# Negative control: the previous v32 schema replay REVOKEs ordinary DML but
# leaves an explicit TRUNCATE grant on an existing protected table untouched.
q 'GRANT TRUNCATE ON router.task_transfer_custody TO router_service' >/dev/null
PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/internal/routerstore/pg/schema.sql" >"$T/truncate-replay.log"
[ "$(q "SELECT has_table_privilege('router_service','router.task_transfer_custody','TRUNCATE')")" = t ] || { echo 'FAIL old schema did not retain explicit TRUNCATE'; exit 1; }
# Real destructive operation, rolled back inside this disposable fixture.
q 'BEGIN; SET ROLE router_service; TRUNCATE router.task_transfer_custody; ROLLBACK' >/dev/null
[ "$(q "SELECT count(*) FROM unnest(ARRAY['INSERT','UPDATE','DELETE']) p WHERE has_table_privilege('router_service','router.task_transfer_custody',p)")" = 0 ] || { echo 'FAIL old DML-only predicate did not pass'; exit 1; }
if verify_schema_v32 >"$T/truncate.log" 2>&1; then echo 'FAIL retained service TRUNCATE accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-truncate.log" 2>&1; then echo 'FAIL transaction invariant accepted retained TRUNCATE'; exit 1; fi
PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" >"$T/repair.log"
[ "$(q "SELECT has_table_privilege('router_service','router.task_transfer_custody','TRUNCATE')")" = f ] || { echo 'FAIL explicit TRUNCATE repair'; exit 1; }
if q 'BEGIN; SET ROLE router_service; TRUNCATE router.task_transfer_custody; ROLLBACK' >"$T/truncate-denied.log" 2>&1; then echo 'FAIL repaired service can still TRUNCATE'; exit 1; fi
echo 'PASS v32 replay preserved old TRUNCATE; new gate rejected and repair revoked it'
# The real ordered schema bundle must repair known excess grants atomically.
q 'GRANT TRUNCATE ON router.task_transfer_custody TO router_service,PUBLIC' >/dev/null
PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/upgrade.sql" >"$T/atomic-repair.log"
[ "$(q "SELECT has_table_privilege('router_service','router.task_transfer_custody','TRUNCATE')")" = f ] && [ "$(q "SELECT count(*) FROM aclexplode((SELECT relacl FROM pg_class WHERE oid='router.task_transfer_custody'::regclass)) a WHERE a.grantee=0 AND a.privilege_type='TRUNCATE'")" = 0 ] || { echo 'FAIL ordered bundle did not atomically revoke service/PUBLIC TRUNCATE'; exit 1; }
# Check every other PostgreSQL 16 non-read table privilege on every protected
# table, as effective privileges of service. Assertions run post-commit and in
# the transaction invariant. Named third-party destructive access also fails.
for table in task_transfer_custody task_transfer_legacy_audit task_transfer_lane_guard receipt_check_generation receipt_check_epoch; do
 for priv in INSERT UPDATE DELETE TRUNCATE REFERENCES TRIGGER; do
  q "GRANT $priv ON router.$table TO router_service" >/dev/null
  if verify_schema_v32 >"$T/table-priv.log" 2>&1; then echo "FAIL $priv on $table accepted"; exit 1; fi
  if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-table-priv.log" 2>&1; then echo "FAIL transaction invariant accepted $priv on $table"; exit 1; fi
  q "REVOKE $priv ON router.$table FROM router_service" >/dev/null
 done
done
q 'GRANT TRUNCATE ON router.task_transfer_custody TO router_reader' >/dev/null
if verify_schema_v32 >"$T/named-truncate.log" 2>&1; then echo 'FAIL named-reader TRUNCATE accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-named-truncate.log" 2>&1; then echo 'FAIL invariant accepted named-reader TRUNCATE'; exit 1; fi
# Named third-party grants are not silently revoked by the migration; they
# cause the transaction to fail and the original state remains observable.
if PGUSER=router_migrator PGOPTIONS='-c client_min_messages=warning' "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$T/upgrade.sql" >"$T/named-bundle.log" 2>&1; then echo 'FAIL bundle silently accepted named-reader TRUNCATE'; exit 1; fi
[ "$(q "SELECT has_table_privilege('router_reader','router.task_transfer_custody','TRUNCATE')")" = t ] && [ "$(q 'SELECT version FROM router.schema_version')" = 32 ] || { echo 'FAIL named grant or version changed despite rollback'; exit 1; }
echo 'PASS named destructive grant blocks schema replay and remains intact'
q 'REVOKE TRUNCATE ON router.task_transfer_custody FROM router_reader' >/dev/null
q 'GRANT TRUNCATE ON router.task_transfer_custody TO PUBLIC' >/dev/null
if verify_schema_v32 >"$T/public-truncate.log" 2>&1; then echo 'FAIL PUBLIC TRUNCATE accepted'; exit 1; fi
if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-public-truncate.log" 2>&1; then echo 'FAIL invariant accepted PUBLIC TRUNCATE'; exit 1; fi
PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" >"$T/public-repair.log"
for priv in INSERT UPDATE DELETE TRUNCATE REFERENCES TRIGGER; do
 q "GRANT $priv ON router.task_transfer_custody TO PUBLIC" >/dev/null
 if verify_schema_v32 >"$T/public-priv.log" 2>&1; then echo "FAIL PUBLIC $priv accepted"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-public-priv.log" 2>&1; then echo "FAIL invariant accepted PUBLIC $priv"; exit 1; fi
 PGUSER=router_migrator "$PGBIN/psql" -X -q -1 -v ON_ERROR_STOP=1 -f "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" >"$T/public-priv-repair.log"
 if [ "$(q "SELECT count(*) FROM aclexplode((SELECT relacl FROM pg_class WHERE oid='router.task_transfer_custody'::regclass)) a WHERE a.grantee=0 AND a.privilege_type='$priv'")" != 0 ]; then echo "FAIL repair retained PUBLIC $priv"; exit 1; fi
done
for priv in REFERENCES TRIGGER; do
 q "GRANT $priv ON router.task_transfer_custody TO router_reader" >/dev/null
 if verify_schema_v32 >"$T/named-priv.log" 2>&1; then echo "FAIL named $priv accepted"; exit 1; fi
 if q "$(cat "$ROOT/scripts/router-service/schema-v32-invariants.sql")" >"$T/invariant-named-priv.log" 2>&1; then echo "FAIL invariant accepted named $priv"; exit 1; fi
 q "REVOKE $priv ON router.task_transfer_custody FROM router_reader" >/dev/null
done
echo 'PASS PUBLIC six non-read privileges repaired and named REFERENCES/TRIGGER rejected'
echo 'PASS six non-read privileges on five protected tables and named-reader TRUNCATE rejected'
verify_schema_v32
# Extract the exact embedded job payload and expand it as the job script does;
# parse with /bin/sh and prove the shared verifier was not mangled by expansion.
SCRIPT=$(sed -n "/^read -r -d '' SCRIPT <<'SH'/,/^SH$/p" "$ROOT/scripts/router-service/apply-schema-job.sh" | sed '1d;$d')
SCHEMA_V32_ASSERT=$(cat "$ROOT/scripts/router-service/schema-v32-assert.sh")
SCRIPT=${SCRIPT//__SCHEMA_V32_ASSERT__/$SCHEMA_V32_ASSERT}
SCRIPT=${SCRIPT//CONN/fixture}
printf '%s\n' "$SCRIPT" >"$T/job.sh"
/bin/sh -n "$T/job.sh"
[ "$(grep -c '^verify_schema_v32$' "$T/job.sh")" = 1 ] || { echo 'FAIL verifier absent from job payload'; exit 1; }
# Run the real embedded shell against the disposable database. Its only shim
# remaps the Cloud SQL socket and mounted bundle to this fixture's paths.
printf '%s\n' "$SCRIPT" | sed -n '/^# Shared post-commit/,/^}$/p' | cmp -s "$ROOT/scripts/router-service/schema-v32-assert.sh" - || { echo 'FAIL job verifier expansion drift'; exit 1; }
q 'CREATE ROLE cloudsqlsuperuser' >/dev/null
q 'ALTER ROLE router_migrator CREATEDB CREATEROLE' >/dev/null
q 'GRANT cloudsqlsuperuser TO router_migrator WITH ADMIN OPTION, INHERIT FALSE, SET FALSE' >/dev/null
q 'GRANT router_service TO router_migrator WITH ADMIN OPTION, INHERIT FALSE, SET FALSE' >/dev/null
cat "$ROOT/scripts/router-service/schema-v32-preflight.sql" "$ROOT/internal/routerstore/pg/roles.sql" "$ROOT/internal/routerstore/pg/schema.sql" >"$T/apply.sql"
printf '%s\n' 'REVOKE cloudsqlsuperuser FROM router_service;' >>"$T/apply.sql"
cat "$ROOT/scripts/router-service/schema-v32-privilege-repair.sql" "$ROOT/scripts/router-service/schema-v32-invariants.sql" >>"$T/apply.sql"
mkdir "$T/bin"
cat >"$T/bin/psql" <<'SHIM'
#!/usr/bin/env bash
set -euo pipefail
args=()
while [ "$#" -gt 0 ]; do
 case "$1" in
   -h) args+=("-h" "$TEST_SOCKET"); shift 2 ;;
   -f) args+=("-f" "$TEST_BUNDLE"); shift 2 ;;
   *) args+=("$1"); shift ;;
 esac
done
exec "$REAL_PSQL" -X "${args[@]}"
SHIM
chmod +x "$T/bin/psql"
PGOPTIONS='-c client_min_messages=warning' PATH="$T/bin:$PATH" TEST_SOCKET="$T/socket" TEST_BUNDLE="$T/apply.sql" REAL_PSQL="$PGBIN/psql" SVCPW=fixture /bin/sh "$T/job.sh" >"$T/job.out"
grep -q 'OK v32 schema objects and router_service privileges' "$T/job.out"
grep -q 'OK router_service is DML-only' "$T/job.out"
# Exercise the actual mounted job bundle at v33. The invoker marker would be
# overwritten if any v32 CREATE OR REPLACE FUNCTION ran before refusal.
q 'UPDATE router.schema_version SET version=33' >/dev/null
q 'ALTER FUNCTION router.refresh_bound_receipt_v2(text,text,text,text,text,text,text) SECURITY INVOKER' >/dev/null
if PGOPTIONS='-c client_min_messages=warning' PATH="$T/bin:$PATH" TEST_SOCKET="$T/socket" TEST_BUNDLE="$T/apply.sql" REAL_PSQL="$PGBIN/psql" SVCPW=fixture /bin/sh "$T/job.sh" >"$T/job-v33.out" 2>"$T/job-v33.err"; then echo 'FAIL actual job accepted v33'; exit 1; fi
[ "$(q 'SELECT version FROM router.schema_version')" = 33 ] && [ "$(q "SELECT prosecdef FROM pg_proc WHERE oid='router.refresh_bound_receipt_v2(text,text,text,text,text,text,text)'::regprocedure")" = f ] || { echo 'FAIL v33 actual job executed v32 DDL'; exit 1; }
q 'UPDATE router.schema_version SET version=32' >/dev/null
q 'ALTER FUNCTION router.refresh_bound_receipt_v2(text,text,text,text,text,text,text) SECURITY DEFINER' >/dev/null
echo 'PASS actual mounted bundle refuses v33 before role/schema DDL'
echo 'PASS committed v32, old assertion failure, corrected state/role checks, negative controls and real job payload'
