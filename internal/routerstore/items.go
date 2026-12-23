package routerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// itemCols is the canonical items column list, in the exact order scanItem
// reads them. One definition keeps Put/Get/Inbox/ListAll from drifting;
// TestFieldFidelityWithWorkItem enforces the columns↔Item-fields bijection.
const itemCols = "id, from_agent, to_agent, title, type, status, opened, closed, instructions, result, wake_status, wake_attempted_at, wake_adapter, wake_error, blocked_by, acked_at"

// validStatus reports whether status is one of the accepted item states —
// the file-router pair (open/closed) plus the Phase-2 §2b lifecycle states,
// so a store export/backfill round-trips lifecycle rows without loss.
func validStatus(status string) bool {
	switch status {
	case StatusOpen, StatusClosed, StatusClaimed, StatusWorking, StatusBlocked, StatusDeadLetter, StatusCompleted:
		return true
	}
	return false
}

// Put inserts or replaces (upserts) an item by id. It is the low-level mirror
// primitive used by Backfill to project a markdown item into the index. Callers
// that want the send/close lifecycle should use Send and Close instead.
//
// Put is idempotent on id: re-putting the same id overwrites the row, so a
// backfill can run repeatedly without duplicating rows (PRD Phase 4 importer
// idempotency, applied here at the store layer).
//
// Put deliberately does NOT validate Type against the ADR-024 §5 vocabulary:
// internal/work.SendTyped never rejects unknown type strings, so an existing
// items/*.md may carry one — a mirror that refused it would drop the item and
// violate the zero-data-loss goal (PRD /goal #4). Vocabulary enforcement lives
// on Send, the store's new-item write path, matching the file router.
func (s *SQLiteStore) Put(it Item) error {
	if strings.TrimSpace(it.ID) == "" {
		return fmt.Errorf("%w: routerstore: Put: id is required", ErrInvalidInput)
	}
	if it.Status == "" {
		it.Status = "open"
	}
	if !validStatus(it.Status) {
		return fmt.Errorf("%w: routerstore: Put: invalid status %q", ErrInvalidInput, it.Status)
	}
	const q = `
INSERT INTO items (` + itemCols + `)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    from_agent=excluded.from_agent,
    to_agent=excluded.to_agent,
    title=excluded.title,
    type=excluded.type,
    status=excluded.status,
    opened=excluded.opened,
    closed=excluded.closed,
    instructions=excluded.instructions,
    result=excluded.result,
    wake_status=excluded.wake_status,
    wake_attempted_at=excluded.wake_attempted_at,
    wake_adapter=excluded.wake_adapter,
    wake_error=excluded.wake_error,
    blocked_by=excluded.blocked_by,
    acked_at=excluded.acked_at;`
	_, err := s.exec(q,
		it.ID, it.From, it.To, it.Title, it.Type, it.Status, it.Opened, it.Closed,
		it.Instructions, it.Result,
		it.WakeStatus, it.WakeAttemptedAt, it.WakeAdapter, it.WakeError, it.BlockedBy,
		it.AckedAt,
	)
	if err != nil {
		return fmt.Errorf("routerstore: Put %q: %w", it.ID, err)
	}
	return nil
}

// AckItem records the recipient's FIRST acknowledgement that an item's body
// was read (sirsi-hardware-admin 20260913-071315; A2A property 6). It never
// closes the item and never touches status or completion semantics — that
// stays with CloseItem/Complete. First-ack-wins and idempotent by
// construction: the UPDATE is guarded on acked_at=” so a repeat matches no
// row and is a no-op success, with no read-then-write window for two
// concurrent acks to both "win". Zero rows affected is therefore either
// "already acked" (success) or "no such item" (ErrNotFound) — disambiguated
// by a Get, never by inference. Identity (recipient-only) is enforced one
// layer up in dispatch.Facade.AckItem, where the actor is validated; the
// store, like CloseItem, is identity-agnostic.
func (s *SQLiteStore) AckItem(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: routerstore: AckItem: id is required", ErrInvalidInput)
	}
	res, err := s.exec(`UPDATE items SET acked_at = ? WHERE id = ? AND acked_at = '';`,
		s.clock().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("routerstore: AckItem %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, gerr := s.Get(id); gerr != nil {
		return gerr
	}
	return nil // already acknowledged — the first timestamp stands
}

