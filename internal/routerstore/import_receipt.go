package routerstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
