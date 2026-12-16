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
	{"breakers", []string{"domain"}},
	{"send_quota", []string{"sender", "bucket"}},
	{"counters", []string{"name"}},
	{"tasks", []string{"agent", "task_id"}},
	{"identifiers", []string{"namespace", "number"}},
	{"requirements", []string{"req_id"}},
	{"wake_events", []string{"event_id"}},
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
	"audience_log":   "append-only gate diagnostic log, no primary key; not recovery state",
	"task_lease_log": "append-only lease diagnostic log, no primary key; not recovery state",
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

// legacyMigrationAuthority reads the raw source dump, before optional NUL
// scrubbing: scrubbing must not turn an invalid authority into a valid one.
func legacyMigrationAuthority(d Dump, scrubNUL bool) (string, bool, error) {
	for _, table := range d.Tables {
		if table.Table != "state" || len(table.rows) == 0 {
			continue
		}
		cols := table.rows[0][0].([]string)
		ki, vi := -1, -1
		for i, col := range cols {
			switch col {
			case "key":
				ki = i
			case "value":
				vi = i
			}
		}
		if ki < 0 || vi < 0 {
			return "", false, fmt.Errorf("%w: state schema missing key or value", ErrLegacyAuthority)
		}
		var authority string
		found := false
		for _, row := range table.rows[1:] {
			key, ok := row[ki].(string)
			if !ok {
				return "", false, fmt.Errorf("%w: invalid state key", ErrLegacyAuthority)
			}
			if scrubNUL && key != legacyAuthorityKey && strings.ReplaceAll(key, "\x00", "") == legacyAuthorityKey {
				return "", false, fmt.Errorf("%w: scrubbed state key would become reserved authority", ErrLegacyAuthority)
			}
			if key != legacyAuthorityKey {
				continue
			}
			value, ok := row[vi].(string)
			if !ok || (value != legacyFiles && value != legacyStore) {
				return "", false, fmt.Errorf("%w: invalid source authority", ErrLegacyAuthority)
			}
			authority, found = value, true
		}
		return authority, found, nil
	}
	return "", false, nil
}

// scrubMigrationDump derives the import and its hashes from the same captured
// raw rows. A second source read could observe a different reserved-key origin.
func scrubMigrationDump(raw Dump) (Dump, error) {
	var out Dump
	overall := sha256.New()
	for _, table := range raw.Tables {
		if len(table.rows) == 0 {
			return Dump{}, fmt.Errorf("scrub %s: missing column header", table.Table)
		}
		cols := table.rows[0][0].([]string)
		order := make([]int, len(table.Columns))
		for i, name := range table.Columns {
			order[i] = -1
			for j, col := range cols {
				if name == col {
					order[i] = j
					break
				}
			}
			if order[i] < 0 {
				return Dump{}, fmt.Errorf("scrub %s: missing column %s", table.Table, name)
			}
		}
		clean := TableDump{Table: table.Table, Columns: table.Columns, Rows: table.Rows, rows: [][]any{{cols}}}
		var lines [][]byte
		for _, original := range table.rows[1:] {
			row := append([]any(nil), original...)
			for i, cell := range row {
				if value, ok := cell.(string); ok {
					row[i] = strings.ReplaceAll(value, "\x00", "")
				}
			}
			values := make([]any, len(order))
			for i, idx := range order {
				values[i] = normalizeCell(row[idx])
			}
			line, err := json.Marshal(values)
			if err != nil {
				return Dump{}, err
			}
			lines = append(lines, line)
			clean.rows = append(clean.rows, row)
		}
		sort.Slice(lines, func(a, b int) bool { return bytes.Compare(lines[a], lines[b]) < 0 })
		h := sha256.New()
		for _, line := range lines {
			h.Write(line)
			h.Write([]byte{'\n'})
		}
		clean.SHA256 = hex.EncodeToString(h.Sum(nil))
		out.Tables = append(out.Tables, clean)
		overall.Write([]byte(clean.Table + ":" + clean.SHA256 + "\n"))
	}
	out.SHA256 = hex.EncodeToString(overall.Sum(nil))
	return out, nil
}

func lockLegacyMigrationAuthority(w runner, dialectName string) error {
	switch dialectName {
	case "sqlite":
		_, err := w.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey)
		return err
	case "postgres":
		// Serialize cooperating migrations without blocking unrelated state
		// writers. Raw SQL, old binaries and any future writer that omits this
		// lock can bypass it; old-writer exclusion and quiescence remain required.
		_, err := w.Exec(`SELECT pg_advisory_xact_lock(1397314131, 1279345223)`)
		return err
	default:
		return fmt.Errorf("unsupported destination dialect %q", dialectName)
	}
}