// ReopenItem is the exact inverse of CloseItem: a closed item goes back to open,
// its close result is preserved (appended to the body with note, never lost),
// and the closed timestamp is cleared. The UPDATE is guarded on status='closed',
// so a repeat or a race matches no row; zero rows is disambiguated by a Get.
// Who may reopen is decided one layer up in dispatch.Facade.Reopen; the store is
// identity-agnostic, like CloseItem.
func (s *SQLiteStore) ReopenItem(id, note string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: routerstore: ReopenItem: id is required", ErrInvalidInput)
	}
	res, err := s.exec(`UPDATE items SET status='open', closed='', instructions = instructions || ? || result, result='',
		wake_status='', wake_error='' WHERE id = ? AND status = 'closed';`, note, id)
	if err != nil {
		return fmt.Errorf("routerstore: ReopenItem %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	it, gerr := s.Get(id)
	if gerr != nil {
		return gerr
	}
	return fmt.Errorf("%w: routerstore: ReopenItem %q: item is %q, not closed", ErrInvalidInput, id, it.Status)
}

// SetBlockedBy replaces an item's optional dependency edge.
func (s *SQLiteStore) SetBlockedBy(id, blockedBy string) error {
	res, err := s.exec(`UPDATE items SET blocked_by=? WHERE id=?;`, strings.TrimSpace(blockedBy), id)
	if err != nil {
		return fmt.Errorf("routerstore: SetBlockedBy %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ReassignItem moves an unclaimed open item from one recipient to another,
// keeping its id, sender and history (ADR-072 C5: a retired name's mail drains
// to its successor, never re-sent under a new id that replies can't follow).
// The UPDATE is guarded on the current recipient, status and an empty lease, so
// a concurrent claim, close or reassign can never be overwritten; zero rows is
// disambiguated by a Get. note is appended to the instructions so the new
// recipient sees where the item came from. Who may reassign is decided one
// layer up in dispatch.Facade.Reassign; the store is identity-agnostic.
func (s *SQLiteStore) ReassignItem(id, from, to, note string) error {
	id, from, to = strings.TrimSpace(id), strings.TrimSpace(from), strings.TrimSpace(to)
	if id == "" || from == "" || to == "" {
		return fmt.Errorf("%w: routerstore: ReassignItem: id, from and to are required", ErrInvalidInput)
	}
	if from == to {
		return fmt.Errorf("%w: routerstore: ReassignItem %q: already addressed to %q", ErrInvalidInput, id, to)
	}
	res, err := s.exec(`UPDATE items SET to_agent = ?, instructions = instructions || ?, wake_status = '', wake_error = ''
		WHERE id = ? AND to_agent = ? AND status = 'open' AND lease_token = '';`, to, note, id, from)
	if err != nil {
		return fmt.Errorf("routerstore: ReassignItem %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	it, gerr := s.Get(id)
	if gerr != nil {
		return gerr
	}
	return fmt.Errorf("%w: routerstore: ReassignItem %q: not reassignable (to=%s status=%s; want to=%s, open and unclaimed)",
		ErrInvalidInput, id, it.To, it.Status, from)
}

// Send creates a new open item from→to and returns its id. The id follows the
// same convention as internal/work.SendTyped (timestamp-from-to-slug) so the
// store and the filesystem agree on ids; callers that already have a file id
// (e.g. mirroring an existing file) should use Put instead. Wake fields start
// empty, exactly as SendTyped writes no wake_* frontmatter on a new item.
//
// This is the durable-dispatch write primitive. It does NOT write any file —
// wiring the file writer and this store behind one facade is PRD Phase 3.
func (s *SQLiteStore) Send(from, to, title, msgType, instructions string) (string, error) {
	if strings.TrimSpace(from) == "" || strings.TrimSpace(to) == "" {
		return "", fmt.Errorf("%w: routerstore: Send: from and to are required", ErrInvalidInput)
	}
	if err := validateMessageType(msgType); err != nil {
		return "", err
	}
	// Send is servable over RPC, so it honors the same recipient limit as
	// SendGuarded; without this any lane token could route around it.
	// ponytail: read outside the insert tx, so a burst can overshoot the limit by
	// its concurrency; the singleton escalation lives on the SendGuarded path.
	if !recipientLimitExempt(from, to) {
		load, err := s.RecipientLoad(to)
		if err != nil {
			return "", err
		}
		if load.saturated() {
			return "", fmt.Errorf("%w: %s has %d unacknowledged items and %d started tasks untouched for 24h (limit %d)",
				ErrRecipientSaturated, to, load.Unacked, load.Stalled, RecipientHaltAt)
		}
	}
	now := s.clock()
	id := fmt.Sprintf("%s-%s-%s-%s", now.Format("20060102-150405"), slugify(from), slugify(to), slugify(title))
	it := Item{
		ID:           id,
		From:         from,
		To:           to,
		Title:        title,
		Type:         msgType,
		Status:       "open",
		Opened:       now.Format(time.RFC3339),
		Instructions: strings.TrimSpace(instructions),
	}
	return s.sendCreateOnly(it)
}

// Get loads one item by id. It returns ErrNotFound if no such item exists.
func (s *SQLiteStore) Get(id string) (Item, error) {
	row := s.db.QueryRow(`SELECT `+itemCols+` FROM items WHERE id = ?;`, id)
	it, err := scanItem(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, fmt.Errorf("routerstore: Get %q: %w", id, err)
	}
	return it, nil
}

// Inbox returns open items addressed to agent, oldest id first. If agent is
// empty it returns every open item. This is the indexed equivalent of
// internal/work.ListInbox and uses the (to_agent, status) index.
func (s *SQLiteStore) Inbox(agent string) ([]Item, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(agent) == "" {
		rows, err = s.db.Query(`SELECT ` + itemCols + ` FROM items WHERE status = 'open' ORDER BY id ASC;`)
	} else {
		rows, err = s.db.Query(`SELECT `+itemCols+` FROM items WHERE status = 'open' AND to_agent = ? ORDER BY id ASC;`, agent)
	}
	if err != nil {
		return nil, fmt.Errorf("routerstore: Inbox %q: %w", agent, err)
	}
	defer rows.Close()
	return scanItems(rows)
}

// ListAll returns every item regardless of status, oldest id first.
//
// This is the one unbounded full-table read in the hot path, so it takes a
// context and issues QueryContext (not db.Query): the server injects its
// per-request deadline (serve.go dispatch), so a full scan of a large items
// table terminates at that deadline instead of running unbounded and holding a
// connection past it. modernc.org/sqlite honors ctx cancellation, so an already
// expired ctx returns before any rows are read (TestListAllHonorsContext).
func (s *SQLiteStore) ListAll(ctx context.Context) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+itemCols+` FROM items ORDER BY id ASC;`)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ListAll: %w", err)
	}
	defer rows.Close()
	return scanItems(rows)
}

// ListPageMax bounds one ListPage response: at ~3.7 KB per item (measured 2026-10-11: 17.6k items hit the
// 64 MiB spool ceiling) a full page is ~7 MB, well inside every transport limit.
const ListPageMax = 2000

// ListPage returns up to limit items with id > afterID, oldest id first. Ids are time-ordered, so
// walking pages with the last id as the cursor visits every item that existed when the walk began
// exactly once; an item inserted behind the cursor mid-walk is not revisited (a dump is not a snapshot).
func (s *SQLiteStore) ListPage(ctx context.Context, afterID string, limit int) ([]Item, error) {
	if limit < 1 || limit > ListPageMax {
		limit = ListPageMax
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+itemCols+` FROM items WHERE id > ? ORDER BY id ASC LIMIT ?;`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ListPage: %w", err)
	}
	defer rows.Close()
	return scanItems(rows)
}

// ListAllPaged reads the whole ledger through ListPage so no single response grows with the ledger.
// A page whose last id does not advance the cursor is an error, never a retry: a server that keeps
// returning the same page must not hold the caller in an endless loop.
func ListAllPaged(ctx context.Context, s interface {
	ListPage(context.Context, string, int) ([]Item, error)
}, pageSize int) ([]Item, error) {
	if pageSize < 1 || pageSize > ListPageMax {
		pageSize = ListPageMax
	}
	var all []Item
	after := ""
	for {
		page, err := s.ListPage(ctx, after, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < pageSize {
			return all, nil
		}
		last := page[len(page)-1].ID
		if last <= after {
			return nil, fmt.Errorf("routerstore: ListAllPaged: cursor did not advance past %q (page of %d)", after, len(page))
		}
		after = last
	}
}

// ListActive returns the items that are not terminal, plus the terminal items
// they reference through blocked_by (dependency truth for the ledger). Whole-fabric
// surfaces (router ledger, router status) only need open work; ListAll reads every
// row ever written (13k+ and growing, 6-20 s per call on the service, the cause of
// the "no response within 30s" spool timeouts under concurrency).
func (s *SQLiteStore) ListActive(ctx context.Context) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+itemCols+` FROM items
		WHERE status NOT IN ('closed','completed','dead_letter')
		   OR id IN (SELECT blocked_by FROM items WHERE blocked_by<>'' AND status NOT IN ('closed','completed','dead_letter'))
		ORDER BY id ASC;`)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ListActive: %w", err)
	}
	defer rows.Close()
	return scanItems(rows)
}

// itemHeaderCols is itemCols with the two body columns blanked, same order, so
// scanItems reads it unchanged. An 8-day ListSince carried ~19 MB of bodies per
// call (2026-10-18: 5-25 s responses, clients timing out behind it as 502s).
var itemHeaderCols = strings.Replace(itemCols, "instructions, result,", "'' AS instructions, '' AS result,", 1)

// ListSince returns the active items (and their blocked_by targets) plus every item
// closed at or after since (an RFC3339 timestamp), with full bodies (history
// readback needs them). Pace surfaces want ListSinceHeaders.
func (s *SQLiteStore) ListSince(ctx context.Context, since string) ([]Item, error) {
	return s.listSince(ctx, "ListSince", itemCols, since)
}

// ListSinceHeaders is ListSince without instructions/result: the rows pace and
// turnaround surfaces (the work board) read, at a fraction of the bytes.
func (s *SQLiteStore) ListSinceHeaders(ctx context.Context, since string) ([]Item, error) {
	return s.listSince(ctx, "ListSinceHeaders", itemHeaderCols, since)
}

func (s *SQLiteStore) listSince(ctx context.Context, op, cols, since string) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM items
		WHERE status NOT IN ('closed','completed','dead_letter')
		   OR (closed<>'' AND closed >= ?)
		   OR id IN (SELECT blocked_by FROM items WHERE blocked_by<>'' AND status NOT IN ('closed','completed','dead_letter'))
		ORDER BY id ASC;`, since)
	if err != nil {
		return nil, fmt.Errorf("routerstore: %s: %w", op, err)
	}
	defer rows.Close()
	return scanItems(rows)
}

// CountClosed returns how many items are closed (status 'closed'), so a summary
// can print totals without reading the rows.
func (s *SQLiteStore) CountClosed(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE status='closed';`).Scan(&n); err != nil {
		return 0, fmt.Errorf("routerstore: CountClosed: %w", err)
	}
	return n, nil
}

