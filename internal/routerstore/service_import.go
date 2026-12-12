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

// sendCreateOnly allocates a fresh ID on a same-second collision;
// unlike Put it never changes an existing message or its lifecycle state.
func (s *SQLiteStore) sendCreateOnly(it Item) (string, error) {
	base := it.ID
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			suffix, err := newToken()
			if err != nil {
				return "", err
			}
			it.ID = base + "-" + suffix
		}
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
	}
	return "", fmt.Errorf("send: could not allocate a unique item id")
}
