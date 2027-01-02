package vault

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodeIndexRootRefreshReplacesOnlyOwnedRows(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	a, b := t.TempDir(), t.TempDir()
	write := func(root, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc "+name+"() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	find := func(q string) []CodeChunk {
		t.Helper()
		rows, err := ci.Search(q, 20)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	write(a, "AlphaOldMarker")
	write(b, "BetaMarker")
	if _, err := ci.IndexDir(a); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(b); err != nil {
		t.Fatal(err)
	}
	if len(find("AlphaOldMarker")) != 1 || len(find("BetaMarker")) != 1 {
		t.Fatal("initial rows missing")
	}
	ca, err := filepath.EvalSymlinks(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := filepath.EvalSymlinks(b)
	if err != nil {
		t.Fatal(err)
	}
	if find("AlphaOldMarker")[0].File != filepath.Join(ca, "main.go") || find("BetaMarker")[0].File != filepath.Join(cb, "main.go") {
		t.Fatal("project origins missing")
	}
	write(a, "AlphaNewMarker")
	if _, err := ci.IndexDir(a); err != nil {
		t.Fatal(err)
	}
	if len(find("AlphaOldMarker")) != 0 || len(find("AlphaNewMarker")) != 1 || len(find("BetaMarker")) != 1 {
		t.Fatal("refresh failed to replace only project A")
	}
	if err := os.Remove(filepath.Join(a, "main.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(a); err != nil {
		t.Fatal(err)
	}
	if len(find("AlphaNewMarker")) != 0 || len(find("BetaMarker")) != 1 {
		t.Fatal("deleted file or other project mishandled")
	}
}

func TestCodeIndexFailureRetainsOldSnapshotAndOtherRoots(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	a, b := t.TempDir(), t.TempDir()
	write := func(dir, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc "+text+"() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(a, "OriginalMarker")
	write(b, "OtherMarker")
	if _, err = ci.IndexDir(a); err != nil {
		t.Fatal(err)
	}
	if _, err = ci.IndexDir(b); err != nil {
		t.Fatal(err)
	}
	write(a, "ReplacementMarker")
	if _, err = ci.db.Exec(`CREATE TRIGGER reject_index BEFORE INSERT ON code_meta_v2 BEGIN SELECT RAISE(FAIL, 'fixture rejection'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = ci.IndexDir(a); err == nil {
		t.Fatal("expected database failure")
	}
	for _, q := range []string{"OriginalMarker", "OtherMarker"} {
		rows, e := ci.Search(q, 20)
		if e != nil || len(rows) != 1 {
			t.Fatalf("%s lost: %v %v", q, rows, e)
		}
	}
	rows, err := ci.Search("ReplacementMarker", 20)
	if err != nil || len(rows) != 0 {
		t.Fatalf("partial new rows: %v %v", rows, err)
	}
	if _, err = ci.IndexDir(filepath.Join(a, "missing")); err == nil {
		t.Fatal("expected missing root error")
	}
}

func TestCodeIndexLegacyAndSingleFileReplacement(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	res, err := ci.db.Exec(`INSERT INTO code_fts(file,name,kind,content) VALUES ('main.go','HistoricalMarker','function','HistoricalMarker')`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ci.db.Exec(`INSERT INTO code_meta(rowid,start_line,end_line,tokens) VALUES (?,1,1,1)`, id); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "main.go")
	for _, name := range []string{"SingleOldMarker", "SingleNewMarker"} {
		if err := ci.IndexFile(path, []byte("package main\nfunc "+name+"() {}\n")); err != nil {
			t.Fatal(err)
		}
	}
	old, err := ci.Search("SingleOldMarker", 10)
	if err != nil || len(old) != 0 {
		t.Fatalf("old single-file result: %v %v", old, err)
	}
	current, err := ci.Search("SingleNewMarker", 10)
	if err != nil || len(current) != 1 || current[0].Legacy {
		t.Fatalf("current: %v %v", current, err)
	}
	legacy, err := ci.Search("HistoricalMarker", 10)
	if err != nil || len(legacy) != 1 || !legacy[0].Legacy {
		t.Fatalf("legacy: %v %v", legacy, err)
	}
	// A still-installed old binary may clear and rewrite its tables, reusing
	// rowids. Its legacy changes must never alter v2 ownership or data.
	if _, err = ci.db.Exec(`DELETE FROM code_fts; DELETE FROM code_meta; INSERT INTO code_fts(file,name,kind,content) VALUES ('other.go','OldClientMarker','function','OldClientMarker'); INSERT INTO code_meta(rowid,start_line,end_line,tokens) VALUES (1,1,1,1)`); err != nil {
		t.Fatal(err)
	}
	legacy, err = ci.Search("OldClientMarker", 10)
	if err != nil || len(legacy) != 1 || !legacy[0].Legacy {
		t.Fatalf("old client data mislabeled: %v %v", legacy, err)
	}
	current, err = ci.Search("SingleNewMarker", 10)
	if err != nil || len(current) != 1 || current[0].Legacy {
		t.Fatalf("old client affected current data: %v %v", current, err)
	}
}

func TestCodeIndexUnreadableFilePreservesSnapshot(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	file := filepath.Join(root, "main.go")
	if err := os.WriteFile(file, []byte("package main\nfunc ReadFailureMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0600)
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("test user can read mode-000 fixture")
	}
	if _, err := ci.IndexDir(root); err == nil {
		t.Fatal("unreadable source accepted")
	}
	rows, err := ci.Search("ReadFailureMarker", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("prior snapshot lost: %v %v", rows, err)
	}
}

func TestCodeIndexFileAndDirectoryRefreshConverge(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	path := filepath.Join(root, "main.go")
	if err := ci.IndexFile(path, []byte("package main\nfunc FileOldMarker() {}\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package main\nfunc DirNewMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	rows, err := ci.Search("FileOldMarker", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("single-file stale after directory scan: %v %v", rows, err)
	}
	if err := ci.IndexFile(path, []byte("package main\nfunc FileNewMarker() {}\n")); err != nil {
		t.Fatal(err)
	}
	rows, err = ci.Search("DirNewMarker", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("directory stale after single-file update: %v %v", rows, err)
	}
}

func TestCodeIndexMissingAndInaccessibleRootsPreserveOtherData(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte("package main\nfunc KeptRootMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(filepath.Join(root, "does-not-exist")); err == nil {
		t.Fatal("missing root accepted")
	}
	if rows, err := ci.Search("KeptRootMarker", 10); err != nil || len(rows) != 1 {
		t.Fatalf("missing root changed index: %v %v", rows, err)
	}
	if err := os.Chmod(root, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0700)
	if _, err := os.ReadDir(root); err == nil {
		t.Skip("test user can read mode-000 fixture root")
	}
	if _, err := ci.IndexDir(root); err == nil {
		t.Fatal("inaccessible root accepted")
	}
	if rows, err := ci.Search("KeptRootMarker", 10); err != nil || len(rows) != 1 {
		t.Fatalf("inaccessible root changed index: %v %v", rows, err)
	}
}

func TestCodeIndexOverlappingRootsRemoveDeletedFile(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	parent := t.TempDir()
	nested := filepath.Join(parent, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "main.go")
	if err := os.WriteFile(file, []byte("package main\nfunc NestedGoneMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(nested); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(parent); err != nil {
		t.Fatal(err)
	}
	rows, err := ci.Search("NestedGoneMarker", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("deleted nested file retained: %v %v", rows, err)
	}
}

func TestCodeIndexLegacyAndOwnedResultIDsRemainDistinct(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	res, err := ci.db.Exec(`INSERT INTO code_fts(file,name,kind,content) VALUES ('legacy.go','SharedIdentityMarker','function','SharedIdentityMarker')`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ci.db.Exec(`INSERT INTO code_meta(rowid,start_line,end_line,tokens) VALUES (?,1,1,1)`, id); err != nil {
		t.Fatal(err)
	}
	if err := ci.IndexFile(filepath.Join(t.TempDir(), "current.go"), []byte("package main\nfunc SharedIdentityMarker() {}\n")); err != nil {
		t.Fatal(err)
	}
	rows, err := ci.Search("SharedIdentityMarker", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID == rows[1].ID {
		t.Fatalf("result identities are not distinct: %+v", rows)
	}
}

func TestCodeIndexOwnedPathLookupUsesIndex(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	rows, err := ci.db.Query(`EXPLAIN QUERY PLAN SELECT rowid FROM code_ownership WHERE path = ?`, "/fixture/main.go")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var detail string
	for rows.Next() {
		var id, parent, unused int
		var line string
		if err := rows.Scan(&id, &parent, &unused, &line); err != nil {
			t.Fatal(err)
		}
		detail += line
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "code_ownership_path") {
		t.Fatalf("file lookup lacks path index: %s", detail)
	}
}

func TestCodeIndexSourceSymlinkDoesNotSilentlyDropSnapshot(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	path := filepath.Join(root, "main.go")
	if err := os.WriteFile(path, []byte("package main\nfunc PriorSymlinkMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("somewhere-else", path); err != nil {
		t.Fatal(err)
	}
	stats, err := ci.IndexDir(root)
	if err != nil || len(stats.Skipped) != 1 {
		t.Fatalf("source symlink not reported: %v %v", stats, err)
	}
	rows, err := ci.Search("PriorSymlinkMarker", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("prior snapshot lost: %v %v", rows, err)
	}
}

func TestCodeIndexPreservesExplicitFileInExcludedDirectory(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor")
	if err := os.Mkdir(vendor, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(vendor, "main.go")
	source := []byte("package main\nfunc ExplicitVendorMarker() {}\n")
	if err := os.WriteFile(path, source, 0600); err != nil {
		t.Fatal(err)
	}
	if err := ci.IndexFile(path, source); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	rows, err := ci.Search("ExplicitVendorMarker", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("explicit excluded file lost: %v %v", rows, err)
	}
}

func TestCodeIndexOversizeSourceRetainsAndReportsSnapshot(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	path := filepath.Join(root, "main.go")
	if err := os.WriteFile(path, []byte("package main\nfunc BeforeOversizeMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 500*1024+1)), 0600); err != nil {
		t.Fatal(err)
	}
	stats, err := ci.IndexDir(root)
	if err != nil || len(stats.Skipped) != 1 {
		t.Fatalf("oversize not reported: %v %v", stats, err)
	}
	rows, err := ci.Search("BeforeOversizeMarker", 10)
	if err != nil || len(rows) != 1 || rows[0].Freshness != "indexed_snapshot_unverified" {
		t.Fatalf("old snapshot lost or mislabeled: %v %v", rows, err)
	}
}

func TestCodeIndexSkippedReportIsBounded(t *testing.T) {
	var stats IndexStats
	for i := 0; i < 105; i++ {
		stats.recordSkipped(fmt.Sprintf("file-%d", i))
	}
	if stats.SkippedCount != 105 || len(stats.Skipped) != 100 {
		t.Fatalf("unexpected skipped summary: %+v", stats)
	}
}

func TestCodeIndexRemovedAncestorReplacedByFile(t *testing.T) {
	ci, err := OpenCodeIndex(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "source")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("package main\nfunc AncestorGoneMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatalf("refresh after directory replacement: %v", err)
	}
	rows, err := ci.Search("AncestorGoneMarker", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("removed source retained: %v %v", rows, err)
	}
}

func TestCodeIndexOverlappingRootsReturnUniqueRankedChunks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.db")
	ci, err := OpenCodeIndex(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ path, name string }{{filepath.Join(nested, "main.go"), "NestedUniqueMarker"}, {filepath.Join(root, "other.go"), "OtherUniqueMarker"}} {
		if err := os.WriteFile(fixture.path, []byte("package main\nfunc "+fixture.name+"() { /* CommonRankMarker */ }\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 6; i++ {
		path := filepath.Join(root, fmt.Sprintf("filler-%d.go", i))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("package main\nfunc Filler%d() {}\n", i)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	before, err := ci.Search("NestedUniqueMarker", 10)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial nested result: %v %v", before, err)
	}
	if _, err := ci.IndexDir(nested); err != nil {
		t.Fatal(err)
	}
	one, err := ci.Search("NestedUniqueMarker", 10)
	if err != nil || len(one) != 1 {
		t.Fatalf("nested chunk duplicated: %v %v", one, err)
	}
	if one[0].Rank != before[0].Rank {
		t.Fatalf("overlap changed corpus score: before=%g after=%g", before[0].Rank, one[0].Rank)
	}
	var owners, chunks int
	if err := ci.db.QueryRow("SELECT COUNT(*) FROM code_scope_paths WHERE path = ?", one[0].File).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if err := ci.db.QueryRow("SELECT COUNT(*) FROM code_ownership WHERE path = ?", one[0].File).Scan(&chunks); err != nil {
		t.Fatal(err)
	}
	if owners != 2 || chunks != 1 {
		t.Fatalf("membership/chunks = %d/%d, want 2/1", owners, chunks)
	}
	reopened, err := OpenCodeIndex(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.db.QueryRow("SELECT COUNT(*) FROM code_scope_paths WHERE path = ?", one[0].File).Scan(&owners); err != nil || owners != 2 {
		t.Fatalf("memberships lost after reopen: %d %v", owners, err)
	}
	rows, err := ci.Search("CommonRankMarker", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].File == rows[1].File {
		t.Fatalf("duplicates consumed limit: %+v", rows)
	}
	if rows[0].Rank > rows[1].Rank {
		t.Fatalf("results not in rank order: %+v", rows)
	}
}

func TestCodeIndexMigratesDraftMembershipsWithoutLosingRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE VIRTUAL TABLE code_fts_v2 USING fts5(file,name,kind,content,tokenize='porter unicode61');
		CREATE TABLE code_meta_v2(rowid INTEGER PRIMARY KEY,start_line INTEGER,end_line INTEGER,tokens INTEGER);
		CREATE TABLE code_ownership(rowid INTEGER PRIMARY KEY,scope TEXT NOT NULL,path TEXT NOT NULL);
		INSERT INTO code_fts_v2(rowid,file,name,kind,content) VALUES (1,'/fixture/main.go','DraftMarker','function','DraftMarker');
		INSERT INTO code_meta_v2(rowid,start_line,end_line,tokens) VALUES (1,1,1,1);
		INSERT INTO code_ownership(rowid,scope,path) VALUES (1,'dir:/fixture','/fixture/main.go');`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ci, err := OpenCodeIndex(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	var count int
	if err := ci.db.QueryRow("SELECT COUNT(*) FROM code_scope_paths WHERE path = ?", "/fixture/main.go").Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration memberships: %d %v", count, err)
	}
	rows, err := ci.Search("DraftMarker", 10)
	if err != nil || len(rows) != 1 || rows[0].Legacy {
		t.Fatalf("migration lost draft row: %v %v", rows, err)
	}
}

func TestCodeIndexUpgradesLegacySchemaWithoutLosingRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE VIRTUAL TABLE code_fts USING fts5(file,name,kind,content,tokenize='porter unicode61');
		CREATE TABLE code_meta(rowid INTEGER PRIMARY KEY,start_line INTEGER,end_line INTEGER,tokens INTEGER DEFAULT 0,indexed_at TEXT DEFAULT (datetime('now')));
		CREATE TABLE code_files(path TEXT PRIMARY KEY,mod_time INTEGER,indexed_at TEXT DEFAULT (datetime('now')));
		INSERT INTO code_fts(rowid,file,name,kind,content) VALUES (1,'main.go','LegacyUpgradeMarker','function','LegacyUpgradeMarker');
		INSERT INTO code_meta(rowid,start_line,end_line,tokens) VALUES (1,1,1,1);
		INSERT INTO code_files(path,mod_time) VALUES ('main.go',1);`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ci, err := OpenCodeIndex(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	rows, err := ci.Search("LegacyUpgradeMarker", 10)
	if err != nil || len(rows) != 1 || !rows[0].Legacy || rows[0].Freshness != "legacy_origin_unverified" {
		t.Fatalf("legacy upgrade lost or mislabeled: %v %v", rows, err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc FreshUpgradeMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.IndexDir(root); err != nil {
		t.Fatal(err)
	}
	rows, err = ci.Search("LegacyUpgradeMarker", 10)
	if err != nil || len(rows) != 1 || !rows[0].Legacy {
		t.Fatalf("legacy rows erased by project reindex: %v %v", rows, err)
	}
	rows, err = ci.Search("FreshUpgradeMarker", 10)
	if err != nil || len(rows) != 1 || rows[0].Legacy {
		t.Fatalf("fresh index missing: %v %v", rows, err)
	}
}

func TestCodeIndexConcurrentWritersWaitForTransaction(t *testing.T) {
	db := filepath.Join(t.TempDir(), "index.db")
	first, err := OpenCodeIndex(db)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenCodeIndex(db)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	tx, err := first.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE code_ownership SET scope = scope WHERE rowid = -1`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc ConcurrentMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := second.IndexDir(root); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("writer did not wait: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("writer did not finish")
	}
}

func TestCodeIndexConcurrentProcessWaitsForTransaction(t *testing.T) {
	if os.Getenv("SIRSI_INDEX_PROCESS_FIXTURE") == "child" && len(os.Args) == 2 && os.Args[1] == "-test.run=^TestCodeIndexConcurrentProcessWaitsForTransaction$" {
		ci, err := OpenCodeIndex(os.Getenv("SIRSI_INDEX_FIXTURE_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer ci.Close()
		fmt.Println("fixture-ready")
		if _, err := bufio.NewReader(os.Stdin).ReadByte(); err != nil {
			t.Fatal(err)
		}
		if _, err := ci.IndexDir(os.Getenv("SIRSI_INDEX_FIXTURE_ROOT")); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "index.db")
	root := filepath.Join(dir, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc ProcessMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ci, err := OpenCodeIndex(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ci.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodeIndexConcurrentProcessWaitsForTransaction$")
	cmd.Env = append(os.Environ(), "SIRSI_INDEX_PROCESS_FIXTURE=child", "SIRSI_INDEX_FIXTURE_DB="+db, "SIRSI_INDEX_FIXTURE_ROOT="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || ready != "fixture-ready\n" {
		t.Fatalf("child readiness %q: %v", ready, err)
	}
	tx, err := ci.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE code_ownership SET scope = scope WHERE rowid = -1`); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("child did not wait: %v %s", err, stderr.String())
	case <-time.After(150 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("child failed: %v %s", err, stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("child timed out")
	}
}
