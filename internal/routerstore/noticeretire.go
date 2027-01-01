package routerstore

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// The router files its own notices (escalateTx): dead-letter, recipient
// saturated, sender throttled, breaker tripped. Nothing expired them, and an
// agent may not close an owner item, so they piled up. The filer retires each
// one once its condition is shown to have cleared.
//
// Identity is from_agent='routerstore' plus the (source_item, failure_class) key
// only escalateTx writes; no send request can set failure_class. Anything
// unreadable or unrecognized is kept. escalateTx reopens a retired notice when
// the condition comes back.

const autoRetiredPrefix = "auto-retired: "

// retireClearedNotices runs after a committed send, like autoCloseCited, so it
// needs no resident process. Best-effort: it never fails the send.
// ponytail: no send, no retirement; a ticker in the service if that ever matters.
func (s *SQLiteStore) retireClearedNotices() {
	defer func() {
		if p := recover(); p != nil {
			autoCloseLog("routerstore: retire notices panicked: %v", p)
		}
	}()
	rows, err := s.db.Query(`SELECT id, source_item, failure_class, last_seen FROM items
		WHERE source_item <> '' AND failure_class <> '' AND from_agent = 'routerstore' AND status = 'open';`)
	if err != nil {
		autoCloseLog("routerstore: retire notices: %v", err)
		return
	}
	type notice struct{ id, source, class, lastSeen string }
	var open []notice
	for rows.Next() {
		var n notice
		if err := rows.Scan(&n.id, &n.source, &n.class, &n.lastSeen); err != nil {
			autoCloseLog("routerstore: retire notices: %v", err)
			break
		}
		open = append(open, n)
	}
	_ = rows.Close() // SQLite has one connection: drain before the reads below.

	for _, n := range open {
		why := s.noticeCleared(n.source, n.class, n.lastSeen)
		if why == "" {
			continue
		}
		if err := s.CloseItem(n.id, autoRetiredPrefix+why); err != nil && !errors.Is(err, ErrAlreadyClosed) {
			autoCloseLog("routerstore: retire notice %s: %v", n.id, err)
		}
	}
}

// noticeCleared says why a notice's condition no longer holds, or "" when it
// still holds or cannot be determined.
func (s *SQLiteStore) noticeCleared(source, class, lastSeen string) string {
	kind, subject, _ := strings.Cut(source, ":")
	switch {
	case kind == "saturated" && class == "recipient_saturated":
		if load, err := s.RecipientLoad(subject); err == nil && !load.saturated() {
			return "the recipient is accepting sends again"
		}
	case kind == "throttle" && class == "over_quota":
		// The quota is per window, so it lifts when the last refused send's window ends.
		if t, err := time.Parse(time.RFC3339, lastSeen); err == nil && t.Truncate(SendWindow).Before(s.clock().Truncate(SendWindow)) {
			return "the send quota window has passed"
		}
	case kind == "breaker" && class == "breaker_tripped":
		var tripped string
		err := s.db.QueryRow(`SELECT tripped_at FROM breakers WHERE domain = ?;`, subject).Scan(&tripped)
		if err == nil && tripped == "" {
			return "the breaker has been reset"
		}
	default:
		// Dead letter: source is the item id. A missing (pruned) item proves nothing.
		var status string
		err := s.db.QueryRow(`SELECT status FROM items WHERE id = ?;`, source).Scan(&status)
		if err == nil && status != StatusDeadLetter {
			return "the dead-lettered item is now " + status
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			autoCloseLog("routerstore: retire notices: %s: %v", source, err)
		}
	}
	return ""
}
