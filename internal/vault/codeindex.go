package vault

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// CodeChunk is a piece of source code indexed for retrieval.
type CodeChunk struct {
	ID        int64   `json:"id"` // legacy row IDs are positive; owned row IDs are negative
	File      string  `json:"file"`
	StartLine int     `json:"startLine"`
	EndLine   int     `json:"endLine"`
	Kind      string  `json:"kind"`
	Name      string  `json:"name"`
	Content   string  `json:"content"`
	Tokens    int     `json:"tokens"`
	Rank      float64 `json:"rank,omitempty"`
	Legacy    bool    `json:"legacy,omitempty"`
	Freshness string  `json:"freshness,omitempty"`
}

// IndexStats holds metrics about the indexing operation.
type IndexStats struct {
	FilesIndexed  int      `json:"filesIndexed"`
	ChunksCreated int      `json:"chunksCreated"`
	TotalTokens   int64    `json:"totalTokens"`
	Duration      string   `json:"duration"`
	Skipped       []string `json:"skipped,omitempty"`
	SkippedCount  int      `json:"skippedCount,omitempty"`
}

func (s *IndexStats) recordSkipped(path string) {
	s.SkippedCount++
	if len(s.Skipped) < 100 {
		s.Skipped = append(s.Skipped, path)
	}
}

// CodeIndex manages the FTS5-backed code search index.
type CodeIndex struct {
	db   *sql.DB
	path string
}

// DefaultCodeIndexPath returns the default code index path.
func DefaultCodeIndexPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "sirsi", "vault", "codeindex.db")
}

// OpenCodeIndex opens or creates the code index database.
func OpenCodeIndex(path string) (*CodeIndex, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create code index dir: %w", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open code index db: %w", err)
	}
	// PRAGMAs are per connection. Keep one connection per Store so the
	// timeout is applied to all of its transactions.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set busy timeout: %w", err)
	}

	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set WAL mode: %w", err)
	}

	if err := initCodeSchema(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("init code schema: %w", err)
	}

	return &CodeIndex{db: db, path: path}, nil
}

