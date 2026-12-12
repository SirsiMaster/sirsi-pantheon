package routerstore

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Generic state writes must never manufacture or replace import evidence.
const importReceiptPrefix = "router-import-receipt:"

const importAuthorityKey = importReceiptPrefix + "authority"

// ImportAuthorityID returns the durable logical ledger identity used to bind
// import batches. It does not distinguish independently diverged clones.
func (s *SQLiteStore) ImportAuthorityID() (string, error) {
	candidate, err := newToken()
	if err != nil {
		return "", err
	}
	var id string
	err = s.withTx(func(tx *txHandle) error {
		if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, importAuthorityKey, candidate); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&id)
	})
	if err != nil {
		return "", fmt.Errorf("routerstore: import authority identity: %w", err)
	}
	if err := ValidateImportBatchID(id); err != nil {
		return "", fmt.Errorf("routerstore: corrupt import authority identity: %w", err)
	}
	return id, nil
}

// NewImportBatchID creates an identity that must be retained before dispatch.
func NewImportBatchID() (string, error) { return newToken() }

// ValidateImportBatchID checks the stable public batch identity format.
func ValidateImportBatchID(batchID string) error {
	decoded, err := hex.DecodeString(batchID)
	if len(batchID) != 32 || err != nil || hex.EncodeToString(decoded) != batchID {
		return fmt.Errorf("%w: import batch ID must be 32 lowercase hexadecimal characters", ErrInvalidInput)
	}
	return nil
}

// ImportReceipt is the durable cursor for one caller-chosen batch identity.
// Incomplete means either still running or interrupted; it is not a liveness
// claim. The content digest binds the identity to the exact ordered input.
type ImportReceipt struct {
	BatchID     string `json:"batch_id"`
	AuthorityID string `json:"authority_id"`
	InputSHA256 string `json:"input_sha256"`
	Total       int    `json:"total"`
	Next        int    `json:"next"`
	State       string `json:"state"`
	Inserted    int    `json:"inserted"`
	Unchanged   int    `json:"unchanged"`
	Conflicts   int    `json:"conflicts"`
	Invalid     int    `json:"invalid"`
	Agent       string `json:"agent"`
	Host        string `json:"host"`
	SessionID   string `json:"session_id"`
	ThreadID    string `json:"thread_id"`
}

// reserveImportReceipt is an internal helper that binds the batch to this
// ledger. Remote imports supply their previously retained authority explicitly.
func (s *SQLiteStore) reserveImportReceipt(batchID string, items []Item, actor AudienceEntry) (ImportReceipt, bool, error) {
	authorityID, err := s.ImportAuthorityID()
	if err != nil {
		return ImportReceipt{}, false, err
	}
	return s.reserveImportReceiptForAuthority(batchID, authorityID, items, actor)
}

func (s *SQLiteStore) reserveImportReceiptForAuthority(batchID, authorityID string, items []Item, actor AudienceEntry) (ImportReceipt, bool, error) {
	var result ImportReceipt
	if err := ValidateImportBatchID(batchID); err != nil {
		return result, false, err
	}
	if err := ValidateImportBatchID(authorityID); err != nil {
		return result, false, fmt.Errorf("routerstore: invalid import authority: %w", err)
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return result, false, fmt.Errorf("routerstore: encode import: %w", err)
	}
	sum := sha256.Sum256(payload)
	initial := ImportReceipt{BatchID: batchID, AuthorityID: authorityID, InputSHA256: hex.EncodeToString(sum[:]), Total: len(items), State: "incomplete", Agent: actor.Agent, Host: actor.Host, SessionID: actor.SessionID, ThreadID: actor.ThreadID}
	if initial.Total == 0 {
		initial.State = "complete"
	}
	encoded, err := json.Marshal(initial)
	if err != nil {
		return result, false, err
	}
	key := importReceiptPrefix + batchID
	var created bool
	err = s.withTx(func(tx *txHandle) error {
		created = false
		var currentAuthority string
		if e := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&currentAuthority); e != nil {
			return fmt.Errorf("routerstore: import authority unavailable: %w", e)
		}
		if currentAuthority != authorityID {
			return fmt.Errorf("%w: import authority does not match retained batch", ErrInvalidInput)
		}
		res, e := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, key, string(encoded))
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		created = n == 1
		var raw string
		if e = tx.QueryRow(`SELECT value FROM state WHERE key = ?`, key).Scan(&raw); e != nil {
			return e
		}
		var stored ImportReceipt
		if e = json.Unmarshal([]byte(raw), &stored); e != nil {
			return fmt.Errorf("routerstore: invalid stored import receipt: %w", e)
		}
		if stored.BatchID != batchID || stored.AuthorityID != authorityID || stored.InputSHA256 != initial.InputSHA256 || stored.Total != initial.Total {
			return fmt.Errorf("%w: import batch identity already binds different input", ErrInvalidInput)
		}
		result = stored
		return nil
	})
	if err != nil {
		return ImportReceipt{}, false, err
	}
	return result, created, nil
}

