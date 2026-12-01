package routerstore

// ADR-062 rs-12: move a ledger between backends with proof.
//
// The proof shape SSA required (ADR-062 rev 3, Migration step 3):
//   (a) quiesce           — caller holds the fabric-quarantine marker for the
//                            whole interval; MigrateStore re-dumps the source
//                            after import and refuses if it moved.
//   (b) canonical dump    — every table, every row, PK order, as JSON; a
//                            SHA-256 per table and overall. Includes leases,
//                            tombstones and ordering columns because it is
//                            SELECT *, not a projection.
//   (c) dry run           — reports what it would write, writes nothing.
//   (d) import            — INSERT … ON CONFLICT DO NOTHING per row.
//   (e) full diff         — destination dump must hash-equal the source dump.
//   (f) idempotence       — a second import writes zero rows, same hash.
//
// Works on any two *SQLiteStore handles (the type carries a dialect), so
// SQLite→SQLite, SQLite→Postgres and Postgres→Postgres all use one path.

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// migratedTable lists a table and the columns that order its rows.
type migratedTable struct {
	name string
	pk   []string
}

// migratedTables is every table in schema v18, in dependency-neutral order
// (no foreign keys exist; order only affects the dump's byte layout).
// router.schema_version (Postgres only) is deliberately absent: it is the
// destination's own version stamp, verified by OpenPostgres, never copied.
var migratedTables = []migratedTable{
	{"items", []string{"id"}},
	{"agents", []string{"id"}},
	{"state", []string{"key"}},
	{"receipt_check_generation", []string{"key"}},
	{"breakers", []string{"domain"}},
	{"send_quota", []string{"sender", "bucket"}},
	{"counters", []string{"name"}},
	{"tasks", []string{"agent", "task_id"}},
	{"task_transfer_custody", []string{"transfer_id"}},
	{"task_transfer_legacy_audit", []string{"audit_id"}},
	{"identifiers", []string{"namespace", "number"}},
	{"requirements", []string{"req_id"}},
	{"wake_events", []string{"event_id"}},
	{"wake_task_binding", []string{"event_id"}},
	{"threads", []string{"thread_id"}},
	{"sessions", []string{"session_id"}},
	{"lease_sessions", []string{"kind", "key"}},
	{"host_tokens", []string{"token_id"}},
	// Without its scope rows a scoped token reads as UNSCOPED (tokenAgents: no rows = unscoped),
	// so a copy that carries host_tokens must carry host_token_scopes too (SSA 20261106-164621).
	{"host_token_scopes", []string{"token_id", "agent"}},
	{"maat_decisions", []string{"id"}},
	// The lane-to-Mac pin record (v30), history included: a copy that dropped it would silently un-pin every lane.
	{"lane_machine_pins", []string{"agent", "machine_id", "created"}},
}

// unmigratedTables are left out on purpose; TestMigratedTablesCoverSchema refuses any other omission.
var unmigratedTables = map[string]string{
	"audience_log":              "append-only gate diagnostic log, no primary key; not recovery state",
	"task_lease_log":            "append-only lease diagnostic log, no primary key; not recovery state",
	"wake_legacy_failure_scope": "transaction-local legacy wake failure scope; never migrated",
	"task_transfer_scope":       "transaction-local component move plans; never copied",
	"task_transfer_lane_guard":  "PostgreSQL local synchronization generations; start fresh on the destination",
	"receipt_check_epoch":       "destination-local verification epoch; rotate atomically after each successful import",
}

// MigrateOptions tune MigrateStore.
type MigrateOptions struct {
	DryRun bool
	// ScrubNUL strips 0x00 bytes from every text cell, in the source dump AND
	// on insert, so the hashes still compare. Postgres text cannot hold NUL
	// (SQLSTATE 22021); without this flag a source containing one is REFUSED
	// with the offending (table, key, column) listed — the owner decides.
	ScrubNUL bool
}

