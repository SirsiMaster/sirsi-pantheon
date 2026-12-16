package dispatch

// Router v2 Phase 4 — import legacy items into the store. Local re-imports
// overwrite existing rows and require a coordinated file-authority boundary.

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// MigrateReport records counts and limited sample checks, not proof that every
// source field was preserved or that the source snapshot was exclusive.
type MigrateReport struct {
	BatchID     string
	FilesSeen   int
	Inserted    int
	Updated     int
	Unchanged   int
	SpotChecked int
	Errors      []string
}

// CountOut is the number of items that verifiably landed in the store.
func (r MigrateReport) CountOut() int { return r.Inserted + r.Updated + r.Unchanged }

// adaptWorkItem projects a canonical file item into its store row —
// field-for-field (the pairing routerstore's reflection test enforces).
func adaptWorkItem(w work.Item) routerstore.Item {
	return routerstore.Item{
		ID:           w.ID,
		From:         w.From,
		To:           w.To,
		Title:        w.Title,
		Type:         w.Type,
		Status:       w.Status,
		Opened:       w.Opened,
		Closed:       w.Closed,
		Instructions: w.Instructions,
		Result:       w.Result,
		BlockedBy:    w.BlockedBy,

		WakeStatus:      w.WakeStatus,
		WakeAttemptedAt: w.WakeAttemptedAt,
		WakeAdapter:     w.WakeAdapter,
		WakeError:       w.WakeError,
		AckedAt:         w.AckedAt,
	}
}

// PrepareMigration captures the ordered source rows for a remote import.
func (f *Facade) PrepareMigration() ([]routerstore.Item, error) {
	fileItems, err := work.ListAllStrict(f.root)
	if err != nil {
		return nil, fmt.Errorf("dispatch: migrate: list items: %w", err)
	}
	adapted := make([]routerstore.Item, 0, len(fileItems))
	for _, w := range fileItems {
		adapted = append(adapted, adaptWorkItem(w))
	}
	return adapted, nil
}

// Migrate retains the historical local migration behavior. Remote callers must
// supply a retained batch and snapshot through MigrateWithBatch.
func (f *Facade) Migrate() (MigrateReport, error) {
	// The local backfill overwrites existing rows. Once this process observes
	// store cutover, the legacy files are not an authority for those rows.
	// This process-local guard is not a cross-process cutover fence: callers
	// that override the configuration or race a cutover still need coordination.
	if routercfg.StoreWake() {
		return MigrateReport{}, fmt.Errorf("dispatch: migrate: local legacy import refused after store cutover; use the supported receipt-backed remote import or reconcile authority")
	}
	importer, ok := f.store.(interface {
		BackfillLegacyFromSource(func() ([]routerstore.Item, error)) (routerstore.BackfillReport, []routerstore.Item, error)
	})
	if !ok {
		return MigrateReport{}, fmt.Errorf("dispatch: migrate: store does not support ordered legacy import")
	}
	bf, items, err := importer.BackfillLegacyFromSource(f.PrepareMigration)
	if err != nil {
		return MigrateReport{BatchID: bf.BatchID}, fmt.Errorf("dispatch: migrate: backfill: %w", err)
	}
	return f.migrationReport("", items, bf), nil
}

