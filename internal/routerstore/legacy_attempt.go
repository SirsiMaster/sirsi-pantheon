package routerstore

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// A pending or completed attempt remains visible across process restarts.
// These are experimental internal primitives; callers must hold the same
// capture lock and establish ledger identity/recovery before reconciliation.
const legacyAttemptActiveKey = importReceiptPrefix + "local-legacy-active-v1"
const legacyAttemptPrefix = importReceiptPrefix + "local-legacy-attempt-v1:"

// ErrLegacyAttemptActive means a previous attempt must be reconciled before a
// new import can start; it does not by itself identify that attempt's outcome.
var ErrLegacyAttemptActive = errors.New("routerstore: previous local legacy import requires reconciliation")
var errLegacyReceiptTruncated = errors.New("routerstore: legacy receipt omitted failure positions")

type legacyAttempt struct {
	Version         int    `json:"version"`
	ID              string `json:"id"`
	Authority       string `json:"authority"`
	State           string `json:"state"`
	InputHash       string `json:"input_sha256"`
	Seen            int    `json:"seen"`
	Inserted        int    `json:"inserted"`
	Updated         int    `json:"updated"`
	ErrorCount      int    `json:"error_count"`
	FailureIndices  []int  `json:"failure_indices"`
	FailuresOmitted int    `json:"failures_omitted"`
}

const maxLegacyReceiptFailures = 2048

// failureIndicesFor only maps positions back to an exact matching snapshot.
// A digest alone cannot recover a snapshot that was not retained elsewhere.
func (a legacyAttempt) failureIndicesFor(items []Item) ([]int, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if _, err := decodeLegacyAttempt(string(raw), a.ID, a.Authority); err != nil {
		return nil, err
	}
	if a.State != "completed" || len(items) != a.Seen {
		return nil, errors.New("legacy attempt: completed matching snapshot required")
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != a.InputHash {
		return nil, errors.New("legacy attempt: snapshot digest mismatch")
	}
	if a.FailuresOmitted != 0 {
		return nil, errLegacyReceiptTruncated
	}
	return append([]int{}, a.FailureIndices...), nil
}

func decodeLegacyAttempt(raw, id, authority string) (legacyAttempt, error) {
	var a legacyAttempt
	if len(raw) > 65536 {
		return a, errors.New("legacy attempt: record too large")
	}
	d := json.NewDecoder(bytes.NewBufferString(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return a, errors.New("legacy attempt: expected object")
	}
	fields := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return a, fmt.Errorf("legacy attempt: invalid field: %w", err)
		}
		name, ok := key.(string)
		if !ok || fields[name] {
			return a, errors.New("legacy attempt: duplicate or invalid field")
		}
		fields[name] = true
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return a, fmt.Errorf("legacy attempt: invalid value: %w", err)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return a, errors.New("legacy attempt: null field")
		}
		if name == "failure_indices" {
			var entries []json.RawMessage
			if err := json.Unmarshal(value, &entries); err != nil {
				return a, fmt.Errorf("legacy attempt: invalid failure positions: %w", err)
			}
			for _, entry := range entries {
				if bytes.Equal(bytes.TrimSpace(entry), []byte("null")) {
					return a, errors.New("legacy attempt: null failure position")
				}
			}
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return a, errors.New("legacy attempt: malformed object")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return a, errors.New("legacy attempt: trailing data")
	}
	for _, key := range []string{"version", "id", "authority", "state", "input_sha256", "seen", "inserted", "updated", "error_count", "failure_indices", "failures_omitted"} {
		if !fields[key] {
			return a, fmt.Errorf("legacy attempt: missing field %s", key)
		}
	}
	if len(fields) != 11 {
		return a, errors.New("legacy attempt: unknown field")
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return a, fmt.Errorf("legacy attempt: invalid record: %w", err)
	}
	if a.Version != 1 || a.ID != id || a.Authority != authority || ValidateImportBatchID(a.ID) != nil || ValidateImportBatchID(a.Authority) != nil {
		return a, errors.New("legacy attempt: identity or version invalid")
	}
	if a.State != "pending" && a.State != "completed" && a.State != "aborted" {
		return a, errors.New("legacy attempt: invalid state")
	}
	if a.State == "completed" {
		decoded, err := hex.DecodeString(a.InputHash)
		if err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != a.InputHash || a.Seen < 0 || a.Inserted < 0 || a.Updated < 0 || a.ErrorCount < 0 || a.Inserted > a.Seen || a.Updated > a.Seen-a.Inserted || a.ErrorCount != a.Seen-a.Inserted-a.Updated {
			return a, errors.New("legacy attempt: invalid completion")
		}
		if len(a.FailureIndices) > maxLegacyReceiptFailures || a.FailuresOmitted < 0 || len(a.FailureIndices) > a.ErrorCount || a.FailuresOmitted != a.ErrorCount-len(a.FailureIndices) {
			return a, errors.New("legacy attempt: invalid failure count")
		}
		previous := -1
		for _, index := range a.FailureIndices {
			if index <= previous || index >= a.Seen {
				return a, errors.New("legacy attempt: invalid failure index")
			}
			previous = index
		}
	} else if a.InputHash != "" || a.Seen != 0 || a.Inserted != 0 || a.Updated != 0 || a.ErrorCount != 0 || len(a.FailureIndices) != 0 || a.FailuresOmitted != 0 {
		return a, errors.New("legacy attempt: unexpected incomplete fields")
	}
	return a, nil
}