// Check under the destination transaction's cooperative lock on real runs.
// Dry runs intentionally use an unlocked observation and must be repeated at
// execution; they do not reserve destination authority.
func checkLegacyMigrationAuthority(w runner, source string, sourceExists bool) error {
	var current string
	err := w.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read destination legacy authority: %w", err)
	}
	if current != legacyFiles && current != legacyStore {
		return fmt.Errorf("%w: invalid destination authority", ErrLegacyAuthority)
	}
	if !sourceExists {
		return fmt.Errorf("%w: source authority missing while destination has authority", ErrLegacyAuthority)
	}
	if current == legacyStore && source == legacyFiles {
		return fmt.Errorf("%w: refusing store-to-files authority downgrade", ErrLegacyAuthority)
	}
	return nil
}

// MigrateStore copies src into dst inside ONE destination transaction. On a
// real run the destination dump (read through that transaction) must
// hash-equal the source dump; the transaction commits only then, and any
// failure — source moved, gate mismatch, insert error — rolls the destination
// back to exactly what it was. Rows the destination already held are reported
// as Conflicts so a failed gate names what to repair. PostgreSQL's advisory
// lock coordinates only updated MigrateStore callers: exclude old binaries,
// raw SQL and other non-cooperating writers, and quiesce both ledgers for the
// fidelity proof. A concurrent unrelated write can invalidate that proof.
func MigrateStore(src, dst *SQLiteStore, opts MigrateOptions) (MigrateReport, error) {
	dryRun := opts.DryRun
	rep := MigrateReport{DryRun: dryRun, Wrote: map[string]int{}, WouldWrite: map[string]int{}, Conflicts: map[string][]string{}, ConflictCount: map[string]int{}}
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
		scrubbed, serr := scrubMigrationDump(unscrubbed)
		if serr != nil {
			return rep, fmt.Errorf("source dump (scrubbed): %w", serr)
		}
		before = scrubbed
	}
	rep.Source = before
	sourceAuthority, sourceHasAuthority, err := legacyMigrationAuthority(unscrubbed, opts.ScrubNUL)
	if err != nil {
		return rep, err
	}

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
		if err := lockLegacyMigrationAuthority(w, dst.dialect().name); err != nil {
			return rep, fmt.Errorf("lock destination legacy authority: %w", err)
		}
	}
	if err := checkLegacyMigrationAuthority(w, sourceAuthority, sourceHasAuthority); err != nil {
		return rep, fmt.Errorf("migration refused; source fidelity not established: %w", err)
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
			for _, r := range dataRows {
				if opts.ScrubNUL {
					if str, ok := r[vi].(string); ok && strings.ContainsRune(str, 0) {
						r[vi] = strings.ReplaceAll(str, "\x00", "")
					}
				}
				if key, ok := r[ki].(string); ok && key == legacyAuthorityKey {
					// The conditional upsert handles an absent Postgres row racing
					// with insertion/promotion after our preliminary check. It never
					// overwrites store with files or an invalid destination value.
					res, err := w.Exec(`INSERT INTO state(key,value) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value
WHERE state.value IN (?,?) AND state.value <> excluded.value`, legacyAuthorityKey, sourceAuthority, legacyFiles, sourceAuthority)
					if err != nil {
						return rep, fmt.Errorf("upsert destination legacy authority: %w", err)
					}
					n, err := res.RowsAffected()
					if err != nil {
						return rep, fmt.Errorf("legacy authority upsert result: %w", err)
					}
					if n == 0 {
						var current string
						if err := w.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&current); err != nil {
							return rep, fmt.Errorf("read destination legacy authority: %w", err)
						}
						if current != sourceAuthority {
							return rep, fmt.Errorf("%w: migration refused; source fidelity not established", ErrLegacyAuthority)
						}
					}
					if n > 0 {
						rep.Wrote[td.Table] += int(n)
					}
					continue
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
	if opts.ScrubNUL {
		afterRaw, err := canonicalDump(src, false)
		if err != nil {
			return rep, fmt.Errorf("source raw re-dump: %w", err)
		}
		if afterRaw.SHA256 != unscrubbed.SHA256 {
			return rep, ErrSourceMoved
		}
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
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("commit destination: %w", err)
	}
	return rep, nil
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
