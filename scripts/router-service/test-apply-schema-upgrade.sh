#!/usr/bin/env bash
# test-apply-schema-upgrade.sh — prove pg/schema.sql upgrades an EXISTING, populated
# ledger in place, exactly as apply-schema-job.sh applies it (one psql transaction,
# ON_ERROR_STOP, as router_migrator). SSA 2026-09-10, PR #724 P1.
#
# CLAIM: on a base-version database (the previous schema.sql in history) with rows in every touched table
#   1. a bundle that fails part-way leaves the database byte-for-byte at the base version
#      (no version row change, no new column);
#   2. the real bundle lands the target version with sessions.thread_id and every row intact;
#   3. applying the real bundle again is a no-op that still reports the target version.
#
# Needs pg_ctl/initdb/psql on PATH (brew postgresql@16). Runs a throwaway
# cluster in a temp dir on a random port; nothing touches any real database.
set -euo pipefail
export LC_ALL=C   # macOS: the postmaster "becomes multithreaded" under a Unicode locale
ROOT="$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
ver() { grep -oE 'VALUES \(([0-9]+), router.now_rfc3339' "$1" | grep -oE '[0-9]+' | head -1; }
# The schema the live ledger already has: the newest schema.sql revision whose
# version is LOWER than the working tree's (a branch may touch schema.sql more
# than once at the same version, so "previous commit" is not enough). Override
# with BASE=<rev>.
VT_NOW=$(ver "$ROOT/internal/routerstore/pg/schema.sql")
BASE="${BASE:-$(
  for rev in $(git -C "$ROOT" log --format=%H -- internal/routerstore/pg/schema.sql); do
    v=$(git -C "$ROOT" show "$rev:internal/routerstore/pg/schema.sql" 2>/dev/null | grep -oE 'VALUES \(([0-9]+), router.now_rfc3339' | grep -oE '[0-9]+' | head -1)
    if [ -n "$v" ] && [ "$v" -lt "$VT_NOW" ]; then echo "$rev"; break; fi
  done)}"
[ -n "$BASE" ] || { echo "FAIL: no earlier-version schema.sql revision found to upgrade from"; exit 1; }
PGBIN="${PGBIN:-$(dirname "$(command -v pg_ctl)")}"
T="$(mktemp -d)"; PORT=$((20000 + RANDOM % 20000))
cleanup() { "$PGBIN/pg_ctl" -D "$T/data" stop -m immediate -s >/dev/null 2>&1 || true; rm -rf "$T"; }
trap cleanup EXIT
"$PGBIN/initdb" -D "$T/data" -U postgres -A trust >/dev/null
"$PGBIN/pg_ctl" -D "$T/data" -o "-p $PORT -k $T -c listen_addresses=''" -l "$T/pg.log" start -s
export PGHOST="$T" PGPORT="$PORT" PGUSER=postgres PGDATABASE=router
q() { PGOPTIONS='-c search_path=router' psql -qtA -v ON_ERROR_STOP=1 -c "$1"; }   # the service sets search_path=router on its DSN
apply() { PGOPTIONS='-c client_min_messages=warning' psql -1 -q -v ON_ERROR_STOP=1 -U router_migrator -f "$1"; }   # exactly apply-schema-job.sh
psql -qtA -v ON_ERROR_STOP=1 -d postgres -c 'CREATE DATABASE router' >/dev/null
psql -q -v ON_ERROR_STOP=1 -f "$ROOT/internal/routerstore/pg/roles.sql" >/dev/null
q 'ALTER DATABASE router OWNER TO router_migrator' >/dev/null