// TableDump is one table's canonical form.
type TableDump struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Rows    int      `json:"rows"`
	SHA256  string   `json:"sha256"`
	rows    [][]any
}

// Dump is a whole-ledger canonical dump.
type Dump struct {
	Tables []TableDump `json:"tables"`
	SHA256 string      `json:"sha256"` // over every table hash, in table order
}

// CanonicalDump reads every table in PK order and hashes it.
func CanonicalDump(s *SQLiteStore) (Dump, error) { return canonicalDump(s, false) }

// runner is the slice of a store handle the migration needs; *dbHandle and
// *txHandle both satisfy it, so the import and its proof can run inside ONE
// transaction and the destination dump sees the uncommitted rows.
type runner interface {
	Exec(q string, args ...any) (sql.Result, error)
	Query(q string, args ...any) (*sql.Rows, error)
	QueryRow(q string, args ...any) *sql.Row
}

func canonicalDump(s *SQLiteStore, scrubNUL bool) (Dump, error) {
	return canonicalDumpVia(s.db, scrubNUL)
}

func canonicalDumpVia(r runner, scrubNUL bool) (Dump, error) {
	var d Dump
	overall := sha256.New()
	for _, t := range migratedTables {
		td, err := dumpTable(r, t, scrubNUL)
		if err != nil {
			return Dump{}, err
		}
		d.Tables = append(d.Tables, td)
		overall.Write([]byte(td.Table + ":" + td.SHA256 + "\n"))
	}
	d.SHA256 = hex.EncodeToString(overall.Sum(nil))
	return d, nil
}

func dumpTable(r runner, t migratedTable, scrubNUL bool) (TableDump, error) {
	rows, err := r.Query("SELECT * FROM " + t.name + " ORDER BY " + strings.Join(t.pk, ", "))
	if err != nil {
		return TableDump{}, fmt.Errorf("dump %s: %w", t.name, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return TableDump{}, err
	}
	// Column order is engine-defined; canonicalize by sorting names and
	// permuting values to match, so both engines hash identically.
	order := make([]int, len(cols))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return cols[order[a]] < cols[order[b]] })
	sortedCols := make([]string, len(cols))
	for i, idx := range order {
		sortedCols[i] = cols[idx]
	}
	// Row order must not come from the engine either: ORDER BY on a text key follows the
	// database collation (Cloud SQL's en_US.UTF8 sorts unlike SQLite's byte order — the first
	// real import, 2026-09-08, hashed items and tasks differently with identical rows). Hash the
	// canonical lines in byte order, decided here.
	var lines [][]byte
	td := TableDump{Table: t.name, Columns: sortedCols}
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return TableDump{}, fmt.Errorf("dump %s: scan: %w", t.name, err)
		}
		if scrubNUL {
			for i := range raw {
				if str, ok := raw[i].(string); ok && strings.ContainsRune(str, 0) {
					raw[i] = strings.ReplaceAll(str, "\x00", "")
				}
			}
		}
		vals := make([]any, len(cols))
		for i, idx := range order {
			vals[i] = normalizeCell(raw[idx])
		}
		line, err := json.Marshal(vals)
		if err != nil {
			return TableDump{}, err
		}
		lines = append(lines, line)
		td.rows = append(td.rows, raw) // engine column order, for re-insert
		td.Rows++
	}
	if err := rows.Err(); err != nil {
		return TableDump{}, err
	}
	sort.Slice(lines, func(a, b int) bool { return bytes.Compare(lines[a], lines[b]) < 0 })
	h := sha256.New()
	for _, line := range lines {
		h.Write(line)
		h.Write([]byte{'\n'})
	}
	td.SHA256 = hex.EncodeToString(h.Sum(nil))
	td.rows = append([][]any{{cols}}, td.rows...) // row 0 carries the column names
	return td, nil
}

