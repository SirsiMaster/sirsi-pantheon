package routerstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

// This key uses the existing protected import-receipt namespace: generic
// SetState and CompareAndSwapState cannot reset the fence.
const legacyAuthorityKey = importReceiptPrefix + "local-legacy-authority-v1"
const legacyFiles = "files"
const legacyStore = "store"

// ErrLegacyAuthority indicates missing, invalid, or incompatible authority.
var ErrLegacyAuthority = errors.New("routerstore: local legacy import authority unavailable")

// A failed savepoint cleanup means the transaction's state is uncertain. Do
// not let the general contention retry loop repeat it as an ordinary attempt.
var errLegacySavepointCleanup = errors.New("routerstore: legacy import savepoint cleanup failed")

// ErrLegacyTransactionUncertain means the caller must reconcile the import
// before considering another invocation; commit or rollback did not report success.
var ErrLegacyTransactionUncertain = errors.New("routerstore: legacy import transaction outcome requires reconciliation")

// A retry is safe only after the failed attempt has definitely rolled back.
// Commit errors have an unknown outcome and are not replayed by this retry loop.
func (s *SQLiteStore) withLegacyImportTx(fn func(*txHandle) error) error {
	return s.retryWrite(func() error {
		// Keep a dedicated sql.Conn until finalization is known. A failed SQLite
		// COMMIT can leave its driver transaction active even though database/sql
		// considers the sql.Tx finished, so the connection must not reenter the pool.
		conn, err := s.db.Conn(context.Background())
		if err != nil {
			return err
		}
		defer conn.Close()
		discard := func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }
		rawTx, err := conn.BeginTx(context.Background(), nil)
		if err != nil {
			return err
		}
		tx := &txHandle{tx: rawTx, d: s.dialect()}
		finalized := false
		defer func() {
			if !finalized {
				_ = tx.Rollback()
				discard()
			}
		}()
		if err := fn(tx); err != nil {
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				discard()
				finalized = true
				return errors.Join(ErrLegacyTransactionUncertain, err, rollbackErr)
			}
			finalized = true
			return err
		}
		if err := tx.Commit(); err != nil {
			discard()
			finalized = true
			return errors.Join(ErrLegacyTransactionUncertain, err)
		}
		finalized = true
		return nil
	})
}

// InitLegacyFileAuthority explicitly classifies an uninitialized SQLite ledger
// as file-authoritative. Callers must independently establish that classification
// and exclude old writers; this method cannot infer it from existing rows.
// It is idempotent only while file authority remains active.
func (s *SQLiteStore) InitLegacyFileAuthority() error {
	if s.dialect().name != "sqlite" {
		return fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	return s.withTx(func(tx *txHandle) error {
		if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, legacyAuthorityKey, legacyFiles); err != nil {
			return err
		}
		return requireLegacyAuthority(tx, legacyFiles)
	})
}

