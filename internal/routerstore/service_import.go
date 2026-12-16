package routerstore

import (
	"context"
	"fmt"
)

// serviceImportWithReceipt requires the caller to retain batchID before starting.
func (s *SQLiteStore) serviceImportWithReceipt(ctx context.Context, batchID, authorityID string, items []Item, actor AudienceEntry) (BackfillReport, error) {
	rep := BackfillReport{BatchID: batchID, Seen: len(items)}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	meta, _, err := s.reserveImportReceiptForAuthority(batchID, authorityID, items, actor)
	if err != nil {
		return rep, err
	}
	page, err := s.ImportReceiptPage(batchID, 0, 1)
	if err != nil {
		return rep, fmt.Errorf("routerstore: import batch %s receipt: %w", batchID, err)
	}
	meta = page.Receipt
	byID := make(map[string]Item, len(items))
	duplicate := make(map[string]bool)
	for _, item := range items {
		if _, exists := byID[item.ID]; exists {
			duplicate[item.ID] = true
		}
		byID[item.ID] = item
	}
	for meta.Next < len(items) {
		if err := ctx.Err(); err != nil {
			return rep, fmt.Errorf("routerstore: import batch %s incomplete: %w", batchID, err)
		}
		item := items[meta.Next]
		var dependency *Item
		if expected, ok := byID[item.BlockedBy]; ok && item.BlockedBy != "" && !duplicate[item.BlockedBy] {
			dependency = &expected
		}
		_, err := s.applyImportReceiptItemWithDependency(batchID, meta.InputSHA256, meta.Next, item, dependency, actor)
		if err != nil {
			return rep, fmt.Errorf("routerstore: import batch %s incomplete: %w", batchID, err)
		}
		page, err := s.ImportReceiptPage(batchID, 0, 1)
		if err != nil {
			return rep, fmt.Errorf("routerstore: import batch %s receipt: %w", batchID, err)
		}
		meta = page.Receipt
	}
	rep.Inserted, rep.Unchanged = meta.Inserted, meta.Unchanged
	problems := meta.Conflicts + meta.Invalid
	shown := problems
	if shown > 100 {
		shown = 100
	}
	for i := 0; i < shown; i++ {
		rep.Errors = append(rep.Errors, "item conflicted or was invalid; inspect the import receipt")
	}
	if shown < problems {
		rep.Errors = append(rep.Errors, fmt.Sprintf("%d additional item(s) require receipt review", problems-shown))
	}
	return rep, nil
}

// sendCreateOnly refuses a collision: the existing row may be the result of a
// previous send whose response was lost, so allocating a new ID could duplicate it.
func (s *SQLiteStore) sendCreateOnly(it Item) (string, error) {
	q := `INSERT INTO items (` + itemCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`
	res, err := s.exec(q, it.ID, it.From, it.To, it.Title, it.Type, it.Status, it.Opened, it.Closed, it.Instructions, it.Result, it.WakeStatus, it.WakeAttemptedAt, it.WakeAdapter, it.WakeError, it.BlockedBy, it.AckedAt)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("send outcome unknown: %w", err)
	}
	if n == 1 {
		return it.ID, nil
	}
	return "", fmt.Errorf("send: item %q already exists; reconcile the prior send before retrying", it.ID)
}