// normalizeCell makes the two engines' driver types hash the same way:
// every integer kind → int64, []byte → base64 via json, text → string.
func normalizeCell(v any) any {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case []byte:
		return x // json encodes as base64 on both engines
	case string:
		return x
	default:
		return v
	}
}

// MigrateReport is what MigrateStore proves.
type MigrateReport struct {
	DryRun      bool           `json:"dry_run"`
	Source      Dump           `json:"source"`
	SourceAfter string         `json:"source_after_sha256"` // must equal Source.SHA256
	Destination Dump           `json:"destination,omitempty"`
	Wrote       map[string]int `json:"wrote"` // rows inserted per table (0 on dry run)
	WouldWrite  map[string]int `json:"would_write"`
	// Conflicts lists, per table, the primary keys of source rows the destination
	// already held (INSERT … ON CONFLICT DO NOTHING affected 0 rows) — the
	// repairable set when the hash gate then fails. Capped at conflictKeysCap
	// keys per table; ConflictCount carries the full count.
	Conflicts     map[string][]string `json:"conflicts,omitempty"`
	ConflictCount map[string]int      `json:"conflict_count,omitempty"`
	Idempotent    bool                `json:"idempotent"` // set by the caller's second pass
	Notes         []string            `json:"notes,omitempty"`
	// NULCells lists (table key column) cells holding a 0x00 byte in the source.
	NULCells []string `json:"nul_cells,omitempty"`
	// TriggerExtrasRemoved counts destination wake_events minted by the
	// destination's own insert triggers for rows whose source had no event
	// (pre-v10 items); they are deleted after import so dst == src exactly.
	TriggerExtrasRemoved int `json:"trigger_extras_removed"`
}

// ErrSourceHasNUL is returned when a text cell contains 0x00 and ScrubNUL is off.
var ErrSourceHasNUL = errors.New("routerstore: source contains NUL bytes in text cells (Postgres cannot store them); re-run with ScrubNUL/--scrub-nul to strip them, or clean the rows listed")

var ErrSourceMoved = errors.New("routerstore: source ledger changed during migration; not quiesced — aborting, destination rolled back")

const conflictKeysCap = 20