echo "== 0. the ledger as deployed: $BASE schema, populated"
git -C "$ROOT" show "$BASE:internal/routerstore/pg/schema.sql" > "$T/base.sql"
VB=$(ver "$T/base.sql"); VT=$(ver "$ROOT/internal/routerstore/pg/schema.sql")
[ "$VB" -lt "$VT" ] || { echo "FAIL base $BASE is v$VB, target is v$VT — nothing to upgrade"; exit 1; }
echo "   base ${BASE:0:8} = v$VB → target v$VT"
apply "$T/base.sql" >/dev/null
q "INSERT INTO router.items(id,from_agent,to_agent,title) VALUES ('it-1','a','b','t')" >/dev/null
q "INSERT INTO router.threads(thread_id,agent,status,last_seen_at,payload) VALUES ('thr-1','a','active','2026-09-10T00:00:00Z','{}')" >/dev/null
q "INSERT INTO router.sessions(session_id,secret,host,agent,runtime_hash,created,last_seen) VALUES ('s-1','sec','m1','a','h','2026-09-10T00:00:00Z','2026-09-10T00:00:00Z')" >/dev/null
q "INSERT INTO router.tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES ('a','task-a','original A','blocked','self','2026-09-10T00:00:00Z','2026-09-10T00:00:00Z'),('b','task-b','original B','blocked','self','2026-09-10T00:00:00Z','2026-09-10T00:00:00Z')" >/dev/null
q "INSERT INTO router.task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES ('2026-09-10T00:00:00Z','task-b','b','alias-transfer','','','','transferred','legacy synthetic audit')" >/dev/null
q "INSERT INTO router.task_lease_log(ts,task_id,agent,op,session_id,thread_id,host,verdict,reason) VALUES ('2026-09-10T00:00:01Z','task-b','b','alias-transfer','','','','transferred','{\"from_agent\":\"old\",\"from_task_id\":\"task-b\",\"to_agent\":\"b\",\"to_task_id\":\"task-b\"}')" >/dev/null
v0=$(q 'SELECT version FROM router.schema_version'); [ "$v0" = "$VB" ] || { echo "FAIL base version $v0"; exit 1; }
col() { q "SELECT count(*) FROM information_schema.columns WHERE table_schema='router' AND table_name='sessions' AND column_name='thread_id'"; }
[ "$VB" -ge 19 ] || [ "$(col)" = 0 ] || { echo "FAIL base already has thread_id"; exit 1; }
snap() { q "SELECT (SELECT count(*) FROM router.items)||'/'||(SELECT count(*) FROM router.threads)||'/'||(SELECT count(*) FROM router.sessions)||'/'||(SELECT count(*) FROM information_schema.columns WHERE table_schema='router')||'/'||(SELECT count(DISTINCT trigger_name) FROM information_schema.triggers WHERE trigger_schema='router')"; }
s0=$(snap); echo "   v$VB rows/columns/triggers = $s0"

echo "== 1. a bundle that fails part-way rolls back completely"
{ cat "$ROOT/internal/routerstore/pg/schema.sql"; echo 'SELECT 1/0;'; } > "$T/broken.sql"
if apply "$T/broken.sql" 2>/dev/null; then echo "FAIL broken bundle applied"; exit 1; fi
[ "$(q 'SELECT version FROM router.schema_version')" = "$VB" ] || { echo "FAIL version published by a failed apply"; exit 1; }
[ "$VB" -ge 19 ] || [ "$(col)" = 0 ] || { echo "FAIL column survived a failed apply"; exit 1; }
[ "$(snap)" = "$s0" ] || { echo "FAIL shape changed after a failed apply: $(snap)"; exit 1; }
echo "   still v$VB, shape $s0"

