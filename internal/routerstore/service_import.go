package routerstore

import (
	"fmt"
	"strings"
)

// serviceImport imports snapshots without replacing an authoritative row. The
// service is already the authority; a remote snapshot cannot replace a row.
func (s *SQLiteStore) serviceImport(items []Item) (BackfillReport, error) {
	rep := BackfillReport{Seen: len(items)}
	for _, it := range items {
		if strings.TrimSpace(it.ID) == "" {
			rep.Errors = append(rep.Errors, "empty item id")
			continue
		}
		if it.Status == "" {
			it.Status = "open"
		}
		if !validStatus(it.Status) {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: invalid status", it.ID))
			continue
		}
		q := `INSERT INTO items (` + itemCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`
		res, err := s.exec(q, it.ID, it.From, it.To, it.Title, it.Type, it.Status, it.Opened, it.Closed, it.Instructions, it.Result, it.WakeStatus, it.WakeAttemptedAt, it.WakeAdapter, it.WakeError, it.BlockedBy, it.AckedAt)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", it.ID, err))
			continue
		}
		n, err := res.RowsAffected()
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: outcome unknown: %v", it.ID, err))
			continue
		}
		if n == 0 {
			existing, err := s.Get(it.ID)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: conflict read: %v", it.ID, err))
				continue
			}
			if existing == it {
				rep.Unchanged++
				continue
			}
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: already exists; store preserved", it.ID))
			continue
		}
		rep.Inserted++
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