// MigrateWithLocalReceipt is an experimental local path; callers must retain
// the returned batch ID and establish supported receipt delivery and recovery
// before acknowledging it. It is not the supervisor's default migration path.
func (f *Facade) MigrateWithLocalReceipt(home string) (MigrateReport, error) {
	if routercfg.StoreWake() {
		return MigrateReport{}, fmt.Errorf("dispatch: migrate: local legacy import refused after store cutover")
	}
	importer, ok := f.store.(interface {
		BackfillLegacyWithReceipt(func() ([]routerstore.Item, error), routerstore.LegacySnapshotRetainer) (routerstore.BackfillReport, []routerstore.Item, error)
	})
	if !ok {
		return MigrateReport{}, fmt.Errorf("dispatch: migrate: store does not support local import receipts")
	}
	retain := func(id, authority string, items []routerstore.Item) (string, error) {
		path, err := RetainAtomicLegacyBatch(home, id, authority, items)
		if err != nil {
			return path, err
		}
		retainedAuthority, retainedItems, err := LoadAtomicLegacyBatch(home, id)
		if err != nil {
			return path, err
		}
		if retainedAuthority != authority || !reflect.DeepEqual(retainedItems, items) {
			return path, errors.New("retained snapshot does not match import")
		}
		return path, nil
	}
	bf, items, err := importer.BackfillLegacyWithReceipt(f.PrepareMigration, retain)
	if err != nil {
		return MigrateReport{BatchID: bf.BatchID}, fmt.Errorf("dispatch: receipted migrate: %w", err)
	}
	return f.migrationReport(bf.BatchID, items, bf), nil
}

// MigrateWithBatch imports the caller-retained snapshot under its retained ID.
func (f *Facade) MigrateWithBatch(batchID, authorityID string, items []routerstore.Item) (MigrateReport, error) {
	if strings.TrimSpace(batchID) == "" || strings.TrimSpace(authorityID) == "" {
		return MigrateReport{}, fmt.Errorf("dispatch: migrate: batch and authority IDs are required")
	}
	return f.migrate(batchID, authorityID, items)
}

func (f *Facade) migrate(batchID, authorityID string, items []routerstore.Item) (MigrateReport, error) {
	rep := MigrateReport{FilesSeen: len(items), BatchID: batchID}
	var bf routerstore.BackfillReport
	var err error
	if batchID == "" {
		return rep, fmt.Errorf("dispatch: migrate: pre-captured local snapshots are not supported")
	} else if importer, ok := f.store.(interface {
		BackfillWithBatch(string, string, []routerstore.Item) (routerstore.BackfillReport, error)
	}); ok {
		bf, err = importer.BackfillWithBatch(batchID, authorityID, items)
	} else {
		return rep, fmt.Errorf("dispatch: migrate: store does not support receipt-backed remote import")
	}
	if err != nil {
		return rep, fmt.Errorf("dispatch: migrate: backfill: %w", err)
	}
	return f.migrationReport(batchID, items, bf), nil
}

func (f *Facade) migrationReport(batchID string, items []routerstore.Item, bf routerstore.BackfillReport) MigrateReport {
	rep := MigrateReport{FilesSeen: len(items), BatchID: batchID}
	rep.BatchID, rep.Inserted, rep.Updated, rep.Unchanged = bf.BatchID, bf.Inserted, bf.Updated, bf.Unchanged
	rep.Errors = append(rep.Errors, bf.Errors...)
	// These are sample checks, not a proof that every source item is unchanged.
	for _, idx := range spotIndices(len(items)) {
		w := items[idx]
		row, gerr := f.store.Get(w.ID)
		if gerr != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("spot-check %s: %v", w.ID, gerr))
			continue
		}
		if row.Instructions != strings.TrimSpace(w.Instructions) && row.Instructions != w.Instructions {
			rep.Errors = append(rep.Errors, fmt.Sprintf("spot-check %s: instructions differ between snapshot and store", w.ID))
			continue
		}
		if row.Title != w.Title || row.Status != w.Status || row.From != w.From || row.To != w.To || row.BlockedBy != w.BlockedBy {
			rep.Errors = append(rep.Errors, fmt.Sprintf("spot-check %s: fields differ between snapshot and store", w.ID))
			continue
		}
		rep.SpotChecked++
	}
	return rep
}

// spotIndices picks up to three representative indices: first, middle, last.
func spotIndices(n int) []int {
	switch {
	case n == 0:
		return nil
	case n == 1:
		return []int{0}
	case n == 2:
		return []int{0, 1}
	default:
		return []int{0, n / 2, n - 1}
	}
}
