package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// LegacyReceiptInspection is an observation of one retained local attempt.
// ActiveAttemptID may identify a different attempt. It is not a reservation,
// proof that a result was delivered, or proof of database lineage after restore.
type LegacyReceiptInspection struct {
	AttemptID       string `json:"attempt_id"`
	AuthorityID     string `json:"authority_id"`
	State           string `json:"state"`
	InputSHA256     string `json:"input_sha256"`
	Seen            int    `json:"seen"`
	Inserted        int    `json:"inserted"`
	Updated         int    `json:"updated"`
	ErrorCount      int    `json:"error_count"`
	FailureIndices  []int  `json:"failure_indices"`
	FailuresOmitted int    `json:"failures_omitted"`
	ActiveAttemptID string `json:"active_attempt_id"`
}

// InspectLegacyAttempt serializes with cooperating local importers and takes a
// SQLite writer boundary for a consistent observation. It does not acknowledge
// or recover an attempt. Callers must independently verify ledger lineage.
func (s *SQLiteStore) InspectLegacyAttempt(id string) (view LegacyReceiptInspection, resultErr error) {
	view, _, resultErr = s.inspectLegacyAttempt(id, false)
	return view, resultErr
}

// InspectActiveLegacyAttempt discovers an active attempt after a caller loses
// its ID. A false result means only that no active pointer was observed; it
// does not rule out orphaned records or previously acknowledged receipts. It
// is not a reservation or proof of lineage after restore. Discard the view
// whenever an error is returned.
func (s *SQLiteStore) InspectActiveLegacyAttempt() (view LegacyReceiptInspection, found bool, resultErr error) {
	return s.inspectLegacyAttempt("", true)
}

func (s *SQLiteStore) inspectLegacyAttempt(id string, active bool) (view LegacyReceiptInspection, found bool, resultErr error) {
	if s.dialect().name != "sqlite" {
		return view, false, fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	if !active {
		if err := ValidateImportBatchID(id); err != nil {
			return view, false, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := lockLegacyCapture(ctx, s.path)
	if err != nil {
		return view, false, err
	}
	defer func() {
		if err := lock.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("legacy inspection lock close: %w", err))
		}
	}()
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		view = LegacyReceiptInspection{}
		found = false
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
			return err
		}
		if mode != legacyFiles && mode != legacyStore {
			return errors.New("legacy inspection: invalid authority mode")
		}
		lookupID := id
		if active {
			err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptActiveKey).Scan(&lookupID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		var authority string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
			return err
		}
		readback, err := readLegacyAttemptByIDTx(tx, lookupID, authority)
		if err != nil {
			return err
		}
		a := readback.Attempt
		view = LegacyReceiptInspection{AttemptID: a.ID, AuthorityID: a.Authority, State: a.State, InputSHA256: a.InputHash, Seen: a.Seen, Inserted: a.Inserted, Updated: a.Updated, ErrorCount: a.ErrorCount, FailureIndices: append([]int{}, a.FailureIndices...), FailuresOmitted: a.FailuresOmitted, ActiveAttemptID: readback.ActiveID}
		found = true
		return nil
	})
	if err != nil {
		return LegacyReceiptInspection{}, false, fmt.Errorf("legacy receipt inspection: %w", err)
	}
	if err := lock.Check(); err != nil {
		return LegacyReceiptInspection{}, false, err
	}
	return view, found, nil
}