// MigrateStore copies src into dst inside ONE destination transaction. On a
// real run the destination dump (read through that transaction) must
// hash-equal the source dump; the transaction commits only then, and any
// failure — source moved, gate mismatch, insert error — rolls the destination
// back to exactly what it was. Rows the destination already held are reported
// as Conflicts so a failed gate names what to repair.
func MigrateStore(src, dst *SQLiteStore, opts MigrateOptions) (MigrateReport, error) {
	dryRun := opts.DryRun
	rep := MigrateReport{DryRun: dryRun, Wrote: map[string]int{}, WouldWrite: map[string]int{}, Conflicts: map[string][]string{}, ConflictCount: map[string]int{}}
	for _, endpoint := range []struct {
		name  string
		store *SQLiteStore
	}{{"source", src}, {"destination", dst}} {
		if endpoint.store.dialect().name != "postgres" {
			continue
		}
		version, err := endpoint.store.LedgerSchemaVersion()
		if err != nil {
			return rep, err
		}
		if version != postgresSchemaVersion {
			return rep, fmt.Errorf("routerstore: %s migration requires schema %d; current schema is %d", endpoint.name, postgresSchemaVersion, version)
		}
	}
	// Pre-flight: NUL bytes. Listed always; fatal unless scrubbing.
	unscrubbed, err := canonicalDump(src, false)
	if err != nil {
		return rep, fmt.Errorf("source dump: %w", err)
	}
	for _, td := range unscrubbed.Tables {
		if len(td.rows) == 0 {
			continue
		}
		cols := td.rows[0][0].([]string)
		pkIdx := pkIndexes(td.Table, cols)
		for _, r := range td.rows[1:] {
			for ci, v := range r {
				if str, ok := v.(string); ok && strings.ContainsRune(str, 0) {
					key := make([]string, 0, len(pkIdx))
					for _, pi := range pkIdx {
						key = append(key, fmt.Sprint(r[pi]))
					}
					rep.NULCells = append(rep.NULCells, td.Table+" "+strings.Join(key, "/")+" "+cols[ci])
				}
			}
		}
	}
	if len(rep.NULCells) > 0 && !opts.ScrubNUL {
		return rep, fmt.Errorf("%w: %d cell(s), first: %s", ErrSourceHasNUL, len(rep.NULCells), rep.NULCells[0])
	}
	before := unscrubbed
	if opts.ScrubNUL {
		scrubbed, serr := canonicalDump(src, true)
		if serr != nil {
			return rep, fmt.Errorf("source dump (scrubbed): %w", serr)
		}
		before = scrubbed
	}
	rep.Source = before

	// Import order matters on ONE axis: the destination's insert triggers
	// (wake_item_created, wake_task_created, wake_requirement_created) mint
	// fresh wake_events when items/tasks/requirements land. Copying the
	// source's wake_events FIRST makes those trigger inserts hit ON CONFLICT
	// DO NOTHING on event_key, so the destination carries the source's rows
	// (same ids, same timestamps) and the dumps hash equal.
	ordered := make([]TableDump, 0, len(before.Tables))
	for _, td := range before.Tables {
		if td.Table == "wake_events" {
			ordered = append(ordered, td)
		}
	}
	for _, td := range before.Tables {
		if td.Table != "wake_events" {
			ordered = append(ordered, td)
		}
	}
	var w runner = dst.db
	var tx *txHandle
	if !dryRun {
		var terr error
		if tx, terr = dst.db.Begin(); terr != nil {
			return rep, fmt.Errorf("begin destination transaction: %w", terr)
		}
		w = tx
		// Rollback after a successful Commit is a harmless ErrTxDone.
		defer func() { _ = tx.Rollback() }()
		if dst.dialect().name == "postgres" {
			// Receipt verifiers take the shared side before their final check.
			// Lock before destination tables, and keep it until epoch rotation
			// and commit, so no observation can straddle this import.
			if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('sirsi-receipt-epoch',782342))`); err != nil {
				return rep, fmt.Errorf("lock receipt import epoch: %w", err)
			}
		}
	}
	for _, td := range ordered {
		if len(td.rows) == 0 {
			continue
		}
		cols := td.rows[0][0].([]string)
		dataRows := td.rows[1:]
		rep.WouldWrite[td.Table] = len(dataRows)
		if dryRun {
			continue
		}
		pkIdx := pkIndexes(td.Table, cols)
		var restoreIdentityGuard func() error
		if td.Table == "tasks" && len(dataRows) > 0 {
			var guardErr error
			restoreIdentityGuard, guardErr = suspendTaskIdentityGuardForImport(tx, dst.dialect().name)
			if guardErr != nil {
				return rep, fmt.Errorf("prepare task identity import: %w", guardErr)
			}
		}
		var restoreWakeGuard func() error
		if (td.Table == "wake_events" || td.Table == "tasks") && len(dataRows) > 0 {
			var guardErr error
			restoreWakeGuard, guardErr = suspendWakeInsertGuardForImport(tx, dst.dialect().name)
			if guardErr != nil {
				return rep, fmt.Errorf("prepare historical wake import: %w", guardErr)
			}
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")
		// INSERT OR IGNORE is rewritten to ON CONFLICT DO NOTHING on Postgres.
		q := "INSERT OR IGNORE INTO " + td.Table + "(" + strings.Join(cols, ",") + ") VALUES(" + placeholders + ")"
		if td.Table == "state" {
			// pg/schema.sql pre-seeds state (operational_enforcement_since) with
			// the DESTINATION's clock at apply time; DO NOTHING would keep it and
			// the dumps would never agree. The source is the truth: upsert, and
			// count a write only when the value actually changes so a re-import
			// still reports zero.
			ki, vi := -1, -1
			for i, c := range cols {
				switch c {
				case "key":
					ki = i
				case "value":
					vi = i
				}
			}
			var restoreReceiptGeneration func() error
			for _, r := range dataRows {
				if strings.HasPrefix(fmt.Sprint(r[ki]), receiptStatePrefix) {
					var guardErr error
					restoreReceiptGeneration, guardErr = suspendReceiptGenerationForImport(tx, dst.dialect().name)
					if guardErr != nil {
						return rep, fmt.Errorf("prepare receipt generation import: %w", guardErr)
					}
					break
				}
			}
			for _, r := range dataRows {
				if opts.ScrubNUL {
					if str, ok := r[vi].(string); ok && strings.ContainsRune(str, 0) {
						r[vi] = strings.ReplaceAll(str, "\x00", "")
					}
				}
				var cur string
				qerr := w.QueryRow(`SELECT value FROM state WHERE key=?`, r[ki]).Scan(&cur)
				switch {
				case qerr == nil && cur == fmt.Sprint(r[vi]):
					continue
				case qerr == nil:
					if _, uerr := w.Exec(`UPDATE state SET value=? WHERE key=?`, r[vi], r[ki]); uerr != nil {
						return rep, fmt.Errorf("update state %v: %w", r[ki], uerr)
					}
				default:
					if _, ierr := w.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, r[ki], r[vi]); ierr != nil {
						return rep, fmt.Errorf("insert state %v: %w", r[ki], ierr)
					}
				}
				rep.Wrote[td.Table]++
			}
			if restoreReceiptGeneration != nil {
				if err := restoreReceiptGeneration(); err != nil {
					return rep, fmt.Errorf("restore receipt generation after import: %w", err)
				}
			}
			continue
		}
		for _, r := range dataRows {
			if opts.ScrubNUL {
				for i := range r {
					if str, ok := r[i].(string); ok && strings.ContainsRune(str, 0) {
						r[i] = strings.ReplaceAll(str, "\x00", "")
					}
				}
			}
			if td.Table == "tasks" {
				// BEFORE INSERT guards fire before ON CONFLICT. Existing keys are
				// skipped; the final full snapshot hash still rejects changed rows.
				var agentIdx, idIdx int = -1, -1
				for i, col := range cols {
					if col == "agent" {
						agentIdx = i
					}
					if col == "task_id" {
						idIdx = i
					}
				}
				if agentIdx < 0 || idIdx < 0 {
					return rep, errors.New("tasks missing identity columns")
				}
				var exists int
				err := w.QueryRow(`SELECT 1 FROM tasks WHERE agent=? AND task_id=?`, r[agentIdx], r[idIdx]).Scan(&exists)
				if err == nil {
					rep.ConflictCount[td.Table]++
					if len(rep.Conflicts[td.Table]) < conflictKeysCap {
						rep.Conflicts[td.Table] = append(rep.Conflicts[td.Table], fmt.Sprint(r[agentIdx])+"/"+fmt.Sprint(r[idIdx]))
					}
					continue
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return rep, fmt.Errorf("inspect existing task: %w", err)
				}
			}
			if td.Table == "wake_events" {
				// BEFORE INSERT safety guards run before ON CONFLICT. On an
				// idempotent import, avoid reinserting a historical wake that is
				// already present, including one at a now-retired address. The
				// final full-dump hash still rejects any differing row or key.
				idIdx, keyIdx := -1, -1
				for i, col := range cols {
					if col == "event_id" {
						idIdx = i
					}
					if col == "event_key" {
						keyIdx = i
					}
				}
				if idIdx < 0 || keyIdx < 0 {
					return rep, errors.New("wake_events missing event identity columns")
				}
				var exists int
				err := w.QueryRow(`SELECT 1 FROM wake_events WHERE event_id=? OR event_key=? LIMIT 1`, r[idIdx], r[keyIdx]).Scan(&exists)
				if err == nil {
					rep.ConflictCount[td.Table]++
					if len(rep.Conflicts[td.Table]) < conflictKeysCap {
						rep.Conflicts[td.Table] = append(rep.Conflicts[td.Table], fmt.Sprint(r[idIdx]))
					}
					continue
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return rep, fmt.Errorf("inspect existing wake event: %w", err)
				}
			}
			res, xerr := w.Exec(q, r...)
			if xerr != nil {
				return rep, fmt.Errorf("insert into %s: %w", td.Table, xerr)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				rep.Wrote[td.Table] += int(n)
				continue
			}
			rep.ConflictCount[td.Table]++
			if len(rep.Conflicts[td.Table]) < conflictKeysCap {
				key := make([]string, 0, len(pkIdx))
				for _, pi := range pkIdx {
					key = append(key, fmt.Sprint(r[pi]))
				}
				rep.Conflicts[td.Table] = append(rep.Conflicts[td.Table], strings.Join(key, "/"))
			}
		}
		if restoreIdentityGuard != nil {
			if err := restoreIdentityGuard(); err != nil {
				return rep, fmt.Errorf("restore task identity guard after import: %w", err)
			}
		}
		if restoreWakeGuard != nil {
			if err := restoreWakeGuard(); err != nil {
				return rep, fmt.Errorf("restore wake insert guard after import: %w", err)
			}
		}
	}

	// The destination's insert triggers mint a wake event for any open item /
	// actionable task / open requirement whose SOURCE had none (rows that
	// predate the v10 triggers). Those extras make dst ≠ src; remove them so
	// the destination is exactly the source, nothing more.
	if !dryRun {
		removed, rerr := removeTriggerExtras(w, before)
		if rerr != nil {
			return rep, rerr
		}
		rep.TriggerExtrasRemoved = removed
	}

	// (a) the source must not have moved: the caller's quiesce is a claim, this
	// is the check.
	after, err := canonicalDump(src, opts.ScrubNUL)
	if err != nil {
		return rep, fmt.Errorf("source re-dump: %w", err)
	}
	rep.SourceAfter = after.SHA256
	if after.SHA256 != before.SHA256 {
		return rep, ErrSourceMoved
	}
	if dryRun {
		return rep, nil
	}
	// (e) full diff by canonical hash, read through the open transaction.
	dd, err := canonicalDumpVia(w, opts.ScrubNUL)
	if err != nil {
		return rep, fmt.Errorf("destination dump: %w", err)
	}
	rep.Destination = dd
	if dd.SHA256 != before.SHA256 {
		for i := range before.Tables {
			if i < len(dd.Tables) && before.Tables[i].SHA256 != dd.Tables[i].SHA256 {
				n := fmt.Sprintf("table %s differs: src %d rows, dst %d rows", before.Tables[i].Table, before.Tables[i].Rows, dd.Tables[i].Rows)
				if c := rep.ConflictCount[before.Tables[i].Table]; c > 0 {
					n += fmt.Sprintf(", %d pre-existing key(s) e.g. %s", c, rep.Conflicts[before.Tables[i].Table][0])
				}
				rep.Notes = append(rep.Notes, n)
			}
		}
		return rep, fmt.Errorf("routerstore: destination dump %s != source dump %s — rolled back (%s)", dd.SHA256[:12], before.SHA256[:12], strings.Join(rep.Notes, "; "))
	}
	epochExpr := `lower(hex(randomblob(16)))`
	if dst.dialect().name == "postgres" {
		epochExpr = `gen_random_uuid()::text`
	}
	res, err := tx.Exec(`UPDATE receipt_check_epoch SET epoch=` + epochExpr)
	if err != nil {
		return rep, fmt.Errorf("rotate receipt verification epoch: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return rep, fmt.Errorf("rotate receipt verification epoch: expected one row, got %d: %v", n, err)
	}
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("commit destination: %w", err)
	}
	return rep, nil
}

// The ledger copy is already explicitly quiesced and transactionally checked.
// Temporarily suspend identity assignment only inside that same transaction so
// copied task identities remain byte-for-byte identical. SQLite schema changes
// are transactional; PostgreSQL ALTER TABLE takes an exclusive table lock and
// requires the table owner. Any error rolls back both data and guard state.
func suspendTaskIdentityGuardForImport(tx *txHandle, dialect string) (func() error, error) {
	switch dialect {
	case "sqlite":
		names := []string{"tasks_reject_supplied_identity", "tasks_fence_retired_insert"}
		var definitions []string
		for _, name := range names {
			var definition string
			if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&definition); err != nil {
				return nil, err
			}
			if definition == "" {
				return nil, errors.New("task import guard definition is empty")
			}
			definitions = append(definitions, definition)
			if _, err := tx.Exec(`DROP TRIGGER ` + name); err != nil {
				return nil, err
			}
		}
		return func() error {
			for _, definition := range definitions {
				if _, err := tx.Exec(definition); err != nil {
					return err
				}
			}
			return nil
		}, nil
	case "postgres":
		if _, err := tx.Exec(`LOCK TABLE tasks IN ACCESS EXCLUSIVE MODE`); err != nil {
			return nil, fmt.Errorf("lock task table for identity import: %w", err)
		}
		names := []string{"tasks_identity_guard", "tasks_retired_address_guard"}
		for _, name := range names {
			if err := requireOrdinaryPostgresTrigger(tx, "tasks", name); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`ALTER TABLE tasks DISABLE TRIGGER ` + name); err != nil {
				return nil, fmt.Errorf("requires the task table owner: %w", err)
			}
		}
		return func() error {
			for _, name := range names {
				if _, err := tx.Exec(`ALTER TABLE tasks ENABLE TRIGGER ` + name); err != nil {
					return err
				}
			}
			return nil
		}, nil
	default:
		return nil, fmt.Errorf("unsupported task identity import dialect %q", dialect)
	}
}

// Historical events can predate a retired-address reservation. A quiesced,
// owner-authorized import preserves them verbatim and checks the complete
// snapshot hash before commit; it must not enable ordinary forged inserts.
func suspendWakeInsertGuardForImport(tx *txHandle, dialect string) (func() error, error) {
	switch dialect {
	case "sqlite":
		var definition string
		if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='wakes_fence_retired_insert'`).Scan(&definition); err != nil {
			return nil, err
		}
		if definition == "" {
			return nil, errors.New("wake insert guard definition is empty")
		}
		if _, err := tx.Exec(`DROP TRIGGER wakes_fence_retired_insert`); err != nil {
			return nil, err
		}
		return func() error { _, err := tx.Exec(definition); return err }, nil
	case "postgres":
		if _, err := tx.Exec(`LOCK TABLE wake_events IN ACCESS EXCLUSIVE MODE`); err != nil {
			return nil, fmt.Errorf("lock wake table for historical import: %w", err)
		}
		if err := requireOrdinaryPostgresTrigger(tx, "wake_events", "wakes_retired_address_guard"); err != nil {
			return nil, err
		}
		var allowed bool
		if err := tx.QueryRow(`SELECT pg_has_role(CASE WHEN current_setting('role')='none' THEN session_user ELSE current_setting('role') END,'router_migrator','MEMBER')`).Scan(&allowed); err != nil {
			return nil, err
		}
		if !allowed {
			return nil, errors.New("historical wake import requires router_migrator")
		}
		if _, err := tx.Exec(`SELECT set_config('router.historical_wake_import','on',true)`); err != nil {
			return nil, err
		}
		return func() error {
			_, err := tx.Exec(`SELECT set_config('router.historical_wake_import','off',true)`)
			return err
		}, nil

	default:
		return nil, fmt.Errorf("unsupported wake import dialect %q", dialect)
	}
}

