package routerstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// This key uses the existing protected import-receipt namespace: generic
// SetState and CompareAndSwapState cannot reset the fence.
const legacyAuthorityKey = importReceiptPrefix + "local-legacy-authority-v1"
const legacyFiles = "files"
const legacyStore = "store"

// ErrLegacyAuthority indicates missing, invalid, or incompatible authority.
var ErrLegacyAuthority = errors.New("routerstore: local legacy import authority unavailable")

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

// BackfillLegacyGuarded atomically imports one caller-supplied file snapshot
// only while the same SQLite ledger is explicitly file-authoritative. Unlike
// Backfill, any invalid item or write error rolls back the entire batch.
// This does not coordinate file snapshot creation or protect against old code
// and direct Put calls that do not use this fence.
func (s *SQLiteStore) BackfillLegacyGuarded(items []Item) (BackfillReport, error) {
	report, _, err := s.BackfillLegacyFromSource(func() ([]Item, error) { return items, nil })
	return report, err
}

// BackfillLegacyFromSource serializes cooperating snapshot capture and import
// with promotion. The callback may be retried on SQLite contention and must be
// read-only. File writers and older binaries do not participate in this fence.
func (s *SQLiteStore) BackfillLegacyFromSource(source func() ([]Item, error)) (BackfillReport, []Item, error) {
	var report BackfillReport
	var items []Item
	if s.dialect().name != "sqlite" {
		return report, nil, fmt.Errorf("%w: SQLite required", ErrLegacyAuthority)
	}
	err := s.withTx(func(tx *txHandle) error {
		// Capture only after acquiring the writer lock; another cooperating
		// importer cannot apply a later snapshot before this one.
		report = BackfillReport{}
		items = nil
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE key=?`, legacyAuthorityKey); err != nil {
			return err
		}
		if err := requireLegacyAuthority(tx, legacyFiles); err != nil {
			return err
		}
		var err error
		items, err = source()
		if err != nil {
			return fmt.Errorf("capture legacy snapshot: %w", err)
		}
		report.Seen = len(items)
		for _, it := range items {
			if strings.TrimSpace(it.ID) == "" {
				return fmt.Errorf("%w: legacy backfill item id is required", ErrInvalidInput)
			}
			if it.Status == "" {
				it.Status = StatusOpen
			}
			if !validStatus(it.Status) {
				return fmt.Errorf("%w: legacy backfill item %q invalid status %q", ErrInvalidInput, it.ID, it.Status)
			}
			var exists int
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE id=?)`, it.ID).Scan(&exists); err != nil {
				return err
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
				return fmt.Errorf("legacy backfill item %q: %w", it.ID, err)
			}
			if exists == 0 {
				report.Inserted++
			} else {
				report.Updated++
			}
		}
		return nil
	})
	if err != nil {
		return BackfillReport{Seen: len(items)}, nil, fmt.Errorf("routerstore: guarded legacy backfill: %w", err)
	}
	return report, items, nil
}
