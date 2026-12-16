package routerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The protected pointer survives clearing the active pointer during promotion.
// It allows an interrupted caller to discover the completed attempt afterward.
const legacyPromotionReceiptKey = importReceiptPrefix + "local-legacy-promotion-v1"

type legacyPromotionHooks struct {
	afterFingerprint func()
	afterClear       func()
	afterTransaction func()
}

// PromoteLegacyWithReceipt is an experimental local primitive. Under the
// cooperating capture lock and a SQLite writer transaction, it verifies a
// completed zero-error attempt against the exact input, preserves a promotion
// pointer, clears the active pointer and promotes authority atomically. It is
// not a complete cutover: the caller must independently verify the retained
// snapshot, ledger lineage, old/file writers and consumer rollout. It does
// not establish power-loss durability or deliver a result to a human. Callers
// must not mutate items concurrently while the snapshot is being encoded.
func (s *SQLiteStore) PromoteLegacyWithReceipt(id, authority string, items []Item) (resultErr error) {
	return s.promoteLegacyWithReceipt(id, authority, items, legacyPromotionHooks{})
}

func (s *SQLiteStore) promoteLegacyWithReceipt(id, authority string, items []Item, hooks legacyPromotionHooks) (resultErr error) {
	if s.dialect().name != "sqlite" || ValidateImportBatchID(id) != nil || ValidateImportBatchID(authority) != nil {
		return fmt.Errorf("%w: SQLite and valid receipt identities required", ErrLegacyAuthority)
	}
	// Freeze the compared identity before taking either the capture lock or a
	// SQLite writer transaction. The transaction never re-reads caller data.
	encoded, err := json.Marshal(items)
	if err != nil {
		return fmt.Errorf("legacy promotion: encode snapshot: %w", err)
	}
	digest := sha256.Sum256(encoded)
	inputHash, inputCount := hex.EncodeToString(digest[:]), len(items)
	if hooks.afterFingerprint != nil {
		hooks.afterFingerprint()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := lockLegacyCapture(ctx, s.path)
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Close(); err != nil {
			resultErr = errors.Join(ErrLegacyTransactionUncertain, resultErr, err)
		}
	}()
	if err := lock.Check(); err != nil {
		return errors.Join(ErrLegacyTransactionUncertain, err)
	}
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
			return legacyAuthorityReadError(err)
		}
		readback, err := readLegacyAttemptByIDTx(tx, id, authority)
		if err != nil {
			return err
		}
		if readback.Attempt.State != "completed" || readback.Attempt.Seen != inputCount || readback.Attempt.InputHash != inputHash || readback.Attempt.ErrorCount != 0 {
			return errors.New("legacy promotion: matching successful import required")
		}
		if err := lock.Check(); err != nil {
			return errors.Join(ErrLegacyTransactionUncertain, err)
		}
		switch mode {
		case legacyFiles:
			if readback.ActiveID != id {
				return errors.New("legacy promotion: attempt is not active")
			}
			if err := acknowledgeLegacyAttemptTx(tx, id, authority); err != nil {
				return err
			}
			if hooks.afterClear != nil {
				hooks.afterClear()
			}
			if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyPromotionReceiptKey, id); err != nil {
				return err
			}
			_, err = tx.Exec(`UPDATE state SET value=? WHERE key=?`, legacyStore, legacyAuthorityKey)
			return err
		case legacyStore:
			var promotedID string
			if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyPromotionReceiptKey).Scan(&promotedID); err != nil {
				return err
			}
			if promotedID != id || readback.ActiveID != "" {
				return errors.New("legacy promotion: different receipt already promoted")
			}
			return nil
		default:
			return fmt.Errorf("%w: invalid mode", ErrLegacyAuthority)
		}
	})
	if hooks.afterTransaction != nil {
		hooks.afterTransaction()
	}
	if err != nil {
		if checkErr := lock.Check(); checkErr != nil {
			return errors.Join(ErrLegacyTransactionUncertain, err, checkErr)
		}
		return err
	}
	if err := lock.Check(); err != nil {
		return errors.Join(ErrLegacyTransactionUncertain, err)
	}
	return nil
}

// InspectPromotedLegacyAttempt discovers the receipt saved by this primitive.
// It is an observation, not proof of ledger lineage or a delivery acknowledgement.
func (s *SQLiteStore) InspectPromotedLegacyAttempt() (view LegacyReceiptInspection, found bool, resultErr error) {
	if s.dialect().name != "sqlite" {
		return view, false, fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := lockLegacyCapture(ctx, s.path)
	if err != nil {
		return view, false, err
	}
	defer func() {
		if err := lock.Close(); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	err = s.withLegacyImportTx(func(tx *txHandle) error {
		var mode, id, authority string
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
			return err
		}
		if mode != legacyStore {
			return fmt.Errorf("%w: store authority required", ErrLegacyAuthority)
		}
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyPromotionReceiptKey).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, importAuthorityKey).Scan(&authority); err != nil {
			return err
		}
		r, err := readLegacyAttemptByIDTx(tx, id, authority)
		if err != nil {
			return err
		}
		a := r.Attempt
		if a.State != "completed" || a.ErrorCount != 0 || r.ActiveID != "" {
			return errors.New("legacy promotion: invalid promoted receipt")
		}
		view = LegacyReceiptInspection{AttemptID: a.ID, AuthorityID: a.Authority, State: a.State, InputSHA256: a.InputHash, Seen: a.Seen, Inserted: a.Inserted, Updated: a.Updated, ErrorCount: a.ErrorCount, FailureIndices: append([]int{}, a.FailureIndices...), FailuresOmitted: a.FailuresOmitted, ActiveAttemptID: r.ActiveID}
		found = true
		return nil
	})
	if err != nil {
		return LegacyReceiptInspection{}, false, err
	}
	if err := lock.Check(); err != nil {
		return LegacyReceiptInspection{}, false, err
	}
	return view, found, nil
}