func requireOrdinaryPostgresTrigger(tx *txHandle, table, trigger string) error {
	var mode string
	err := tx.QueryRow(`SELECT t.tgenabled::text FROM pg_catalog.pg_trigger t
 JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname='router' AND c.relname=? AND t.tgname=? AND NOT t.tgisinternal`, table, trigger).Scan(&mode)
	if err != nil {
		return fmt.Errorf("inspect %s trigger %s: %w", table, trigger, err)
	}
	if mode != "O" {
		return fmt.Errorf("routerstore: %s trigger %s has unexpected enable mode %q", table, trigger, mode)
	}
	return nil
}

// The generation sidecar is copied and hash-verified with state. Disable only
// its triggers while restoring that same snapshot, in the destination's
// quiesced owner transaction; rollback restores trigger definitions or mode.
func suspendReceiptGenerationForImport(tx *txHandle, dialect string) (func() error, error) {
	switch dialect {
	case "sqlite":
		var definitions []string
		for _, name := range []string{"receipt_generation_insert", "receipt_generation_update", "receipt_generation_delete"} {
			var definition string
			if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&definition); err != nil {
				return nil, err
			}
			if definition == "" {
				return nil, fmt.Errorf("receipt generation trigger %s is empty", name)
			}
			definitions = append(definitions, definition)
			if _, err := tx.Exec(`DROP TRIGGER ` + name); err != nil {
				return nil, err
			}
		}
		return func() error {
			for _, definition := range definitions {
				if _, err := tx.Exec(definition); err != nil {
					return err
				}
			}
			return nil
		}, nil
	case "postgres":
		if _, err := tx.Exec(`LOCK TABLE state IN ACCESS EXCLUSIVE MODE`); err != nil {
			return nil, fmt.Errorf("lock state for receipt import: %w", err)
		}
		if err := requireOrdinaryPostgresTrigger(tx, "state", "receipt_generation"); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`ALTER TABLE state DISABLE TRIGGER receipt_generation`); err != nil {
			return nil, fmt.Errorf("requires the state table owner: %w", err)
		}
		return func() error { _, err := tx.Exec(`ALTER TABLE state ENABLE TRIGGER receipt_generation`); return err }, nil
	default:
		return nil, fmt.Errorf("unsupported receipt import dialect %q", dialect)
	}
}

