-- Run inside psql -1 BEFORE roles.sql or schema DDL; lock lasts through commit.
DO $$
DECLARE v integer;
BEGIN
  IF to_regclass('router.schema_version') IS NULL THEN
    IF to_regnamespace('router') IS NOT NULL THEN
      RAISE EXCEPTION 'router namespace exists without a version; refusing';
    END IF;
    -- Namespace creation is transactional and uses PostgreSQL's catalog
    -- uniqueness lock, also excluding non-cooperating first creators. If a
    -- concurrent creator wins, CREATE SCHEMA waits then fails closed.
    EXECUTE 'CREATE SCHEMA router';
  ELSE
    SELECT version INTO STRICT v FROM router.schema_version WHERE singleton FOR UPDATE;
    IF v NOT IN (30,31,32) THEN RAISE EXCEPTION 'unsupported router schema version %',v; END IF;
  END IF;
  -- Existing named destructive grants must be detected before schema.sql's
  -- reader reset can erase them. PUBLIC and router_service are the explicit
  -- repair targets; never silently remove a third party's prior grant.
  IF EXISTS (
    SELECT 1 FROM pg_class c JOIN pg_namespace ns ON ns.oid=c.relnamespace
    CROSS JOIN LATERAL aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) acl
    JOIN pg_roles grantee ON grantee.oid=acl.grantee
    WHERE ns.nspname='router' AND c.relname IN ('task_transfer_custody','task_transfer_legacy_audit','task_transfer_lane_guard','receipt_check_generation','receipt_check_epoch')
      AND acl.privilege_type IN ('INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER')
      AND grantee.rolname NOT IN ('router_migrator','router_service') AND NOT grantee.rolsuper
  ) THEN RAISE EXCEPTION 'named destructive protected-table grant requires review'; END IF;
END $$;