// ImportReceiptItem is one durable decision. It contains no message body.
type ImportReceiptItem struct {
	Index       int    `json:"index"`
	ItemID      string `json:"item_id"`
	InputSHA256 string `json:"input_sha256"`
	Outcome     string `json:"outcome"`
	Agent       string `json:"agent"`
	Host        string `json:"host"`
	SessionID   string `json:"session_id"`
	ThreadID    string `json:"thread_id"`
}

// applyImportReceiptItem is an internal storage primitive. Its caller must
// first verify that digest binds the complete ordered input and pass the item
// at index from that input. It atomically inserts, records the decision and
// advances the cursor. A repeated index returns its original decision.
func (s *SQLiteStore) applyImportReceiptItem(batchID, digest string, index int, item Item) (ImportReceiptItem, error) {
	return s.applyImportReceiptItemAs(batchID, digest, index, item, AudienceEntry{})
}

func (s *SQLiteStore) applyImportReceiptItemAs(batchID, digest string, index int, item Item, actor AudienceEntry) (ImportReceiptItem, error) {
	return s.applyImportReceiptItemWithDependency(batchID, digest, index, item, nil, actor)
}

func (s *SQLiteStore) applyImportReceiptItemWithDependency(batchID, digest string, index int, item Item, dependency *Item, actor AudienceEntry) (ImportReceiptItem, error) {
	var result ImportReceiptItem
	if err := ValidateImportBatchID(batchID); err != nil {
		return result, err
	}
	if index < 0 {
		return result, fmt.Errorf("%w: negative import index", ErrInvalidInput)
	}
	encodedItem, err := json.Marshal(item)
	if err != nil {
		return result, err
	}
	itemHash := sha256.Sum256(encodedItem)
	recordKey := fmt.Sprintf("%s%s:item:%012d", importReceiptPrefix, batchID, index)
	metaKey := importReceiptPrefix + batchID
	err = s.withTx(func(tx *txHandle) error {
		// A write acquires SQLite's writer lock and PostgreSQL's row lock before
		// reading the cursor, including across separate service processes.
		lock, e := tx.Exec(`UPDATE state SET value=value WHERE key=?`, metaKey)
		if e != nil {
			return e
		}
		n, e := lock.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return fmt.Errorf("%w: import batch not found", ErrInvalidInput)
		}
		var raw string
		if e = tx.QueryRow(`SELECT value FROM state WHERE key=?`, metaKey).Scan(&raw); e != nil {
			return e
		}
		var meta ImportReceipt
		if e = json.Unmarshal([]byte(raw), &meta); e != nil {
			return e
		}
		if meta.BatchID != batchID || meta.InputSHA256 != digest || index >= meta.Total {
			return fmt.Errorf("%w: import batch or index mismatch", ErrInvalidInput)
		}
		expectedHash := hex.EncodeToString(itemHash[:])
		if index < meta.Next {
			var prior string
			if e = tx.QueryRow(`SELECT value FROM state WHERE key=?`, recordKey).Scan(&prior); e != nil {
				return e
			}
			if e = json.Unmarshal([]byte(prior), &result); e != nil {
				return e
			}
			if result.Index != index || result.ItemID != item.ID || result.InputSHA256 != expectedHash {
				return fmt.Errorf("%w: replayed import item differs", ErrInvalidInput)
			}
			return nil
		}
		if index != meta.Next || meta.State != "incomplete" {
			return fmt.Errorf("%w: import index is not next", ErrInvalidInput)
		}
		normalized := item
		if normalized.Status == "" {
			normalized.Status = "open"
		}
		result = ImportReceiptItem{Index: index, ItemID: item.ID, InputSHA256: expectedHash, Agent: actor.Agent, Host: actor.Host, SessionID: actor.SessionID, ThreadID: actor.ThreadID}
		switch {
		case strings.TrimSpace(normalized.ID) == "":
			result.Outcome = "invalid-id"
		case !validStatus(normalized.Status):
			result.Outcome = "invalid-status"
		case normalized.BlockedBy != "":
			if dependency == nil || dependency.ID != normalized.BlockedBy {
				result.Outcome = "conflict"
				break
			}
			expected := *dependency
			if expected.Status == "" {
				expected.Status = "open"
			}
			existing, e := scanItem(tx.QueryRow(`SELECT `+itemCols+` FROM items WHERE id=?`+s.dialect().forUpdate, expected.ID).Scan)
			if errors.Is(e, sql.ErrNoRows) || (e == nil && existing != expected) {
				result.Outcome = "conflict"
				break
			}
			if e != nil {
				return e
			}
			fallthrough
		default:
			q := `INSERT INTO items (` + itemCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`
			r, e := tx.Exec(q, normalized.ID, normalized.From, normalized.To, normalized.Title, normalized.Type, normalized.Status, normalized.Opened, normalized.Closed, normalized.Instructions, normalized.Result, normalized.WakeStatus, normalized.WakeAttemptedAt, normalized.WakeAdapter, normalized.WakeError, normalized.BlockedBy, normalized.AckedAt)
			if e != nil {
				return e
			}
			count, e := r.RowsAffected()
			if e != nil {
				return e
			}
			if count == 1 {
				result.Outcome = "inserted"
			} else {
				existing, e := scanItem(tx.QueryRow(`SELECT `+itemCols+` FROM items WHERE id=?`, normalized.ID).Scan)
				if e != nil {
					return e
				}
				if existing == normalized {
					result.Outcome = "unchanged"
				} else {
					result.Outcome = "conflict"
				}
			}
		}
		entry, e := json.Marshal(result)
		if e != nil {
			return e
		}
		if _, e = tx.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, recordKey, string(entry)); e != nil {
			return e
		}
		switch result.Outcome {
		case "inserted":
			meta.Inserted++
		case "unchanged":
			meta.Unchanged++
		case "conflict":
			meta.Conflicts++
		case "invalid-id", "invalid-status":
			meta.Invalid++
		default:
			return fmt.Errorf("routerstore: unknown import outcome")
		}
		meta.Next++
		if meta.Next == meta.Total {
			meta.State = "complete"
		}
		next, e := json.Marshal(meta)
		if e != nil {
			return e
		}
		_, e = tx.Exec(`UPDATE state SET value=? WHERE key=?`, string(next), metaKey)
		return e
	})
	if err != nil {
		return ImportReceiptItem{}, fmt.Errorf("routerstore: import item receipt: %w", err)
	}
	return result, nil
}

// ImportReceiptPage is a bounded snapshot of a batch and its recorded items.
// Incomplete means execution may be running or interrupted; it does not claim
// the process is alive. From is the zero-based index of the first item.
type ImportReceiptPage struct {
	Receipt ImportReceipt       `json:"receipt"`
	From    int                 `json:"from"`
	Items   []ImportReceiptItem `json:"items"`
	HasMore bool                `json:"has_more"`
}

// ImportReceiptPage reads a bounded page in one SQL statement, so its cursor
// and items share the same database snapshot. It does not acquire a write lock.
func (s *SQLiteStore) ImportReceiptPage(batchID string, from, limit int) (ImportReceiptPage, error) {
	page := ImportReceiptPage{From: from, Items: []ImportReceiptItem{}}
	if err := ValidateImportBatchID(batchID); err != nil {
		return page, err
	}
	if from < 0 || limit < 1 || limit > 100 || uint64(from)+uint64(limit) > 999999999999 {
		return page, fmt.Errorf("%w: invalid import receipt page", ErrInvalidInput)
	}
	metaKey := importReceiptPrefix + batchID
	itemPrefix := metaKey + ":item:"
	lo := fmt.Sprintf("%s%012d", itemPrefix, from)
	hi := fmt.Sprintf("%s%012d", itemPrefix, uint64(from)+uint64(limit))
	rows, err := s.db.Query(`SELECT key,value FROM state WHERE key=? OR (key>=? AND key<?) ORDER BY key`, metaKey, lo, hi)
	if err != nil {
		return page, fmt.Errorf("routerstore: read import receipt: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return page, err
		}
		if key == metaKey {
			if err := json.Unmarshal([]byte(raw), &page.Receipt); err != nil {
				return page, fmt.Errorf("routerstore: invalid import receipt: %w", err)
			}
			found = true
			continue
		}
		var item ImportReceiptItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return page, fmt.Errorf("routerstore: invalid import item receipt: %w", err)
		}
		if key != fmt.Sprintf("%s%012d", itemPrefix, item.Index) || item.Index != from+len(page.Items) {
			return page, fmt.Errorf("routerstore: import receipt item sequence is invalid")
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if !found {
		return page, ErrNotFound
	}
	r := page.Receipt
	if r.BatchID != batchID || ValidateImportBatchID(r.AuthorityID) != nil || r.Total < 0 || r.Next < 0 || r.Next > r.Total || (r.State != "complete" && r.State != "incomplete") || (r.State == "complete") != (r.Next == r.Total) {
		return page, fmt.Errorf("routerstore: invalid import receipt cursor")
	}
	remaining := r.Next
	for _, count := range []int{r.Inserted, r.Unchanged, r.Conflicts, r.Invalid} {
		if count < 0 || count > remaining {
			return page, fmt.Errorf("routerstore: invalid import receipt counts")
		}
		remaining -= count
	}
	if remaining != 0 {
		return page, fmt.Errorf("routerstore: invalid import receipt counts")
	}
	if from > r.Next {
		return page, fmt.Errorf("%w: import receipt page starts after recorded items", ErrInvalidInput)
	}
	expected := r.Next - from
	if expected > limit {
		expected = limit
	}
	if len(page.Items) != expected {
		return page, fmt.Errorf("routerstore: import receipt is missing item outcomes")
	}
	page.HasMore = from+len(page.Items) < r.Next
	return page, nil
}