// pkIndexes maps a table's PK column names to their positions in cols.
func pkIndexes(table string, cols []string) []int {
	var out []int
	for _, t := range migratedTables {
		if t.name != table {
			continue
		}
		for _, pk := range t.pk {
			for i, c := range cols {
				if c == pk {
					out = append(out, i)
				}
			}
		}
	}
	return out
}

// removeTriggerExtras deletes destination wake_events whose event_key the
// source never had. Returns the number removed.
func removeTriggerExtras(dst runner, src Dump) (int, error) {
	var srcKeys map[string]bool
	for _, td := range src.Tables {
		if td.Table != "wake_events" || len(td.rows) == 0 {
			continue
		}
		cols := td.rows[0][0].([]string)
		ki := -1
		for i, c := range cols {
			if c == "event_key" {
				ki = i
			}
		}
		if ki < 0 {
			return 0, errors.New("wake_events has no event_key column")
		}
		srcKeys = make(map[string]bool, len(td.rows))
		for _, r := range td.rows[1:] {
			srcKeys[fmt.Sprint(r[ki])] = true
		}
	}
	rows, err := dst.Query(`SELECT event_key FROM wake_events`)
	if err != nil {
		return 0, err
	}
	var extras []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if !srcKeys[k] {
			extras = append(extras, k)
		}
	}
	_ = rows.Close()
	for _, k := range extras {
		if _, err := dst.Exec(`DELETE FROM wake_events WHERE event_key=?`, k); err != nil {
			return 0, fmt.Errorf("remove trigger-minted wake event %s: %w", k, err)
		}
	}
	return len(extras), nil
}