func initCodeSchema(db *sql.DB) error {
	var hadMemberships int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'code_scope_paths'").Scan(&hadMemberships); err != nil {
		return err
	}
	schema := `
		CREATE VIRTUAL TABLE IF NOT EXISTS code_fts USING fts5(
			file,
			name,
			kind,
			content,
			tokenize = 'porter unicode61'
		);
		CREATE TABLE IF NOT EXISTS code_meta (
			rowid INTEGER PRIMARY KEY,
			start_line INTEGER,
			end_line INTEGER,
			tokens INTEGER DEFAULT 0,
			indexed_at TEXT DEFAULT (datetime('now'))
		);
		CREATE VIRTUAL TABLE IF NOT EXISTS code_fts_v2 USING fts5(
			file, name, kind, content, tokenize = 'porter unicode61'
		);
		CREATE TABLE IF NOT EXISTS code_meta_v2 (
			rowid INTEGER PRIMARY KEY, start_line INTEGER, end_line INTEGER,
			tokens INTEGER DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS code_ownership (
			rowid INTEGER PRIMARY KEY,
			scope TEXT NOT NULL,
			path TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS code_ownership_scope ON code_ownership(scope);
		CREATE INDEX IF NOT EXISTS code_ownership_path ON code_ownership(path);
		CREATE TABLE IF NOT EXISTS code_scope_paths (
			path TEXT NOT NULL, scope TEXT NOT NULL, PRIMARY KEY(path, scope)
		);
		CREATE TABLE IF NOT EXISTS code_files (
			path TEXT PRIMARY KEY,
			mod_time INTEGER,
			indexed_at TEXT DEFAULT (datetime('now'))
		);
	`
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if hadMemberships == 0 {
		if _, err := tx.Exec("INSERT OR IGNORE INTO code_scope_paths(path, scope) SELECT DISTINCT path, scope FROM code_ownership"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// sourceExtensions lists file extensions we index.
var sourceExtensions = map[string]bool{
	".go":    true,
	".py":    true,
	".js":    true,
	".ts":    true,
	".tsx":   true,
	".jsx":   true,
	".rs":    true,
	".java":  true,
	".c":     true,
	".h":     true,
	".cpp":   true,
	".rb":    true,
	".swift": true,
	".kt":    true,
	".yaml":  true,
	".yml":   true,
	".toml":  true,
	".sql":   true,
	".sh":    true,
	".md":    true,
}

// skipDirs lists directories to skip during indexing.
var skipDirs = map[string]bool{
	"node_modules": true,
	".git":         true,
	"vendor":       true,
	"dist":         true,
	".thoth":       true,
	"__pycache__":  true,
	".next":        true,
	"build":        true,
	"target":       true,
}

// IndexDir atomically replaces the index for one canonical project root. Legacy
// rows have no reliable root attribution and remain visible as unverified.
func (ci *CodeIndex) IndexDir(root string) (*IndexStats, error) {
	start := time.Now()
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve index root: %w", err)
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve index root: %w", err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, fmt.Errorf("stat index root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("index root is not a directory: %s", absolute)
	}
	scope := "dir:" + absolute
	tx, err := ci.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin index: %w", err)
	}
	defer tx.Rollback()
	// Acquire the writer lock before any reads, avoiding a stale WAL snapshot
	// upgrade when another process is already indexing the same database.
	if _, err := tx.Exec("UPDATE code_ownership SET scope = scope WHERE rowid = -1"); err != nil {
		return nil, fmt.Errorf("acquire index writer: %w", err)
	}
	previous, err := ownedPathsUnderRoot(tx, absolute)
	if err != nil {
		return nil, err
	}
	stats := &IndexStats{}
	err = filepath.Walk(absolute, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", path, walkErr)
		}
		if info.IsDir() {
			if path != absolute && skipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !sourceExtensions[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			stats.recordSkipped(path)
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("cannot index non-regular source %s; previous snapshot retained", path)
		}
		if info.Size() > 500*1024 {
			stats.recordSkipped(path)
			return nil
		}
		file, err := openCodeSource(path, info)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		content, readErr := io.ReadAll(io.LimitReader(file, 500*1024+1))
		closeErr := file.Close()
		if readErr != nil {
			return fmt.Errorf("read %s: %w", path, readErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", path, closeErr)
		}
		if len(content) > 500*1024 {
			return fmt.Errorf("file exceeded index limit while reading: %s", path)
		}
		chunks, err := chunkFile(path, content)
		if err != nil {
			return fmt.Errorf("chunk %s: %w", path, err)
		}
		if err := replaceOwnedFile(tx, scope, path, chunks); err != nil {
			return err
		}
		for _, chunk := range chunks {
			stats.ChunksCreated++
			stats.TotalTokens += int64(chunk.Tokens)
		}
		stats.FilesIndexed++
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A removed path can also belong to a nested indexed root. Its source no
	// longer exists, so retaining any of its owned snapshots would be stale.
	for _, path := range previous {
		if _, err := os.Lstat(path); isMissingCodePath(err) {
			if err := deleteOwnedFile(tx, path); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, fmt.Errorf("recheck indexed path %s: %w", path, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit index: %w", err)
	}
	stats.Duration = time.Since(start).String()
	return stats, nil
}

func ownedPathsUnderRoot(tx *sql.Tx, root string) ([]string, error) {
	rows, err := tx.Query("SELECT DISTINCT path FROM code_scope_paths")
	if err != nil {
		return nil, fmt.Errorf("list indexed paths: %w", err)
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			paths = append(paths, path)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return paths, nil
}

func deleteOwnedFile(tx *sql.Tx, path string) error {
	for _, q := range []string{
		"DELETE FROM code_fts_v2 WHERE rowid IN (SELECT rowid FROM code_ownership WHERE path = ?)",
		"DELETE FROM code_meta_v2 WHERE rowid IN (SELECT rowid FROM code_ownership WHERE path = ?)",
		"DELETE FROM code_ownership WHERE path = ?",
		"DELETE FROM code_scope_paths WHERE path = ?",
	} {
		if _, err := tx.Exec(q, path); err != nil {
			return fmt.Errorf("replace indexed file: %w", err)
		}
	}
	return nil
}

// Refreshing the same physical path also updates any overlapping project
// membership; unrelated paths and their owners remain untouched.
func replaceOwnedFile(tx *sql.Tx, preferred, path string, chunks []CodeChunk) error {
	rows, err := tx.Query("SELECT scope FROM code_scope_paths WHERE path = ?", path)
	if err != nil {
		return fmt.Errorf("read file ownership: %w", err)
	}
	scopes := map[string]bool{}
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			rows.Close()
			return err
		}
		if strings.HasPrefix(scope, "dir:") {
			scopes[scope] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if strings.HasPrefix(preferred, "dir:") || len(scopes) == 0 {
		scopes[preferred] = true
	}
	if err := deleteOwnedFile(tx, path); err != nil {
		return err
	}
	canonical := ""
	for scope := range scopes {
		if _, err := tx.Exec("INSERT INTO code_scope_paths(path, scope) VALUES (?, ?)", path, scope); err != nil {
			return fmt.Errorf("insert scope membership: %w", err)
		}
		if canonical == "" || scope < canonical {
			canonical = scope
		}
	}
	for _, chunk := range chunks {
		if err := insertOwnedChunk(tx, canonical, chunk); err != nil {
			return err
		}
	}
	return nil
}

func insertOwnedChunk(tx *sql.Tx, scope string, chunk CodeChunk) error {
	res, err := tx.Exec("INSERT INTO code_fts_v2(file, name, kind, content) VALUES (?, ?, ?, ?)", chunk.File, chunk.Name, chunk.Kind, chunk.Content)
	if err != nil {
		return fmt.Errorf("insert code chunk: %w", err)
	}
	rowid, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("code chunk identity: %w", err)
	}
	if _, err = tx.Exec("INSERT INTO code_meta_v2(rowid, start_line, end_line, tokens) VALUES (?, ?, ?, ?)", rowid, chunk.StartLine, chunk.EndLine, chunk.Tokens); err != nil {
		return fmt.Errorf("insert code metadata: %w", err)
	}
	if _, err = tx.Exec("INSERT INTO code_ownership(rowid, scope, path) VALUES (?, ?, ?)", rowid, scope, chunk.File); err != nil {
		return fmt.Errorf("insert code ownership: %w", err)
	}
	return nil
}

func chunkFile(path string, content []byte) ([]CodeChunk, error) {
	var chunker Chunker = &GenericChunker{MaxChunkLines: 50, Overlap: 25}
	if strings.EqualFold(filepath.Ext(path), ".go") {
		chunker = &GoChunker{}
	}
	return chunker.Chunk(path, content)
}

// IndexFile replaces the file snapshot while retaining its project memberships.
func (ci *CodeIndex) IndexFile(path string, content []byte) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve file: %w", err)
	}
	// Resolve symlinked ancestors even for an as-yet nonexistent file.
	if resolved, e := filepath.EvalSymlinks(absolute); e == nil {
		absolute = resolved
	} else if parent, e := filepath.EvalSymlinks(filepath.Dir(absolute)); e == nil {
		absolute = filepath.Join(parent, filepath.Base(absolute))
	}
	chunks, err := chunkFile(absolute, content)
	if err != nil {
		return fmt.Errorf("chunk file %s: %w", path, err)
	}
	tx, err := ci.db.Begin()
	if err != nil {
		return fmt.Errorf("begin index: %w", err)
	}
	defer tx.Rollback()
	scope := "file:" + absolute
	if err := replaceOwnedFile(tx, scope, absolute, chunks); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit index: %w", err)
	}
	return nil
}

// Search performs BM25-ranked full-text search over indexed code.
func (ci *CodeIndex) Search(query string, limit int) ([]CodeChunk, error) {
	if limit <= 0 {
		limit = 10
	}

	// Owned chunks are stored once per path, with separate scope memberships.
	// Choosing one owner also suppresses duplicates from earlier draft schemas.
	// Legacy rows remain separate because their ownership is unknowable.
	rows, err := ci.db.Query(`
        SELECT f.rowid, f.file, f.name, f.kind,
            snippet(code_fts, 3, '»', '«', '…', 40),
            m.start_line, m.end_line, m.tokens, rank, 1 AS legacy
        FROM code_fts f JOIN code_meta m ON m.rowid = f.rowid
        WHERE code_fts MATCH ?
        UNION ALL
		SELECT -f.rowid, f.file, f.name, f.kind,
            snippet(code_fts_v2, 3, '»', '«', '…', 40),
            m.start_line, m.end_line, m.tokens, rank, 0 AS legacy
        FROM code_fts_v2 f JOIN code_meta_v2 m ON m.rowid = f.rowid
        JOIN code_ownership o ON o.rowid = f.rowid
        WHERE code_fts_v2 MATCH ?
          AND o.scope = (SELECT MIN(o2.scope) FROM code_ownership o2 WHERE o2.path = o.path)
        ORDER BY rank LIMIT ?
    `, query, query, limit)
	if err != nil {
		return nil, fmt.Errorf("code search: %w", err)
	}
	defer rows.Close()

	var chunks []CodeChunk
	for rows.Next() {
		var c CodeChunk
		if err := rows.Scan(&c.ID, &c.File, &c.Name, &c.Kind, &c.Content, &c.StartLine, &c.EndLine, &c.Tokens, &c.Rank, &c.Legacy); err != nil {
			return nil, fmt.Errorf("scan code chunk: %w", err)
		}
		c.Freshness = "indexed_snapshot_unverified"
		if c.Legacy {
			c.Freshness = "legacy_origin_unverified"
		}
		chunks = append(chunks, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read code search: %w", err)
	}
	return chunks, nil
}

// Refresh re-indexes files that have changed since last index.
func (ci *CodeIndex) Refresh(root string) (*IndexStats, error) {
	return ci.IndexDir(root)
}

// Stats returns code index statistics.
func (ci *CodeIndex) Stats() (*IndexStats, error) {
	var stats IndexStats
	_ = ci.db.QueryRow("SELECT COUNT(DISTINCT file) FROM (SELECT file FROM code_fts UNION ALL SELECT file FROM code_fts_v2)").Scan(&stats.FilesIndexed)
	_ = ci.db.QueryRow("SELECT (SELECT COUNT(*) FROM code_fts) + (SELECT COUNT(*) FROM code_fts_v2)").Scan(&stats.ChunksCreated)
	return &stats, nil
}

// Close closes the code index database.
func (ci *CodeIndex) Close() error {
	return ci.db.Close()
}
