package routerstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Generic state writes must never manufacture or replace import evidence.
const importReceiptPrefix = "router-import-receipt:"

// importReceipt is the durable cursor for one caller-chosen batch identity.
// Incomplete means either still running or interrupted; it is not a liveness
// claim. The content digest binds the identity to the exact ordered input.
type importReceipt struct {
	BatchID     string `json:"batch_id"`
	InputSHA256 string `json:"input_sha256"`
	Total       int    `json:"total"`
	Next        int    `json:"next"`
	State       string `json:"state"`
	Agent       string `json:"agent"`
	Host        string `json:"host"`
	SessionID   string `json:"session_id"`
	ThreadID    string `json:"thread_id"`
}

// reserveImportReceipt is a storage primitive, not yet a served API. The
// caller must retain batchID before invoking a future import operation.
func (s *SQLiteStore) reserveImportReceipt(batchID string, items []Item, actor AudienceEntry) (importReceipt, bool, error) {
	var result importReceipt
	if len(batchID) != 32 {
		return result, false, fmt.Errorf("%w: import batch ID must be 32 lowercase hex characters", ErrInvalidInput)
	}
	rawID, err := hex.DecodeString(batchID)
	if err != nil || hex.EncodeToString(rawID) != batchID {
		return result, false, fmt.Errorf("%w: invalid import batch ID", ErrInvalidInput)
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return result, false, fmt.Errorf("routerstore: encode import: %w", err)
	}
	sum := sha256.Sum256(payload)
	initial := importReceipt{BatchID: batchID, InputSHA256: hex.EncodeToString(sum[:]), Total: len(items), State: "incomplete", Agent: actor.Agent, Host: actor.Host, SessionID: actor.SessionID, ThreadID: actor.ThreadID}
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
		var stored importReceipt
		if e = json.Unmarshal([]byte(raw), &stored); e != nil {
			return fmt.Errorf("routerstore: invalid stored import receipt: %w", e)
		}
		if stored.BatchID != batchID || stored.InputSHA256 != initial.InputSHA256 || stored.Total != initial.Total {
			return fmt.Errorf("%w: import batch identity already binds different input", ErrInvalidInput)
		}
		result = stored
		return nil
	})
	if err != nil {
		return importReceipt{}, false, err
	}
	return result, created, nil
}

// importReceiptItem is one durable decision. It contains no message body.
type importReceiptItem struct {
	Index       int    `json:"index"`
	ItemID      string `json:"item_id"`
	InputSHA256 string `json:"input_sha256"`
	Outcome     string `json:"outcome"`
}

// applyImportReceiptItem is an internal storage primitive. Its caller must
// first verify that digest binds the complete ordered input and pass the item
// at index from that input. It atomically inserts, records the decision and
// advances the cursor. A repeated index returns its original decision.
func (s *SQLiteStore) applyImportReceiptItem(batchID, digest string, index int, item Item) (importReceiptItem, error) {
	var result importReceiptItem
	if len(batchID) != 32 {
		return result, fmt.Errorf("%w: invalid import batch ID", ErrInvalidInput)
	}
	decoded, err := hex.DecodeString(batchID)
	if err != nil || hex.EncodeToString(decoded) != batchID {
		return result, fmt.Errorf("%w: invalid import batch ID", ErrInvalidInput)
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
		var meta importReceipt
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
		result = importReceiptItem{Index: index, ItemID: item.ID, InputSHA256: expectedHash}
		switch {
		case strings.TrimSpace(normalized.ID) == "":
			result.Outcome = "invalid-id"
		case !validStatus(normalized.Status):
			result.Outcome = "invalid-status"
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
		return importReceiptItem{}, fmt.Errorf("routerstore: import item receipt: %w", err)
	}
	return result, nil
}
