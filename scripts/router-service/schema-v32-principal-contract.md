# Isolated v32 schema-gate principal contract

This is the contract tested by the scratch verifier; it is not evidence that a
live database meets it. The database superusers and `router_migrator` (the
schema and receipt-function owner) are trusted administrative principals.
`router_service` is trusted to execute the two receipt functions and use its
normal task/wake DML, but not to modify protected custody or receipt tables.
All other non-superuser roles, including NOLOGIN roles, are untrusted for receipt
execution. They must neither have effective EXECUTE on either receipt function
nor membership in `router_service`, `router_migrator`, or PostgreSQL's predefined `pg_write_all_data` role. This deliberately
rejects even memberships whose INHERIT or SET options are currently disabled:
an administrative path may later change those options. The migrator's
pre-existing ADMIN-only membership in `router_service` is an explicitly trusted
exception. New operational principals require a separately reviewed contract;
the verifier does not guess that names such as reader or deployer are safe.

For the five protected custody/receipt tables the only trusted writer is the
migrator or a database superuser. PostgreSQL's predefined NOLOGIN
`pg_write_all_data` role inherently has DML and cannot be stripped of it; it is
excluded as a direct principal, and all untrusted memberships in it are refused. No other role, including the service or
PUBLIC, may have effective INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES or
TRIGGER. SELECT on those tables and access to nonprotected tables are outside
this particular contract; this is not a complete confidentiality or cluster
security audit. A security-definer function owned by a trusted principal can
still be a write surface: these checks cover the two named receipt functions'
owner, definer/search path and effective execution, not all possible functions.
PostgreSQL 16's table privileges are the scope of this gate.

Known PUBLIC and service excess privileges on the protected tables are revoked
inside the migration transaction. The preflight checks existing named third-party destructive grants before
`schema.sql` can revoke them, and refuses rather than silently removing them.
The post-apply invariant also rejects effective unexpected memberships.
Failure before commit rolls back the v32 upgrade; post-commit readback separately
checks the resulting state. Out-of-band trusted administrators can still change
roles or grants afterward, and a sequential readback is not an atomic guarantee
against concurrent administrative changes.

Cloud SQL's documented default `postgres` administrator is a non-superuser
with LOGIN, CREATEROLE, CREATEDB and membership in `cloudsqlsuperuser`. The
repository explicitly names it as the one-time role grantor. For that exact
identity only, an ADMIN-only direct membership in `router_migrator` or
`router_service` is accepted when neither inheritance nor SET ROLE reaches
the target (including through another path). PostgreSQL 16 creates such a
membership when a non-superuser creates a role. All effective EXECUTE and
protected-table checks still apply. Other `cloudsqlsuperuser` members receive no
exception. This administrator is trusted: ADMIN OPTION can be used to change
memberships, and these checks do not defend against an authorized administrator
changing grants later. This fixture proves a documented possible creator path,
not the production role graph or the actual creator of either live role.