echo "== 2. the real bundle upgrades in place"
apply "$ROOT/internal/routerstore/pg/schema.sql" >/dev/null
v1=$(q 'SELECT version FROM router.schema_version'); [ "$v1" = "$VT" ] || { echo "FAIL upgraded version $v1"; exit 1; }
[ "$(col)" = 1 ] || { echo "FAIL thread_id missing after upgrade"; exit 1; }
[ "$(q "SELECT count(*) FROM information_schema.columns WHERE table_schema='router' AND table_name='tasks' AND column_name='first_claimed_at'")" = 1 ] || { echo "FAIL tasks.first_claimed_at missing after upgrade"; exit 1; }
rows=$(q "SELECT (SELECT count(*) FROM router.items)||'/'||(SELECT count(*) FROM router.threads)||'/'||(SELECT count(*) FROM router.sessions)")
[ "$rows" = 1/1/1 ] || { echo "FAIL rows lost: $rows"; exit 1; }
[ "$(q "SELECT count(*) FROM information_schema.columns WHERE table_schema='router' AND table_name='sessions' AND column_name='token_id'")" = 1 ] || { echo "FAIL sessions.token_id missing after upgrade"; exit 1; }
[ "$(q "SELECT token_id FROM router.sessions WHERE session_id='s-1'")" = "" ] || { echo "FAIL legacy session token_id not blank"; exit 1; }
[ "$(q "SELECT thread_id FROM router.sessions WHERE session_id='s-1'")" = "" ] || { echo "FAIL legacy session thread_id not blank"; exit 1; }
[ "$(q "SELECT count(*) FROM information_schema.tables WHERE table_schema='router' AND table_name='lane_machine_pins'")" = 1 ] || { echo "FAIL lane_machine_pins missing after upgrade"; exit 1; }
[ "$(q "SELECT count(*) FROM router.lane_machine_pins")" = 0 ] || { echo "FAIL lane_machine_pins must start empty (no backfill)"; exit 1; }
if [ "$VT" -ge 31 ]; then
  [ "$(q "SELECT count(*) FROM router.tasks WHERE row_identity<>''")" = 2 ] || { echo "FAIL task identity backfill incomplete"; exit 1; }
  [ "$(q "SELECT count(DISTINCT row_identity) FROM router.tasks")" = 2 ] || { echo "FAIL task identities not unique"; exit 1; }
  identity_before=$(q "SELECT row_identity FROM router.tasks WHERE agent='a' AND task_id='task-a'")
  [ "$(q "SELECT count(*) FROM router.task_transfer_legacy_audit WHERE reason='legacy synthetic audit'")" = 1 ] || { echo "FAIL legacy transfer audit was not preserved"; exit 1; }
  [ "$(q "SELECT count(*) FROM router.task_retired_addresses WHERE agent='old' AND task_id='task-b'")" = 1 ] || { echo "FAIL legacy source address is not fenced"; exit 1; }
  if q "SET ROLE router_service; INSERT INTO router.tasks(agent,task_id,subject,status,responsible_party,created,updated) VALUES ('old','task-b','replacement','pending','self','2026-09-10T00:00:00Z','2026-09-10T00:00:00Z')" >/dev/null 2>&1; then echo "FAIL legacy source address was reused"; exit 1; fi
  if q "SET ROLE router_service; UPDATE router.tasks SET row_identity='forged' WHERE agent='a' AND task_id='task-a'" >/dev/null 2>&1; then echo "FAIL service changed a task identity"; exit 1; fi
fi
s1=$(snap); echo "   v$VT, thread_id present, rows/columns/triggers = $s1"

echo "== 3. applying again is a no-op"
apply "$ROOT/internal/routerstore/pg/schema.sql" >/dev/null
[ "$(q 'SELECT version FROM router.schema_version')" = "$VT" ] && [ "$(snap)" = "$s1" ] || { echo "FAIL re-apply changed shape"; exit 1; }
if [ "$VT" -ge 31 ]; then
  [ "$(q "SELECT row_identity FROM router.tasks WHERE agent='a' AND task_id='task-a'")" = "$identity_before" ] || { echo "FAIL re-apply changed a task identity"; exit 1; }
  [ "$(q "SELECT count(*) FROM router.task_transfer_legacy_audit WHERE reason='legacy synthetic audit'")" = 1 ] || { echo "FAIL re-apply duplicated a legacy audit"; exit 1; }
fi
echo "   v$VT, shape unchanged"
echo "PASS: v$VB populated → failed apply rolls back → v$VT upgrade in place → re-apply no-op"
