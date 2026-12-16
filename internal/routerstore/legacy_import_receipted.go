package routerstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// LegacySnapshotRetainer is trusted to publish and verify a create-only private
// snapshot before returning nil. It must return a locator whenever publication
// may have happened, including on error; an empty locator on error asserts that
// no final snapshot was published. Implementations must not replace an artifact.
type LegacySnapshotRetainer func(attemptID, authorityID string, items []Item) (string, error)

// LegacyRetentionError preserves a possible snapshot locator without printing it
// in ordinary error output. The outcome requires readback before cleanup.
type LegacyRetentionError struct {
	AttemptID, Locator string
	Cause              error
}

func (e *LegacyRetentionError) Error() string {
	return fmt.Sprintf("legacy snapshot retention for attempt %s requires reconciliation", e.AttemptID)
}
func (e *LegacyRetentionError) Unwrap() error { return e.Cause }

// LegacyImportOutcomeError retains a snapshot locator after a later failure.
// The error text deliberately omits the local path.
type LegacyImportOutcomeError struct {
	AttemptID, Locator string
	Cause              error
}

func (e *LegacyImportOutcomeError) Error() string {
	return fmt.Sprintf("legacy import attempt %s requires reconciliation", e.AttemptID)
}
func (e *LegacyImportOutcomeError) Unwrap() error { return e.Cause }

type legacyImportHooks struct {
	afterAbortAck     func() error
	afterApply        func() error
	afterApplyAttempt func()
}

// BackfillLegacyWithReceipt is an experimental local import path. It leaves a
// completed attempt active for an explicit, separately verified delivery and
// acknowledgement. It is not wired into the supervisor, and its guarantees
// exclude old writers, filesystem writers, restore and database replacement.
// After an error, the returned attempt ID needs readback: a failed post-abort
// identity check can occur after the active pointer was already retired.
// Report counts returned with an error are provisional and may reflect rollback.
func (s *SQLiteStore) BackfillLegacyWithReceipt(source func() ([]Item, error), retain LegacySnapshotRetainer) (report BackfillReport, items []Item, resultErr error) {
	return s.backfillLegacyWithReceipt(source, retain, legacyImportHooks{})
}

func (s *SQLiteStore) backfillLegacyWithReceipt(source func() ([]Item, error), retain LegacySnapshotRetainer, hooks legacyImportHooks) (report BackfillReport, items []Item, resultErr error) {
	if s.dialect().name != "sqlite" || source == nil || retain == nil {
		return report, nil, fmt.Errorf("%w: SQLite, source and retainer required", ErrLegacyAuthority)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := lockLegacyCapture(ctx, s.path)
	if err != nil {
		return report, nil, err
	}
	var retainedLocator string
	defer func() {
		if resultErr != nil && retainedLocator != "" {
			var retentionErr *LegacyRetentionError
			if !errors.As(resultErr, &retentionErr) {
				resultErr = &LegacyImportOutcomeError{AttemptID: report.BatchID, Locator: retainedLocator, Cause: resultErr}
			}
		}
	}()
	defer func() {
		if err := lock.Close(); err != nil {
			resultErr = errors.Join(ErrLegacyTransactionUncertain, resultErr, fmt.Errorf("legacy capture lock close: %w", err))
		}
	}()
	attempt, err := s.reserveLegacyAttempt()
	report.BatchID = attempt.ID
	if err != nil {
		return report, nil, err
	}
	// Only use this after a confirmed pre-apply failure or a verified rollback.
	// The caller must reconcile if the lock or ledger identity changed.
	abort := func(cause error) error {
		if err := lock.Check(); err != nil {
			return errors.Join(ErrLegacyTransactionUncertain, cause, err)
		}
		if err := s.withLegacyImportTx(func(tx *txHandle) error { return acknowledgeLegacyAttemptTx(tx, attempt.ID, attempt.Authority) }); err != nil {
			return errors.Join(ErrLegacyTransactionUncertain, cause, err)
		}
		if hooks.afterAbortAck != nil {
			if err := hooks.afterAbortAck(); err != nil {
				return errors.Join(ErrLegacyTransactionUncertain, cause, err)
			}
		}
		if err := lock.Check(); err != nil {
			return errors.Join(ErrLegacyTransactionUncertain, cause, err)
		}
		return cause
	}
	items, err = source()
	if err != nil {
		return report, nil, abort(fmt.Errorf("capture legacy snapshot: %w", err))
	}
	if err := lock.Check(); err != nil {
		return report, items, errors.Join(ErrLegacyTransactionUncertain, err)
	}
	// Neither a source-owned slice nor a retainer-owned slice may mutate the
	// snapshot that will be applied. Item currently contains value fields only.
	if items != nil {
		items = append(make([]Item, 0, len(items)), items...)
	}
	retainerItems := items
	if items != nil {
		retainerItems = append(make([]Item, 0, len(items)), items...)
	}
	locator, retainErr := retain(attempt.ID, attempt.Authority, retainerItems)
	retainedLocator = locator
	contractViolation := false
	if retainErr == nil && locator == "" {
		retainErr = errors.New("retainer did not supply a snapshot locator")
		contractViolation = true
	}
	if retainErr == nil && !reflect.DeepEqual(items, retainerItems) {
		retainErr = errors.New("retainer changed the snapshot")
	}
	if retainErr != nil {
		retentionErr := &LegacyRetentionError{AttemptID: attempt.ID, Locator: locator, Cause: retainErr}
		// A published or uncertain artifact needs durable reconciliation. Do
		// not retire the only active pointer before the caller gets its ID.
		if locator != "" || contractViolation {
			if err := lock.Check(); err != nil {
				return report, items, errors.Join(ErrLegacyTransactionUncertain, retentionErr, err)
			}
			return report, items, retentionErr
		}
		return report, items, abort(retentionErr)
	}
	if err := lock.Check(); err != nil {
		return report, items, errors.Join(ErrLegacyTransactionUncertain, err)
	}
	report, err = s.backfillLegacyWithAttempt(items, &attempt)
	report.BatchID = attempt.ID
	if hooks.afterApplyAttempt != nil {
		hooks.afterApplyAttempt()
	}
	if errors.Is(err, ErrLegacyTransactionUncertain) {
		return report, items, err
	}
	if err != nil {
		// Retention already succeeded. Even a verified rollback must keep the
		// attempt discoverable until its snapshot has been reconciled.
		if checkErr := lock.Check(); checkErr != nil {
			return report, items, errors.Join(ErrLegacyTransactionUncertain, err, checkErr)
		}
		return report, items, err
	}
	if hooks.afterApply != nil {
		if err := hooks.afterApply(); err != nil {
			return report, items, errors.Join(ErrLegacyTransactionUncertain, err)
		}
	}
	if err := lock.Check(); err != nil {
		return report, items, errors.Join(ErrLegacyTransactionUncertain, err)
	}
	return report, items, nil
}
