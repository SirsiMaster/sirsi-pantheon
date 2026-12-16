package routerstore

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx"
)

// PostgresSchemaSQL is pg/schema.sql, embedded so the migration tool (rs-12)
// and the dual-driver test suite apply exactly the schema this binary was
// built against. Production DDL still runs as router_migrator (pg/README.md).
//
//go:embed pg/schema.sql
var PostgresSchemaSQL string

// PostgresRolesSQL is pg/roles.sql (cluster-level, run once by an admin).
//
//go:embed pg/roles.sql
var PostgresRolesSQL string

// postgresSchemaVersion pairs with SQLite's PRAGMA user_version high-water
// mark that pg/schema.sql was translated from. OpenPostgres refuses any other
// value: a ledger this binary does not understand must never be written.
const postgresSchemaVersion = 32

// postgresMaxConns is the pool cap per process: 4 by default (the ADR-062 §2
// per-node limit), or SIRSI_ROUTER_PG_MAX_CONNS (1-64) on the router service,
// where 4 per Cloud Run instance pinned every request behind the pool
// (2026-10-24 outage: 8/8 connections busy while DB CPU sat at 28%). Keep
// instances x this value under Cloud SQL max_connections. An unparsable or
// out-of-range value falls back to 4 rather than failing startup.
func postgresMaxConns() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("SIRSI_ROUTER_PG_MAX_CONNS")))
	if err != nil || n < 1 || n > 64 {
		return 4
	}
	return n
}

// postgresConnectTimeout bounds ONE connection attempt (dial + startup
// handshake). Most store methods take no context, so nothing else bounds the
// connect: on 2026-11-11 a Cloud SQL maintenance restart left callers parked
// 28-35 s on the Cloud Run Cloud SQL proxy, whose own dial to the instance
// gives up after 30 s. 5 s matches the boot-time query budget below; a warm
// connect through the proxy takes milliseconds, so a healthy call is unaffected
// and a query already running on an established connection is never cut short.
var postgresConnectTimeout = 5 * time.Second

// postgresDSN adds search_path=router (every statement names bare tables) and
// connect_timeout (unless the operator set one) to the DSN.
func postgresDSN(dsn string) string {
	add := func(key, val string) {
		if strings.Contains(dsn, key) {
			return
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + key + "=" + val
	}
	add("search_path", "router")
	add("connect_timeout", strconv.Itoa(int(postgresConnectTimeout/time.Second)))
	return dsn
}

// OpenPostgres opens the Ra ledger over a Postgres DSN (ADR-062 §1). The
// schema must already exist (applied by router_migrator); this never runs
// DDL. Like OpenPath it is for Resolve() and tests only — the direct-open
// gate (rs-04) forbids production callers.
//
// Pool is capped at the ADR-062 §2 per-node in-flight limit so a slow
// service backpressures instead of piling up connections.
func OpenPostgres(dsn string) (*SQLiteStore, error) {
	db, err := sql.Open("pgx", postgresDSN(dsn))
	if err != nil {
		return nil, fmt.Errorf("routerstore: open postgres: %w", err)
	}
	db.SetMaxOpenConns(postgresMaxConns())
	db.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var version int
	if err := db.QueryRowContext(ctx, `SELECT version FROM router.schema_version`).Scan(&version); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("routerstore: postgres SELECT router.schema_version: %w (no such table → apply pg/schema.sql as router_migrator first)", err)
	}
	if version != postgresSchemaVersion && version != 30 {
		_ = db.Close()
		return nil, fmt.Errorf("routerstore: postgres ledger schema_version %d, this binary expects %d", version, postgresSchemaVersion)
	}

	escalationAgent := strings.TrimSpace(os.Getenv("SIRSI_ESCALATION_AGENT"))
	if escalationAgent == "" {
		escalationAgent = "owner"
	}
	return &SQLiteStore{
		db:              &dbHandle{db: db, d: postgresDialect},
		d:               postgresDialect,
		path:            "postgres",
		escalationAgent: escalationAgent,
		schemaVersion:   version,
	}, nil
}

// LedgerSchemaVersion reads the current ledger schema. A PostgreSQL service
// can stay connected during the staged v30-to-v31 transition, so its version
// must not be cached at connection creation. It is served to
// clients so a host with no local ledger (https service or spool relay) can run
// the app-update schema-ceiling gate against the real service schema.
func (s *SQLiteStore) LedgerSchemaVersion() (int, error) {
	if s.d == postgresDialect {
		if s.db == nil {
			return 0, errors.New("routerstore: live postgres schema is unavailable")
		}
		var version int
		if err := s.db.QueryRow(`SELECT version FROM router.schema_version`).Scan(&version); err != nil {
			return 0, fmt.Errorf("routerstore: read live postgres schema version: %w", err)
		}
		return version, nil
	}
	if s.d != postgresDialect && s.path != "" {
		return ReadSchemaVersion(s.path)
	}
	return 0, errors.New("routerstore: ledger schema version is not recorded for this backend")
}