// reserveLegacyAttempt requires the caller to hold the capture lock. The
// protected active pointer and its pending record are committed together.
func (s *SQLiteStore) reserveLegacyAttempt() (legacyAttempt, error) {
	var out legacyAttempt
	if s.dialect().name != "sqlite" {
		return out, fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	id, err := newToken()
	if err != nil {
		return out, err
	}
	authorityCandidate, err := newToken()
	if err != nil {
		return out, err
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		out = legacyAttempt{}
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		if err := requireLegacyAuthority(tx, legacyFiles); err != nil {
			return err
		}
		var active string
		err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptActiveKey).Scan(&active)
		if err == nil {
			return ErrLegacyAttemptActive
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, importAuthorityKey, authorityCandidate); err != nil {
			return err
		}
		var authority string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
			return err
		}
		if err := ValidateImportBatchID(authority); err != nil {
			return fmt.Errorf("legacy attempt: invalid authority: %w", err)
		}
		out = legacyAttempt{Version: 1, ID: id, Authority: authority, State: "pending", FailureIndices: []int{}}
		encoded, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAttemptPrefix+id, string(encoded)); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAttemptActiveKey, id)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrLegacyTransactionUncertain) {
			if out.ID == "" {
				out.ID = id
			}
			return out, fmt.Errorf("legacy attempt: reservation %s outcome uncertain: %w", id, err)
		}
		return legacyAttempt{}, fmt.Errorf("legacy attempt: reserve: %w", err)
	}
	return out, nil
}

// loadLegacyAttemptTx observes a specific active attempt under a SQLite writer
// transaction. A pending record alone does not establish a previous outcome:
// the caller must also establish lock custody and a recovered, unchanged ledger.
func loadLegacyAttemptTx(tx *txHandle) (legacyAttempt, error) {
	var out legacyAttempt
	if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
		return out, err
	}
	if err := requireLegacyAuthority(tx, legacyFiles); err != nil {
		return out, err
	}
	var id, authority, raw string
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptActiveKey).Scan(&id); err != nil {
		return out, err
	}
	if err := ValidateImportBatchID(id); err != nil {
		return out, fmt.Errorf("legacy attempt: invalid active pointer: %w", err)
	}
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
		return out, err
	}
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptPrefix+id).Scan(&raw); err != nil {
		return out, err
	}
	return decodeLegacyAttempt(raw, id, authority)
}

type legacyAttemptReadback struct {
	Attempt legacyAttempt
	// Empty means none. A different ID points to another structurally valid record.
	// This is an observation, not a reservation for a new attempt.
	ActiveID string
}