// PromoteLegacyStoreAuthority permanently fences cooperating legacy imports.
// Promotion is idempotent; unknown authority is refused rather than inferred.
func (s *SQLiteStore) PromoteLegacyStoreAuthority() error {
	if s.dialect().name != "sqlite" {
		return fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	return s.withTx(func(tx *txHandle) error {
		// beginImmediate currently starts a deferred transaction. This write is
		// deliberately first, acquiring SQLite's cross-connection writer lock
		// before reading authority, even when the key is absent.
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
			return legacyAuthorityReadError(err)
		}
		switch mode {
		case legacyStore:
			return nil
		case legacyFiles:
			var active int
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM state WHERE key=?)`, legacyAttemptActiveKey).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				return ErrLegacyAttemptActive
			}
			_, err := tx.Exec(`UPDATE state SET value=? WHERE key=?`, legacyStore, legacyAuthorityKey)
			return err
		default:
			return fmt.Errorf("%w: invalid mode", ErrLegacyAuthority)
		}
	})
}

func legacyAuthorityReadError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: not initialized", ErrLegacyAuthority)
	}
	return fmt.Errorf("routerstore: read local legacy authority: %w", err)
}

func requireLegacyAuthority(tx *txHandle, want string) error {
	var mode string
	if err := tx.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAuthorityKey).Scan(&mode); err != nil {
		return legacyAuthorityReadError(err)
	}
	if mode != want {
		return fmt.Errorf("%w: not file-authoritative", ErrLegacyAuthority)
	}
	return nil
}

// backfillLegacyGuarded atomically imports one caller-supplied file snapshot
// only while the same SQLite ledger is explicitly file-authoritative. Invalid
// items are reported and skipped; unrecoverable transaction failures abort.
// This does not coordinate file snapshot creation or protect against old code
// and direct Put calls that do not use this fence.
func (s *SQLiteStore) backfillLegacyGuarded(items []Item) (BackfillReport, error) {
	return s.backfillLegacyWithAttempt(items, nil)
}

// backfillLegacyWithAttempt commits the optional receipt with the item writes.
// A caller must reserve the attempt under the separately qualified capture lock.
func (s *SQLiteStore) backfillLegacyWithAttempt(items []Item, attempt *legacyAttempt) (BackfillReport, error) {
	return s.backfillLegacyWithAttemptHook(items, attempt, nil)
}

func (s *SQLiteStore) backfillLegacyWithAttemptHook(items []Item, attempt *legacyAttempt, beforeCommit func() error) (BackfillReport, error) {
	report := BackfillReport{Seen: len(items)}
	if s.dialect().name != "sqlite" {
		return report, fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	err := s.withLegacyImportTx(func(tx *txHandle) error {
		report = BackfillReport{Seen: len(items)}
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		if err := requireLegacyAuthority(tx, legacyFiles); err != nil {
			return err
		}
		if attempt == nil {
			var active int
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM state WHERE key=?)`, legacyAttemptActiveKey).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				return ErrLegacyAttemptActive
			}
		} else {
			active, err := loadLegacyAttemptTx(tx)
			if err != nil {
				return err
			}
			if active.ID != attempt.ID || active.Authority != attempt.Authority || active.State != "pending" {
				return errors.New("legacy attempt: active attempt mismatch")
			}
		}
		failureIndices := make([]int, 0)
		for index, it := range items {
			if strings.TrimSpace(it.ID) == "" {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: id is required", it.ID))
				failureIndices = append(failureIndices, index)
				continue
			}
			if it.Status == "" {
				it.Status = StatusOpen
			}
			if !validStatus(it.Status) {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: invalid status %q", it.ID, it.Status))
				failureIndices = append(failureIndices, index)
				continue
			}
			if _, err := tx.Exec(`SAVEPOINT legacy_item`); err != nil {
				return err
			}
			itemError := func(cause error) error {
				if _, err := tx.Exec(`ROLLBACK TO SAVEPOINT legacy_item`); err != nil {
					return errors.Join(errLegacySavepointCleanup, cause, err)
				}
				if _, err := tx.Exec(`RELEASE SAVEPOINT legacy_item`); err != nil {
					return errors.Join(errLegacySavepointCleanup, cause, err)
				}
				if s.dialect().retryable(cause) {
					return cause
				}
				report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", it.ID, cause))
				failureIndices = append(failureIndices, index)
				return nil
			}
			var exists int
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE id=?)`, it.ID).Scan(&exists); err != nil {
				if err := itemError(err); err != nil {
					return err
				}
				continue
			}
			const q = `INSERT INTO items (` + itemCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET from_agent=excluded.from_agent, to_agent=excluded.to_agent,
title=excluded.title, type=excluded.type, status=excluded.status, opened=excluded.opened,
closed=excluded.closed, instructions=excluded.instructions, result=excluded.result,
wake_status=excluded.wake_status, wake_attempted_at=excluded.wake_attempted_at,
wake_adapter=excluded.wake_adapter, wake_error=excluded.wake_error,
blocked_by=excluded.blocked_by, acked_at=excluded.acked_at`
			if _, err := tx.Exec(q, it.ID, it.From, it.To, it.Title, it.Type, it.Status, it.Opened, it.Closed,
				it.Instructions, it.Result, it.WakeStatus, it.WakeAttemptedAt, it.WakeAdapter,
				it.WakeError, it.BlockedBy, it.AckedAt); err != nil {
				if err := itemError(err); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(`RELEASE SAVEPOINT legacy_item`); err != nil {
				return err
			}
			if exists == 0 {
				report.Inserted++
			} else {
				report.Updated++
			}
		}
		if attempt != nil {
			if err := completeLegacyAttemptTx(tx, attempt.ID, attempt.Authority, items, report, failureIndices); err != nil {
				return err
			}
		}
		if beforeCommit != nil {
			return beforeCommit()
		}
		return nil
	})
	if err != nil {
		return BackfillReport{Seen: len(items)}, fmt.Errorf("routerstore: guarded legacy backfill: %w", err)
	}
	return report, nil
}

// BackfillLegacyFromSource serializes cooperating local importers without
// holding SQLite's writer transaction across filesystem reads. The source must
// be read-only. Other writers, old binaries, and database replacement do not
// participate in this lock. An outstanding attempt requires reconciliation.
func (s *SQLiteStore) BackfillLegacyFromSource(source func() ([]Item, error)) (BackfillReport, []Item, error) {
	if s.dialect().name != "sqlite" || source == nil {
		return BackfillReport{}, nil, fmt.Errorf("%w: SQLite and source required", ErrLegacyAuthority)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := lockLegacyCapture(ctx, s.path)
	if err != nil {
		return BackfillReport{}, nil, err
	}
	defer lock.Close()
	items, err := source()
	if err != nil {
		return BackfillReport{}, nil, fmt.Errorf("capture legacy snapshot: %w", err)
	}
	if err := lock.Check(); err != nil {
		return BackfillReport{}, nil, err
	}
	report, err := s.backfillLegacyGuarded(items)
	if err == nil {
		if checkErr := lock.Check(); checkErr != nil {
			return report, items, fmt.Errorf("legacy import outcome requires reconciliation: %w", checkErr)
		}
	}
	return report, items, err
}