// SetWake records the wake-pass annotation on an item, mirroring
// internal/work.SetWake for store-only rows (the post-cutover authority). It is
// a single UPDATE keyed on id; unknown ids return ErrNotFound so the caller can
// fall back to the file path. Empty-string fields clear their column.
func (s *SQLiteStore) SetWake(id, status, attemptedAt, adapter, wakeErr string) error {
	res, err := s.exec(
		`UPDATE items SET wake_status=?, wake_attempted_at=?, wake_adapter=?, wake_error=? WHERE id=?;`,
		status, attemptedAt, adapter, wakeErr, id,
	)
	if err != nil {
		return fmt.Errorf("routerstore: SetWake %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CloseItem marks an item closed and records its result, mirroring
// internal/work.Close. It returns ErrNotFound if the id is unknown and
// ErrAlreadyClosed if the item is already closed. (Named CloseItem, not Close,
// so it does not collide with Store.Close, which releases the DB handle.)
//
// The close is a single atomic UPDATE guarded on status='open' — there is no
// Get→check→UPDATE window, so two concurrent closers race safely: exactly one
// wins, the other gets ErrAlreadyClosed (TestCloseItemConcurrentDoubleClose).
//
// One exception: a real result replaces an auto-close note (see AutoClosed),
// once, and records the note after it.
func (s *SQLiteStore) CloseItem(id, result string) error {
	closedAt := s.clock().Format(time.RFC3339)
	body := strings.TrimSpace(result)
	if body == "" {
		body = "(closed without result)"
	}
	const q = `UPDATE items SET status='closed', closed=?, result=? WHERE id=? AND status='open';`
	res, err := s.exec(q, closedAt, body, id)
	if err != nil {
		return fmt.Errorf("routerstore: Close %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: Close %q: rows affected: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	if !AutoClosed(body) {
		// status is left alone so the wake triggers on it do not fire twice.
		const answer = `UPDATE items SET closed=?, result=? || result WHERE id=? AND status='closed' AND result LIKE ?;`
		res, err = s.exec(answer, closedAt, body+beforeAnswer, id, autoClosedPrefix+"%")
		if err != nil {
			return fmt.Errorf("routerstore: Close %q: %w", id, err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("routerstore: Close %q: rows affected: %w", id, err)
		} else if n == 1 {
			return nil
		}
	}
	// Zero rows: the guard didn't match. Re-read to disambiguate a missing id
	// (ErrNotFound) from a lost close race (ErrAlreadyClosed).
	it, getErr := s.Get(id)
	if getErr != nil {
		return getErr
	}
	if it.Status == "closed" {
		return ErrAlreadyClosed
	}
	return fmt.Errorf("%w: routerstore: Close %q: item is %q, not open", ErrInvalidInput, id, it.Status)
}

// scanItem reads one items row (in itemCols order) via the given scan func,
// shared by the single-row and multi-row readers.
func scanItem(scan func(dest ...any) error) (Item, error) {
	var it Item
	err := scan(
		&it.ID, &it.From, &it.To, &it.Title, &it.Type,
		&it.Status, &it.Opened, &it.Closed, &it.Instructions, &it.Result,
		&it.WakeStatus, &it.WakeAttemptedAt, &it.WakeAdapter, &it.WakeError, &it.BlockedBy,
		&it.AckedAt,
	)
	return it, err
}

// scanRowHook runs once per row scanned by scanItems, immediately after
// rows.Next() succeeds. Nil in production; test-only, so a deterministic
// server-side-deadline test (TestServerListAllDeadlineEndsAnInFlightRead) can
// force an in-flight read to still be running when ctx expires, instead of
// racing a timer against a small in-memory table. Like afterTaskReadHook
// (store.go), this is a bare var rather than a mutex-guarded accessor (Rule
// A21): it is set once, serially, before the single request under test is
// sent, and the TCP round-trip carrying that request is itself a
// happens-before edge for the goroutine that reads it.
var scanRowHook func()

// scanItems drains a *sql.Rows of item columns into a slice.
func scanItems(rows *sql.Rows) ([]Item, error) {
	var items []Item
	for rows.Next() {
		if scanRowHook != nil {
			scanRowHook()
		}
		it, err := scanItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("routerstore: scan: %w", err)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("routerstore: rows: %w", err)
	}
	return items, nil
}

// validateMessageType enforces the ADR-024 §5 message-type vocabulary:
// "proposal" | "review" | "decision", or "" for a plain work item. That is
// exactly the vocabulary the file router carries and enforces:
//   - internal/work.Item.Type documents it (internal/work/work.go),
//   - `sirsi router send --type` documents it (cmd/sirsi/routercmd.go), and
//   - the MCP path enforces it hard: router_submit (internal/mcp/tools.go) →
//     internal/router.Submit, whose DocType switch rejects anything else
//     ("unknown doc type").
//
// internal/work.SendTyped itself does not reject unknown strings (de-facto
// laxity at the file layer) — that is why Put/Backfill accept any type (see
// Put), while Send, the store's NEW-item path, holds the documented line.
func validateMessageType(msgType string) error {
	switch strings.TrimSpace(msgType) {
	case "", "proposal", "review", "decision":
		return nil
	default:
		return fmt.Errorf("%w: invalid type %q: ADR-024 §5 allows proposal, review, or decision", ErrInvalidInput, msgType)
	}
}