// readLegacyAttemptByIDTx supports uncertain acknowledgement readback after the
// active pointer was removed. The caller still must establish ledger lineage.
func readLegacyAttemptByIDTx(tx *txHandle, id, authority string) (legacyAttemptReadback, error) {
	var out legacyAttemptReadback
	if ValidateImportBatchID(id) != nil || ValidateImportBatchID(authority) != nil {
		return out, errors.New("legacy attempt: invalid readback identity")
	}
	if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
		return out, err
	}
	var mode string
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
		return out, err
	}
	if mode != legacyFiles && mode != legacyStore {
		return out, errors.New("legacy attempt: invalid authority mode")
	}
	var actualAuthority, raw string
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&actualAuthority); err != nil {
		return out, err
	}
	if actualAuthority != authority {
		return out, errors.New("legacy attempt: readback authority mismatch")
	}
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptPrefix+id).Scan(&raw); err != nil {
		return out, err
	}
	attempt, err := decodeLegacyAttempt(raw, id, authority)
	if err != nil {
		return out, err
	}
	out.Attempt = attempt
	var activeID string
	err = tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptActiveKey).Scan(&activeID)
	if errors.Is(err, sql.ErrNoRows) {
		if attempt.State == "pending" {
			return out, errors.New("legacy attempt: pending record lacks active pointer")
		}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err := ValidateImportBatchID(activeID); err != nil {
		return out, fmt.Errorf("legacy attempt: invalid active pointer: %w", err)
	}
	if mode == legacyStore {
		return out, errors.New("legacy attempt: active pointer conflicts with store authority")
	}
	if activeID != id && attempt.State == "pending" {
		return out, errors.New("legacy attempt: pending record is not active")
	}
	if activeID == id && attempt.State == "aborted" {
		return out, errors.New("legacy attempt: aborted record remains active")
	}
	if activeID != id {
		var otherRaw string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptPrefix+activeID).Scan(&otherRaw); err != nil {
			return out, fmt.Errorf("legacy attempt: other active record unavailable: %w", err)
		}
		other, err := decodeLegacyAttempt(otherRaw, activeID, authority)
		if err != nil {
			return out, fmt.Errorf("legacy attempt: other active record invalid: %w", err)
		}
		if other.State == "aborted" {
			return out, errors.New("legacy attempt: other active record is aborted")
		}
	}
	out.ActiveID = activeID
	return out, nil
}

// completeLegacyAttemptTx must run in the transaction that wrote the items.
// It retains only a content digest and counts, not item bodies or error text.
func completeLegacyAttemptTx(tx *txHandle, id, authority string, items []Item, rep BackfillReport, failureIndices []int) error {
	if rep.Seen != len(items) || rep.Unchanged != 0 {
		return errors.New("legacy attempt: report does not match input")
	}
	if len(failureIndices) != len(rep.Errors) {
		return errors.New("legacy attempt: failure indices do not match report")
	}
	previous := -1
	for _, index := range failureIndices {
		if index <= previous || index >= len(items) {
			return errors.New("legacy attempt: invalid failure index")
		}
		previous = index
	}
	a, err := loadLegacyAttemptTx(tx)
	if err != nil {
		return err
	}
	if a.ID != id || a.Authority != authority || a.State != "pending" {
		return errors.New("legacy attempt: active attempt mismatch")
	}
	encodedItems, err := json.Marshal(items)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(encodedItems)
	a.State, a.InputHash = "completed", hex.EncodeToString(sum[:])
	a.Seen, a.Inserted, a.Updated, a.ErrorCount = rep.Seen, rep.Inserted, rep.Updated, len(rep.Errors)
	retained := len(failureIndices)
	if retained > maxLegacyReceiptFailures {
		retained = maxLegacyReceiptFailures
	}
	a.FailureIndices = append([]int{}, failureIndices[:retained]...)
	a.FailuresOmitted = len(failureIndices) - retained
	encoded, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if _, err := decodeLegacyAttempt(string(encoded), id, authority); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE state SET value=? WHERE key=?`, string(encoded), legacyAttemptPrefix+id)
	return err
}

// acknowledgeLegacyAttemptTx retires the active pointer but preserves the
// attempt record. A pending attempt is marked aborted only after the caller
// has independently established exclusive capture-lock custody, recovery and
// the same database lineage. This primitive cannot establish those facts.
func acknowledgeLegacyAttemptTx(tx *txHandle, id, authority string) error {
	a, err := loadLegacyAttemptTx(tx)
	if err != nil {
		return err
	}
	if a.ID != id || a.Authority != authority {
		return errors.New("legacy attempt: acknowledgement identity mismatch")
	}
	if a.State == "pending" {
		a.State = "aborted"
		encoded, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE state SET value=? WHERE key=?`, string(encoded), legacyAttemptPrefix+id); err != nil {
			return err
		}
	} else if a.State != "completed" {
		return errors.New("legacy attempt: active record has invalid disposition")
	}
	res, err := tx.Exec(`DELETE FROM state WHERE key=? AND value=?`, legacyAttemptActiveKey, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("legacy attempt: active pointer changed")
	}
	return nil
}
