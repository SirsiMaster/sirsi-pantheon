package routerstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// serviceImportWithReceipt is the receipt-backed successor. It is not yet
// served over RPC; the caller must retain batchID before starting the request.
func (s *SQLiteStore) serviceImportWithReceipt(ctx context.Context, batchID string, items []Item, actor AudienceEntry) (BackfillReport, error) {
	rep := BackfillReport{BatchID: batchID, Seen: len(items)}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	meta, _, err := s.reserveImportReceipt(batchID, items, actor)
	if err != nil {
		return rep, err
	}
	for index, item := range items {
		if err := ctx.Err(); err != nil {
			return rep, fmt.Errorf("routerstore: import batch %s incomplete: %w", batchID, err)
		}
		decision, err := s.applyImportReceiptItem(batchID, meta.InputSHA256, index, item)
		if err != nil {
			return rep, fmt.Errorf("routerstore: import batch %s incomplete: %w", batchID, err)
		}
		switch decision.Outcome {
		case "inserted":
			rep.Inserted++
		case "unchanged":
			rep.Unchanged++
		case "conflict":
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: already exists; store preserved", item.ID))
		case "invalid-id":
			rep.Errors = append(rep.Errors, "empty item id")
		case "invalid-status":
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: invalid status", item.ID))
		default:
			return rep, fmt.Errorf("routerstore: import batch %s has invalid recorded outcome", batchID)
		}
	}
	return rep, nil
}

// serviceImport records each decision in the same transaction as any insert.
// That makes the committed outcome discoverable even if the response is lost.
func (s *SQLiteStore) serviceImport(items []Item, actor AudienceEntry) (BackfillReport, error) {
	rep := BackfillReport{Seen: len(items)}
	batch, err := newToken()
	if err != nil {
		return rep, fmt.Errorf("routerstore: import batch identity: %w", err)
	}
	for _, it := range items {
		if it.Status == "" {
			it.Status = "open"
		}
		var outcome string
		err := s.withTx(func(tx *txHandle) error {
			outcome = ""
			switch {
			case strings.TrimSpace(it.ID) == "":
				outcome = "invalid-id"
			case !validStatus(it.Status):
				outcome = "invalid-status"
			default:
				q := `INSERT INTO items (` + itemCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`
				res, e := tx.Exec(q, it.ID, it.From, it.To, it.Title, it.Type, it.Status, it.Opened, it.Closed, it.Instructions, it.Result, it.WakeStatus, it.WakeAttemptedAt, it.WakeAdapter, it.WakeError, it.BlockedBy, it.AckedAt)
				if e != nil {
					return e
				}
				n, e := res.RowsAffected()
				if e != nil {
					return e
				}
				if n == 1 {
					outcome = "inserted"
				} else {
					existing, e := scanItem(tx.QueryRow(`SELECT `+itemCols+` FROM items WHERE id = ?`, it.ID).Scan)
					if e != nil {
						return e
					}
					if existing == it {
						outcome = "unchanged"
					} else {
						outcome = "conflict"
					}
				}
			}
			detail, e := json.Marshal(struct {
				Batch   string `json:"batch"`
				Item    string `json:"item"`
				Outcome string `json:"outcome"`
			}{batch, it.ID, outcome})
			if e != nil {
				return e
			}
			verdict := "allowed"
			if outcome == "conflict" || strings.HasPrefix(outcome, "invalid-") {
				verdict = "refused"
			}
			_, e = tx.Exec(`INSERT INTO audience_log(ts,method,session_id,agent,host,thread_id,verdict,reason) VALUES(?,?,?,?,?,?,?,?)`, s.clock().UTC().Format(AudienceTS), "BackfillItem", actor.SessionID, actor.Agent, actor.Host, actor.ThreadID, verdict, string(detail))
			return e
		})
		if err != nil {
			return rep, fmt.Errorf("routerstore: import item and audit: %w", err)
		}
		switch outcome {
		case "inserted":
			rep.Inserted++
		case "unchanged":
			rep.Unchanged++
		case "conflict":
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: already exists; store preserved", it.ID))
		case "invalid-id":
			rep.Errors = append(rep.Errors, "empty item id")
		case "invalid-status":
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: invalid status", it.ID))
		}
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
