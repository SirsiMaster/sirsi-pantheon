package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrRetirementIndexMissing means recovery must not start an unindexed scan.
var ErrRetirementIndexMissing = errors.New("routerstore: retirement discovery index missing or invalid; prepare it before recovery")

// PrepareRetirementDiscoveryIndex is an explicit service-operator action. It
// never runs on ordinary startup or a read. PostgreSQL builds concurrently;
// SQLite index creation can block a writer and needs a coordinated boundary.
// A failed PostgreSQL concurrent build can leave an invalid index: this method
// detects it and never drops it automatically.
func PrepareRetirementDiscoveryIndex(store Store) error {
	s, ok := store.(*SQLiteStore)
	if !ok || s == nil {
		return errors.New("routerstore: discovery index requires the local service backend")
	}
	statement := `CREATE INDEX IF NOT EXISTS idx_threads_retirement_discovery ON threads(agent,status,thread_id)`
	if s.dialect().name == "postgres" {
		statement = `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_threads_retirement_discovery ON threads(agent,status,thread_id)`
	}
	if _, err := s.db.Exec(statement); err != nil {
		return fmt.Errorf("routerstore: prepare retirement index: %w", err)
	}
	return s.verifyRetirementDiscoveryIndex(context.Background())
}

func (s *SQLiteStore) verifyRetirementDiscoveryIndex(ctx context.Context) error {
	if s.dialect().name == "postgres" {
		var valid bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM pg_catalog.pg_index i
 JOIN pg_catalog.pg_class idx ON idx.oid=i.indexrelid
 JOIN pg_catalog.pg_class tbl ON tbl.oid=i.indrelid
 JOIN pg_catalog.pg_namespace ns ON ns.oid=tbl.relnamespace
 WHERE ns.nspname=current_schema() AND tbl.relname='threads'
 AND idx.relname='idx_threads_retirement_discovery' AND i.indisvalid AND i.indisready
 AND i.indnkeyatts=3 AND i.indpred IS NULL AND i.indexprs IS NULL
 AND pg_catalog.pg_get_indexdef(i.indexrelid,1,true)='agent'
 AND pg_catalog.pg_get_indexdef(i.indexrelid,2,true)='status'
 AND pg_catalog.pg_get_indexdef(i.indexrelid,3,true)='thread_id')`).Scan(&valid)
		if err != nil {
			return fmt.Errorf("routerstore: inspect retirement index: %w", err)
		}
		if !valid {
			return ErrRetirementIndexMissing
		}
		return nil
	}
	var table string
	if err := s.db.QueryRowContext(ctx, `SELECT tbl_name FROM sqlite_master WHERE type='index' AND name='idx_threads_retirement_discovery'`).Scan(&table); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRetirementIndexMissing
		}
		return err
	}
	if table != "threads" {
		return ErrRetirementIndexMissing
	}
	list, err := s.db.QueryContext(ctx, `PRAGMA index_list('threads')`)
	if err != nil {
		return err
	}
	valid := false
	for list.Next() {
		var seq, unique, partial int
		var name, origin string
		if err := list.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			_ = list.Close()
			return err
		}
		if name == "idx_threads_retirement_discovery" {
			valid = partial == 0
		}
	}
	if err := list.Err(); err != nil {
		_ = list.Close()
		return err
	}
	if err := list.Close(); err != nil {
		return err
	}
	if !valid {
		return ErrRetirementIndexMissing
	}
	rows, err := s.db.QueryContext(ctx, `PRAGMA index_xinfo('idx_threads_retirement_discovery')`)
	if err != nil {
		return fmt.Errorf("routerstore: inspect retirement index: %w", err)
	}
	defer rows.Close()
	want := []string{"agent", "status", "thread_id"}
	i := 0
	for rows.Next() {
		var seq, cid, desc, key int
		var name, collation sql.NullString
		if err := rows.Scan(&seq, &cid, &name, &desc, &collation, &key); err != nil {
			return err
		}
		if key == 0 {
			continue
		}
		if i >= len(want) || seq != i || name.String != want[i] || desc != 0 || collation.String != "BINARY" {
			return ErrRetirementIndexMissing
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(want) {
		return ErrRetirementIndexMissing
	}
	return nil
}
