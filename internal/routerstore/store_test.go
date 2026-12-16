package routerstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// newTestStore opens an isolated in-memory store with a fixed clock so opened/
// closed timestamps are deterministic. Each test gets its own Store, so there
// is no package-global state to swap and no need for t.Parallel guards
// (repo lessons #129/#131/#139).
func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	// A distinct DSN per test keeps in-memory DBs isolated even if the driver
	// shares a cache; ":memory:" alone is per-connection and we cap conns to 1.
	s := openBackendStore(t, ":memory:")
	fixed := time.Date(2026, 7, 2, 15, 4, 5, 0, time.UTC)
	s.now = func() time.Time { return fixed }
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOpenAndMigrateIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "router.db")
	s1, err := OpenPath(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if _, sendErr := s1.Send("a", "b", "hello", "review", "do it"); sendErr != nil {
		t.Fatalf("Send: %v", sendErr)
	}
	if closeErr := s1.Close(); closeErr != nil {
		t.Fatalf("Close store: %v", closeErr)
	}
	// Re-open the same file: migrate must be idempotent and data must persist.
	s2, err := OpenPath(path)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer s2.Close()
	all, err := s2.ListAll(context.Background())
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("want 1 persisted item, got %d", len(all))
	}
}

// TestConcurrentOpenMigratesOnce reproduces the cross-process migration race:
// several openers hit a FRESH database at once, each starting at user_version 0.
// Every one of them runs Open (its own *sql.DB, like a separate process). With
// the naive read-then-migrate, a slower opener re-ran an applied step and failed
// with "duplicate column name: lease_token"; with the BEGIN IMMEDIATE + in-lock
// re-check, all succeed and the schema ends up applied exactly once.
func TestConcurrentOpenMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	const openers = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, openers)
	for i := 0; i < openers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start // release all at once to maximize contention on the fresh DB
			s, err := OpenPath(path)
			if err != nil {
				errs <- err
				return
			}
			_ = s.Close()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Open on a fresh DB failed (migration race): %v", err)
	}
	// The migrated schema must be intact and usable exactly once.
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("post-race Open: %v", err)
	}
	defer s.Close()
	if _, err := s.Send("a", "b", "post-race", "review", "works"); err != nil {
		t.Fatalf("Send on post-race store: %v", err)
	}
}

func TestSendGetClose(t *testing.T) {
	s := newTestStore(t)

	id, err := s.Send("claude-pantheon", "codex-pantheon", "Router v2 review", "review", "please bind")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	got, err := s.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.From != "claude-pantheon" || got.To != "codex-pantheon" {
		t.Errorf("routing mismatch: from=%q to=%q", got.From, got.To)
	}
	if got.Type != "review" {
		t.Errorf("type mismatch: type=%q", got.Type)
	}
	// A new item has never been wake-touched — mirrors work.SendTyped writing
	// no wake_* frontmatter.
	if got.WakeStatus != "" || got.WakeAttemptedAt != "" || got.WakeAdapter != "" || got.WakeError != "" {
		t.Errorf("new item carries wake state: %+v", got)
	}
	if got.Status != "open" {
		t.Errorf("new item status = %q, want open", got.Status)
	}
	if got.Instructions != "please bind" {
		t.Errorf("instructions = %q", got.Instructions)
	}
	if got.Opened == "" || got.Closed != "" {
		t.Errorf("timestamps: opened=%q closed=%q", got.Opened, got.Closed)
	}

	if closeErr := s.CloseItem(id, "bound and merged"); closeErr != nil {
		t.Fatalf("CloseItem: %v", closeErr)
	}
	got, err = s.Get(id)
	if err != nil {
		t.Fatalf("Get after close: %v", err)
	}
	if got.Status != "closed" {
		t.Errorf("status after close = %q, want closed", got.Status)
	}
	if got.Closed == "" {
		t.Error("closed timestamp not set")
	}
	if got.Result != "bound and merged" {
		t.Errorf("result = %q", got.Result)
	}
}

func TestCloseErrors(t *testing.T) {
	s := newTestStore(t)

	if err := s.CloseItem("nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("CloseItem(unknown) = %v, want ErrNotFound", err)
	}

	id, err := s.Send("a", "b", "t", "", "i")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := s.CloseItem(id, "first"); err != nil {
		t.Fatalf("first CloseItem: %v", err)
	}
	if err := s.CloseItem(id, "second"); !errors.Is(err, ErrAlreadyClosed) {
		t.Errorf("double CloseItem = %v, want ErrAlreadyClosed", err)
	}
}

func TestCloseEmptyResultPlaceholder(t *testing.T) {
	s := newTestStore(t)
	id, _ := s.Send("a", "b", "t", "", "i")
	if err := s.CloseItem(id, "   "); err != nil {
		t.Fatalf("CloseItem: %v", err)
	}
	got, _ := s.Get(id)
	if got.Result != "(closed without result)" {
		t.Errorf("empty-result placeholder = %q", got.Result)
	}
}

func TestGetNotFound(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Get("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(missing) = %v, want ErrNotFound", err)
	}
}

func TestSendValidation(t *testing.T) {
	tests := []struct {
		name           string
		from, to, mtyp string
		wantErr        bool
	}{
		{"ok proposal", "a", "b", "proposal", false},
		{"ok review", "a", "b", "review", false},
		{"ok decision", "a", "b", "decision", false},
		{"ok empty type", "a", "b", "", false},
		{"missing from", "", "b", "", true},
		{"missing to", "a", "", "", true},
		{"bad type", "a", "b", "gossip", true},
		// "task" is NOT in the ADR-024 §5 vocabulary (proposal|review|decision)
		// — Send holds the documented line even though work.SendTyped is lax.
		{"task rejected", "a", "b", "task", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			_, err := s.Send(tc.from, tc.to, "title", tc.mtyp, "instr")
			if (err != nil) != tc.wantErr {
				t.Errorf("Send err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestInboxFiltering(t *testing.T) {
	s := newTestStore(t)

	// Two open for alice, one open for bob, one closed for alice.
	mustPut(t, s, Item{ID: "20260101-000001-x-alice-a", From: "x", To: "alice", Title: "a", Status: "open", Opened: "t"})
	mustPut(t, s, Item{ID: "20260101-000002-x-alice-b", From: "x", To: "alice", Title: "b", Status: "open", Opened: "t"})
	mustPut(t, s, Item{ID: "20260101-000003-x-bob-c", From: "x", To: "bob", Title: "c", Status: "open", Opened: "t"})
	mustPut(t, s, Item{ID: "20260101-000004-x-alice-d", From: "x", To: "alice", Title: "d", Status: "closed", Opened: "t", Closed: "t2"})

	alice, err := s.Inbox("alice")
	if err != nil {
		t.Fatalf("Inbox(alice): %v", err)
	}
	if len(alice) != 2 {
		t.Fatalf("alice inbox = %d items, want 2 (open only)", len(alice))
	}
	// Oldest id first.
	if alice[0].ID >= alice[1].ID {
		t.Errorf("inbox not sorted oldest-first: %q then %q", alice[0].ID, alice[1].ID)
	}

	bob, _ := s.Inbox("bob")
	if len(bob) != 1 {
		t.Errorf("bob inbox = %d, want 1", len(bob))
	}

	// Empty agent → all open items (3 open across both agents).
	allOpen, _ := s.Inbox("")
	if len(allOpen) != 3 {
		t.Errorf("all-open inbox = %d, want 3", len(allOpen))
	}

	all, _ := s.ListAll(context.Background())
	if len(all) != 4 {
		t.Errorf("ListAll = %d, want 4", len(all))
	}
}

func TestPutUpsert(t *testing.T) {
	s := newTestStore(t)
	it := Item{ID: "dup", From: "a", To: "b", Title: "v1", Status: "open", Opened: "t"}
	mustPut(t, s, it)
	it.Title = "v2"
	mustPut(t, s, it)

	got, err := s.Get("dup")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "v2" {
		t.Errorf("upsert title = %q, want v2", got.Title)
	}
	all, _ := s.ListAll(context.Background())
	if len(all) != 1 {
		t.Errorf("upsert produced %d rows, want 1", len(all))
	}
}

func TestPutValidation(t *testing.T) {
	s := newTestStore(t)
	if err := s.Put(Item{ID: "", From: "a", To: "b"}); err == nil {
		t.Error("Put with empty id should error")
	}
	if err := s.Put(Item{ID: "x", Status: "weird"}); err == nil {
		t.Error("Put with invalid status should error")
	}
	// Empty status defaults to open.
	if err := s.Put(Item{ID: "y", From: "a", To: "b", Title: "t"}); err != nil {
		t.Fatalf("Put default-status: %v", err)
	}
	got, _ := s.Get("y")
	if got.Status != "open" {
		t.Errorf("defaulted status = %q, want open", got.Status)
	}
}

func TestBackfillIdempotent(t *testing.T) {
	s := newTestStore(t)
	items := []Item{
		{ID: "i1", From: "a", To: "b", Title: "one", Status: "open", Opened: "t", Instructions: "body one"},
		{ID: "i2", From: "a", To: "c", Title: "two", Status: "closed", Opened: "t", Closed: "t2", Result: "done"},
		{ID: "", From: "a", To: "b", Title: "bad"}, // malformed → recorded, skipped
	}

	rep, err := s.Backfill(items)
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if rep.Seen != 3 || rep.Inserted != 2 || rep.Updated != 0 {
		t.Errorf("first backfill report = %+v", rep)
	}
	if len(rep.Errors) != 1 {
		t.Errorf("want 1 recorded error for malformed item, got %v", rep.Errors)
	}

	// Spot-check a body round-tripped losslessly (PRD /goal #4).
	got, err := s.Get("i1")
	if err != nil {
		t.Fatalf("Get i1: %v", err)
	}
	if got.Instructions != "body one" {
		t.Errorf("body not preserved: %q", got.Instructions)
	}

	// Re-run: same input must update in place, not duplicate.
	rep2, err := s.Backfill(items)
	if err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if rep2.Inserted != 0 || rep2.Updated != 2 {
		t.Errorf("second backfill report = %+v, want 0 inserted / 2 updated", rep2)
	}
	all, _ := s.ListAll(context.Background())
	if len(all) != 2 {
		t.Errorf("after 2 backfills: %d rows, want 2 (no duplicates)", len(all))
	}
}

func TestAgentsLifecycle(t *testing.T) {
	s := newTestStore(t)

	if err := s.RegisterAgent("", 1); err == nil {
		t.Error("RegisterAgent with empty id should error")
	}
	if err := s.RegisterAgent("claude-pantheon", 4242); err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	a, err := s.GetAgent("claude-pantheon")
	if err != nil {
		t.Fatalf("GetAgent: %v", err)
	}
	if a.PID != 4242 || a.RegisteredAt == "" {
		t.Errorf("agent record = %+v", a)
	}
	firstReg := a.RegisteredAt

	// Re-register (surface restart, new pid): registered_at preserved, pid updated, no dup.
	if err := s.RegisterAgent("claude-pantheon", 9999); err != nil {
		t.Fatalf("re-RegisterAgent: %v", err)
	}
	a, _ = s.GetAgent("claude-pantheon")
	if a.PID != 9999 {
		t.Errorf("pid after re-register = %d, want 9999", a.PID)
	}
	if a.RegisteredAt != firstReg {
		t.Errorf("registered_at changed on re-register: %q → %q", firstReg, a.RegisteredAt)
	}
	agents, _ := s.ListAgents()
	if len(agents) != 1 {
		t.Errorf("ListAgents = %d, want 1 (idempotent register)", len(agents))
	}

	// Heartbeat unknown agent → ErrNotFound.
	if err := s.Heartbeat("ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Heartbeat(ghost) = %v, want ErrNotFound", err)
	}
	if err := s.Heartbeat("claude-pantheon"); err != nil {
		t.Errorf("Heartbeat: %v", err)
	}
}

func TestState(t *testing.T) {
	s := newTestStore(t)
	if _, ok, err := s.GetState("k"); err != nil || ok {
		t.Errorf("GetState(absent) = ok=%v err=%v, want ok=false", ok, err)
	}
	if err := s.SetState("last_claude_read", "20260702-000000"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	v, ok, err := s.GetState("last_claude_read")
	if err != nil || !ok || v != "20260702-000000" {
		t.Errorf("GetState = %q ok=%v err=%v", v, ok, err)
	}
	// Overwrite.
	_ = s.SetState("last_claude_read", "20260702-120000")
	v, _, _ = s.GetState("last_claude_read")
	if v != "20260702-120000" {
		t.Errorf("SetState overwrite = %q", v)
	}
}

// TestConcurrentWrites exercises the single-writer / WAL configuration under
// the race detector: many goroutines Send + Close concurrently against a
// file-backed store. Run with `go test -race`.
func TestConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenPath(filepath.Join(dir, "router.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	const workers = 16
	const perWorker = 20
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := fmt.Sprintf("w%02d-i%03d", w, i)
				if putErr := s.Put(Item{ID: id, From: "a", To: fmt.Sprintf("agent-%d", w%4), Title: "t", Status: "open", Opened: "t"}); putErr != nil {
					errCh <- putErr
					return
				}
				if closeErr := s.CloseItem(id, "ok"); closeErr != nil {
					errCh <- closeErr
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent write error: %v", err)
	}

	all, err := s.ListAll(context.Background())
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != workers*perWorker {
		t.Errorf("got %d items, want %d", len(all), workers*perWorker)
	}
	// Concurrent reads while confirming every row closed cleanly.
	for _, it := range all {
		if it.Status != "closed" {
			t.Errorf("item %s status = %q, want closed", it.ID, it.Status)
		}
	}
}

func TestSlugifyParity(t *testing.T) {
	// These expectations mirror internal/work.slugify so a Send here produces
	// the same id the file router would.
	tests := []struct{ in, want string }{
		{"Hello World", "hello-world"},
		{"  trim  ", "trim"},
		{"", "untitled"},
		{"!!!", "untitled"},
		{"UPPER_case-123", "upper-case-123"},
	}
	for _, tc := range tests {
		if got := slugify(tc.in); got != tc.want {
			t.Errorf("slugify(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Length is capped at 60.
	long := ""
	for i := 0; i < 100; i++ {
		long += "a"
	}
	if got := slugify(long); len(got) != 60 {
		t.Errorf("slugify(long) len = %d, want 60", len(got))
	}
}

func TestSendIDShape(t *testing.T) {
	s := newTestStore(t)
	id, err := s.Send("claude-pantheon", "codex-pantheon", "Router v2 review", "review", "x")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	// Fixed clock is 2026-07-02 15:04:05 UTC → prefix must match the
	// timestamp-from-to-slug convention (same as internal/work.SendTyped).
	want := "20260702-150405-claude-pantheon-codex-pantheon-router-v2-review"
	if id != want {
		t.Errorf("Send id = %q, want %q", id, want)
	}
}

func TestGetAgentNotFound(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.GetAgent("nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetAgent(nobody) = %v, want ErrNotFound", err)
	}
	agents, err := s.ListAgents()
	if err != nil {
		t.Fatalf("ListAgents empty: %v", err)
	}
	if len(agents) != 0 {
		t.Errorf("empty ListAgents = %d, want 0", len(agents))
	}
}

func mustPut(t *testing.T, s *SQLiteStore, it Item) {
	t.Helper()
	if err := s.Put(it); err != nil {
		t.Fatalf("Put(%s): %v", it.ID, err)
	}
}

// columnFor maps each routerstore.Item field to its items-table column. It is
// the single declared field↔column correspondence; TestFieldFidelityWithWorkItem
// checks it is a bijection against the live schema.
var columnFor = map[string]string{
	"ID":              "id",
	"From":            "from_agent",
	"To":              "to_agent",
	"Title":           "title",
	"Type":            "type",
	"Status":          "status",
	"Opened":          "opened",
	"Closed":          "closed",
	"Instructions":    "instructions",
	"Result":          "result",
	"WakeStatus":      "wake_status",
	"WakeAttemptedAt": "wake_attempted_at",
	"WakeAdapter":     "wake_adapter",
	"WakeError":       "wake_error",
	"BlockedBy":       "blocked_by",
	"AckedAt":         "acked_at",
}

func fieldNames(t reflect.Type) map[string]bool {
	names := make(map[string]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		names[t.Field(i).Name] = true
	}
	return names
}

// TestFieldFidelityWithWorkItem is the durable schema-fidelity guarantee
// (PRD /goal #4, zero data loss). It enforces, structurally:
//
//  1. routerstore.Item carries EXACTLY the fields of internal/work.Item —
//     every work.Item field is persisted (frontmatter or body), so a field
//     added to work.Item FAILS here until the mirror catches up, and a field
//     invented on the store side (the old Repo column) fails the reverse check;
//  2. every Item field maps to a real column in the live schema, and the
//     schema has no unmapped columns;
//  3. every field actually round-trips through Put→Get (a column that exists
//     but isn't wired into the SQL would fail here).
func TestFieldFidelityWithWorkItem(t *testing.T) {
	if pgTestDSN() != "" {
		t.Skip("introspects SQLite catalog (sqlite_master / PRAGMA); the Postgres schema is verified by scripts/check-pg-schema.sh")
	}
	workT := reflect.TypeOf(work.Item{})
	storeT := reflect.TypeOf(Item{})

	// 1. Field-set equality, both directions.
	workFields := fieldNames(workT)
	storeFields := fieldNames(storeT)
	for f := range workFields {
		if !storeFields[f] {
			t.Errorf("work.Item field %q missing from routerstore.Item — Phase-4 backfill would silently drop it (PRD /goal #4)", f)
		}
	}
	for f := range storeFields {
		if !workFields[f] {
			t.Errorf("routerstore.Item field %q does not exist in work.Item — invented columns break schema fidelity", f)
		}
	}

	// 2. Field↔column bijection against the live schema.
	s := newTestStore(t)
	rows, err := s.db.Query(`PRAGMA table_info(items);`)
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	defer rows.Close()
	schemaCols := map[string]bool{}
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, ctype      string
			dflt             any
		)
		if scanErr := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); scanErr != nil {
			t.Fatalf("scan table_info: %v", scanErr)
		}
		schemaCols[name] = true
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("table_info rows: %v", rowsErr)
	}
	for f := range storeFields {
		col, ok := columnFor[f]
		if !ok {
			t.Errorf("Item field %q has no declared column mapping — add it to columnFor and the schema", f)
			continue
		}
		if !schemaCols[col] {
			t.Errorf("Item field %q maps to column %q which is missing from the items schema", f, col)
		}
	}
	mapped := map[string]bool{}
	for _, col := range columnFor {
		mapped[col] = true
	}
	// Phase-2 §2b dispatch-contract columns are STORE-ONLY lifecycle state
	// (fenced leases, idempotency keys, singleton keys, bounded counters) —
	// deliberately NOT mirrored into work.Item: the markdown file is the human
	// audit view, and a stale or mutated file must never be able to change
	// lifecycle (§2b axiom 8). Every column outside this documented set stays
	// under the strict no-invented-columns law.
	dispatchContractCols := map[string]bool{
		// lease_updated joins the lease trio (token/expires/claimed_by) added by
		// migration 9: it timestamps the last lease mutation so an expired or
		// renewed claim is auditable. Same class — store-only lifecycle state,
		// never mirrored into the markdown item, so a mutated file cannot forge
		// lease history (§2b axiom 8).
		"lease_token": true, "lease_expires": true, "claimed_by": true, "lease_updated": true, "first_claimed_at": true,
		"attempts": true, "idem_key": true, "source_item": true,
		"failure_class": true, "occurrences": true, "first_seen": true, "last_seen": true,
		// v21 (rs-32): project/namespace scope is SERVICE-DERIVED from the admitted
		// wing binding at write time — store-only, never mirrored into work.Item, so
		// a mutated markdown file cannot forge a row's scope (same axiom-8 rationale).
		"project_id": true, "router_namespace": true,
	}
	for col := range schemaCols {
		if !mapped[col] && !dispatchContractCols[col] {
			t.Errorf("schema column %q maps to no work.Item field — invented columns are forbidden", col)
		}
	}

	// 3. Every field round-trips through Put→Get with a distinct value.
	in := Item{}
	v := reflect.ValueOf(&in).Elem()
	for i := 0; i < storeT.NumField(); i++ {
		v.Field(i).SetString("v-" + storeT.Field(i).Name)
	}
	in.ID = "fidelity-item"
	in.Status = "closed" // must be a valid status to pass Put validation
	if putErr := s.Put(in); putErr != nil {
		t.Fatalf("Put: %v", putErr)
	}
	got, err := s.Get(in.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !reflect.DeepEqual(in, got) {
		t.Errorf("field round-trip mismatch:\n put: %+v\n got: %+v", in, got)
	}
}

// TestAckItemFirstAckWins (sirsi-hardware-admin 20260913-071315): the store
// persists the FIRST acknowledgement timestamp; a later ack under a different
// clock is a no-op success (idempotent, first-ack-wins by the acked_at=”
// guard — no read-then-write window); ack never closes or changes status; an
// unknown id is ErrNotFound rather than a silent no-op.
func TestAckItemFirstAckWins(t *testing.T) {
	s := newTestStore(t)
	mustPut(t, s, Item{ID: "ack-1", From: "a", To: "b", Title: "t", Status: "open", Opened: "t"})
	t0 := time.Date(2026, 9, 13, 7, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return t0 }
	if err := s.AckItem("ack-1"); err != nil {
		t.Fatalf("first ack: %v", err)
	}
	s.now = func() time.Time { return t0.Add(time.Hour) }
	if err := s.AckItem("ack-1"); err != nil {
		t.Fatalf("repeat ack must be a no-op success: %v", err)
	}
	got, err := s.Get("ack-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.AckedAt != t0.Format(time.RFC3339) {
		t.Fatalf("first ack must win: got %q, want %q", got.AckedAt, t0.Format(time.RFC3339))
	}
	if got.Status != "open" {
		t.Fatalf("ack must not close or change status: got %q", got.Status)
	}
	if err := s.AckItem("no-such-item"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: want ErrNotFound, got %v", err)
	}
}

// TestCloseItemConcurrentDoubleClose proves the close guard is atomic: two
// goroutines racing to close the same item must yield EXACTLY one success and
// one ErrAlreadyClosed, every trial. The pre-fix Get→check→UPDATE window let
// both closers win (TOCTOU). Run with -race.
func TestCloseItemConcurrentDoubleClose(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	const trials = 200
	for i := 0; i < trials; i++ {
		id := fmt.Sprintf("race-%03d", i)
		if err := s.Put(Item{ID: id, From: "a", To: "b", Title: "t", Status: "open", Opened: "t"}); err != nil {
			t.Fatalf("trial %d: Put: %v", i, err)
		}
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for g := 0; g < 2; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- s.CloseItem(id, "winner")
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		var nilCount, alreadyClosed int
		for err := range errs {
			switch {
			case err == nil:
				nilCount++
			case errors.Is(err, ErrAlreadyClosed):
				alreadyClosed++
			default:
				t.Fatalf("trial %d: unexpected error: %v", i, err)
			}
		}
		if nilCount != 1 || alreadyClosed != 1 {
			t.Fatalf("trial %d: nil=%d alreadyClosed=%d, want exactly one of each", i, nilCount, alreadyClosed)
		}
	}
}

// adaptWorkItem is the Phase-4 importer adaptation, spelled out field-for-field.
// TestFieldFidelityWithWorkItem guarantees this list is complete.
func adaptWorkItem(w work.Item) Item {
	return Item{
		ID:              w.ID,
		From:            w.From,
		To:              w.To,
		Title:           w.Title,
		Type:            w.Type,
		Status:          w.Status,
		Opened:          w.Opened,
		Closed:          w.Closed,
		Instructions:    w.Instructions,
		Result:          w.Result,
		WakeStatus:      w.WakeStatus,
		WakeAttemptedAt: w.WakeAttemptedAt,
		WakeAdapter:     w.WakeAdapter,
		WakeError:       w.WakeError,
	}
}

// TestExportMarkdownRoundTrip proves the PRD recovery path honestly:
// real file-router items (written by work.SendTyped/Close/SetWake) →
// work.ListAll → Backfill → ExportMarkdown must reproduce the ORIGINAL FILES
// BYTE-FOR-BYTE, and work.ListAll over the exported tree must parse back to
// equal items. If the SQLite index is ever corrupted or distrusted, this is
// the proof the dump is readable by the existing file router with zero loss.
func TestExportMarkdownRoundTrip(t *testing.T) {
	root := t.TempDir()

	// Items written by the REAL file-router writers, covering: typed + wake
	// annotation (open), untyped + closed with result, typed + wake-unavailable
	// + closed without result (placeholder).
	id1, err := work.SendTyped(root, "claude-pantheon", "codex-pantheon", "review the store", "review", "please bind\n\nwith care")
	if err != nil {
		t.Fatalf("SendTyped: %v", err)
	}
	if wakeErr := work.SetWake(root, id1, work.WakeAnnotation{
		Status: "wake-attempted", AttemptedAt: "2026-07-02T15:04:05Z", Adapter: "cli-spawn",
	}); wakeErr != nil {
		t.Fatalf("SetWake: %v", wakeErr)
	}
	id2, err := work.Send(root, "alice", "bob", "plain item", "just do it")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if closeErr := work.Close(root, id2, "done & merged"); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	id3, err := work.SendTyped(root, "x-agent", "y-agent", "third: a decision", "decision", "decide")
	if err != nil {
		t.Fatalf("SendTyped: %v", err)
	}
	if wakeErr := work.SetWake(root, id3, work.WakeAnnotation{
		Status: "wake-unavailable", AttemptedAt: "2026-07-02T15:04:06Z", Adapter: "launchagent", Error: "no adapter for y-agent",
	}); wakeErr != nil {
		t.Fatalf("SetWake: %v", wakeErr)
	}
	if closeErr := work.Close(root, id3, ""); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}

	// file → Backfill (the Phase-4 importer spine).
	fileItems, err := work.ListAll(root)
	if err != nil {
		t.Fatalf("work.ListAll: %v", err)
	}
	if len(fileItems) != 3 {
		t.Fatalf("fixture items = %d, want 3", len(fileItems))
	}
	items := make([]Item, 0, len(fileItems))
	for _, w := range fileItems {
		items = append(items, adaptWorkItem(w))
	}
	s := newTestStore(t)
	rep, err := s.Backfill(items)
	if err != nil || rep.Inserted != 3 || len(rep.Errors) != 0 {
		t.Fatalf("Backfill = %+v, err=%v", rep, err)
	}

	// Backfill → ExportMarkdown into a fresh root's items/ dir.
	exportRoot := t.TempDir()
	n, err := s.ExportMarkdown(filepath.Join(exportRoot, "items"))
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}
	if n != 3 {
		t.Fatalf("ExportMarkdown wrote %d files, want 3", n)
	}

	// Byte-comparable: exported file == original file, for every item.
	for _, w := range fileItems {
		orig, readErr := os.ReadFile(filepath.Join(root, "items", w.ID+".md"))
		if readErr != nil {
			t.Fatalf("read original %s: %v", w.ID, readErr)
		}
		exported, readErr := os.ReadFile(filepath.Join(exportRoot, "items", w.ID+".md"))
		if readErr != nil {
			t.Fatalf("read exported %s: %v", w.ID, readErr)
		}
		if !bytes.Equal(orig, exported) {
			t.Errorf("%s not byte-identical after round-trip:\n--- original ---\n%s\n--- exported ---\n%s", w.ID, orig, exported)
		}
	}

	// Parse-equal: the file router itself reads the export back losslessly.
	reparsed, err := work.ListAll(exportRoot)
	if err != nil {
		t.Fatalf("work.ListAll(export): %v", err)
	}
	if !reflect.DeepEqual(fileItems, reparsed) {
		t.Errorf("re-parsed export differs:\n orig: %+v\n export: %+v", fileItems, reparsed)
	}
}

// TestExportMarkdownErrors covers the empty-store and unwritable-dir paths.
func TestExportMarkdownErrors(t *testing.T) {
	s := newTestStore(t)
	n, err := s.ExportMarkdown(filepath.Join(t.TempDir(), "empty"))
	if err != nil || n != 0 {
		t.Errorf("empty export = (%d, %v), want (0, nil)", n, err)
	}
	// A regular FILE at the target path makes MkdirAll fail.
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	if _, err := s.Send("a", "b", "t", "", "i"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, err := s.ExportMarkdown(blocker); err == nil {
		t.Error("export into a file path should error")
	}
}

// TestCloseNilStore covers the nil-receiver guard on Store.Close.
func TestCloseNilStore(t *testing.T) {
	var s *SQLiteStore
	if err := s.Close(); err != nil {
		t.Errorf("nil Store.Close = %v, want nil", err)
	}
}

func TestSetStateEmptyKey(t *testing.T) {
	s := newTestStore(t)
	if err := s.SetState("", "v"); err == nil {
		t.Error("SetState with empty key should error")
	}
}

// TestMigrateVersioning proves the user_version machinery: a fresh database
// lands on the current schema version, and a database stamped with a FUTURE
// version is refused loudly instead of being half-migrated.
func TestMigrateVersioning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version;`).Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	wantVersion := migrations[len(migrations)-1].version
	if version != wantVersion {
		t.Errorf("fresh db user_version = %d, want %d", version, wantVersion)
	}
	// Stamp a future version and re-open: must refuse.
	if _, err := s.db.Exec(`PRAGMA user_version = 99;`); err != nil {
		t.Fatalf("stamp future version: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := OpenPath(path); err == nil {
		t.Fatal("Open of a future-versioned db should refuse, got nil error")
	}
}

func TestReadSchemaVersionAndMaxSupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := s.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	got, err := ReadSchemaVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != MaxSupportedSchemaVersion() {
		t.Fatalf("live schema=%d, max supported=%d", got, MaxSupportedSchemaVersion())
	}
}

// TestConnEstablishRetriesReadonlyContention is the regression for the 2026-08-07
// finding: pinConnWithRetry and beginImmediateWithRetry (every CLI invocation's
// FIRST touch of the store, e.g. `thread register`) only retried on isBusy, never
// on isReadonlyContention — despite writeretry.go documenting, from the
// 2026-08-06 outage, that WAL-recovery contention on this store surfaces as
// SQLITE_READONLY(8), not SQLITE_BUSY(5). A busy fleet hit exactly that gap:
// registration failed outright with no retry instead of waiting out contention
// like every other write already does.
//
// This asserts the retry GATE these two functions use — `!isBusy(err) &&
// !isReadonlyContention(err)` — actually classifies a readonly-contention error
// as retryable. It cannot drive real SQLite WAL-recovery locking deterministically
// in a fast unit test (the scenario needs a crash or concurrent -shm reinit,
// per writeretry.go's header), so it tests the same predicate contract
// TestIsReadonlyContention already covers, applied to the specific gate these
// two connection-establish functions use.
func TestConnEstablishRetriesReadonlyContention(t *testing.T) {
	err := readonlyErr()
	if isBusy(err) {
		t.Fatalf("test setup: readonlyErr() must NOT satisfy isBusy — got true")
	}
	if !isReadonlyContention(err) {
		t.Fatalf("test setup: readonlyErr() must satisfy isReadonlyContention — got false")
	}
	retryable := isBusy(err) || isReadonlyContention(err)
	if !retryable {
		t.Error("a readonly-contention error must be retryable at connection-establish, " +
			"not just at the write-retry layer — this is the exact 2026-08-07 registration-failure class")
	}
}

// TestSchemaV21AddsScopeColumns (rs-32a): schema v21 adds project_id +
// router_namespace to items and tasks (empty groundwork), on a fresh store, and
// the migration applies cleanly (MaxSupportedSchemaVersion is the current
// ceiling — 22 since the v22 read-ack column). Values stay empty —
// derivation/backfill is rs-32b.
func TestSchemaV21AddsScopeColumns(t *testing.T) {
	if MaxSupportedSchemaVersion() != 32 {
		t.Fatalf("MaxSupportedSchemaVersion = %d, want 32", MaxSupportedSchemaVersion())
	}
	path := filepath.Join(t.TempDir(), "v21.db")
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("open (v21 migration must apply cleanly): %v", err)
	}
	defer s.Close()
	if v, err := ReadSchemaVersion(path); err != nil || v != 32 {
		t.Fatalf("fresh store version = %d (err %v), want 32", v, err)
	}
	// Columns must exist and be usable (WHERE 1=0 touches no rows but binds them).
	if _, e := s.exec(`UPDATE items SET project_id='p', router_namespace='n' WHERE 1=0;`); e != nil {
		t.Fatalf("items scope columns missing: %v", e)
	}
	if _, e := s.exec(`UPDATE tasks SET project_id='p', router_namespace='n' WHERE 1=0;`); e != nil {
		t.Fatalf("tasks scope columns missing: %v", e)
	}
	// Reopen is idempotent (already at v21, applies nothing).
	s2, e2 := OpenPath(path)
	if e2 != nil {
		t.Fatalf("reopen at v21 must be idempotent: %v", e2)
	}
	_ = s2.Close()
}

// TestV20ToV21UpgradeWithExistingRows (SSA review, PR #745): a GENUINE v20
// schema — v21's columns/indexes rewound the same way the backward-version
// migration tests do — with existing rows in both items and tasks, upgrades
// to v21 with default-empty scope values and BOTH indexes present. The fresh-
// store test above never exercises an actual upgrade path or checks the
// indexes; this closes that gap.
func TestV20ToV21UpgradeWithExistingRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v20-upgrade.db")
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, sendErr := s.Send("a", "b", "pre-v21 item", "review", "exists before the scope columns land"); sendErr != nil {
		t.Fatalf("Send: %v", sendErr)
	}
	if taskErr := s.AddTask(Task{Agent: "a", TaskID: "t1", Subject: "pre-v21 task"}); taskErr != nil {
		t.Fatalf("AddTask: %v", taskErr)
	}
	rewindTaskIdentityV31(t, s)
	if _, e := s.db.Exec(`
		DROP INDEX idx_items_scope; DROP INDEX idx_tasks_scope;
		ALTER TABLE items DROP COLUMN project_id; ALTER TABLE items DROP COLUMN router_namespace;
		ALTER TABLE tasks DROP COLUMN project_id; ALTER TABLE tasks DROP COLUMN router_namespace;
		ALTER TABLE items DROP COLUMN acked_at;
		ALTER TABLE items DROP COLUMN first_claimed_at; -- v27 rewound too
		ALTER TABLE tasks DROP COLUMN first_claimed_at; -- v28 rewound too
		DROP INDEX idx_lane_machine_pins_active; DROP TABLE lane_machine_pins; /* v30 */ ALTER TABLE sessions DROP COLUMN token_id; -- v29 rewound too
		DROP INDEX idx_host_tokens_machine_id; ALTER TABLE host_tokens DROP COLUMN machine_id;
		DROP INDEX idx_task_lease_log_task; DROP INDEX idx_task_lease_log_ts; DROP TABLE task_lease_log;
		PRAGMA user_version=20;`); e != nil {
		t.Fatalf("rewind to genuine v20: %v", e)
	}
	if e := s.Close(); e != nil {
		t.Fatalf("close: %v", e)
	}

	s2, err := OpenPath(path)
	if err != nil {
		t.Fatalf("v20 to v21 upgrade must apply cleanly: %v", err)
	}
	defer s2.Close()
	if v, e := ReadSchemaVersion(path); e != nil || v != 32 {
		t.Fatalf("post-upgrade version = %d (err %v), want 32", v, e)
	}
	// Existing rows survive with default-empty scope values (no backfill guess).
	var proj, ns string
	if e := s2.db.QueryRow(`SELECT project_id, router_namespace FROM items LIMIT 1;`).Scan(&proj, &ns); e != nil {
		t.Fatalf("read upgraded items row: %v", e)
	}
	if proj != "" || ns != "" {
		t.Errorf("pre-existing item scope = (%q,%q), want empty defaults, not backfilled", proj, ns)
	}
	if e := s2.db.QueryRow(`SELECT project_id, router_namespace FROM tasks LIMIT 1;`).Scan(&proj, &ns); e != nil {
		t.Fatalf("read upgraded tasks row: %v", e)
	}
	if proj != "" || ns != "" {
		t.Errorf("pre-existing task scope = (%q,%q), want empty defaults, not backfilled", proj, ns)
	}
	// Both indexes must exist (the fresh-store test never checked this).
	for _, idx := range []string{"idx_items_scope", "idx_tasks_scope"} {
		var name string
		if e := s2.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?;`, idx).Scan(&name); e != nil {
			t.Errorf("index %s missing after v20->v21 upgrade: %v", idx, e)
		}
	}
}

// TestV21MigrationFailsClosedOnPartialDrift reproduces SSA's independent
// finding on PR #745: a physical schema where only ONE of v21's four new
// columns already exists (schema/version disagreement, not a normal fresh or
// fully-applied store) must make migrate() FAIL and roll back — never commit
// user_version=21 over a half-applied schema. The prior code treated any
// "duplicate column name" error as proof the whole step already applied,
// which is false here: only tasks.project_id pre-exists, so the v21 script's
// earlier statements (both items columns) would run and NOT be rolled back
// under that logic, silently persisting a schema with items fully scoped but
// tasks.router_namespace and both indexes missing.
func TestV21MigrationFailsClosedOnPartialDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drift.db")
	s, err := OpenPath(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Rewind to a genuine v20 physical schema, then apply ONLY ONE of the four
	// v21 columns — the drift case, distinct from both "fresh v20" and "fully
	// applied v21".
	rewindTaskIdentityV31(t, s)
	if _, e := s.db.Exec(`
		DROP INDEX idx_items_scope; DROP INDEX idx_tasks_scope;
		ALTER TABLE items DROP COLUMN project_id; ALTER TABLE items DROP COLUMN router_namespace;
		ALTER TABLE tasks DROP COLUMN project_id; ALTER TABLE tasks DROP COLUMN router_namespace;
		ALTER TABLE tasks ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE items DROP COLUMN acked_at;
		ALTER TABLE items DROP COLUMN first_claimed_at; -- v27 rewound too
		ALTER TABLE tasks DROP COLUMN first_claimed_at; -- v28 rewound too
		DROP INDEX idx_lane_machine_pins_active; DROP TABLE lane_machine_pins; /* v30 */ ALTER TABLE sessions DROP COLUMN token_id; -- v29 rewound too
		PRAGMA user_version=20;`); e != nil {
		t.Fatalf("construct drift fixture: %v", e)
	}
	if e := s.Close(); e != nil {
		t.Fatalf("close: %v", e)
	}

	s2, err := OpenPath(path)
	if err == nil {
		_ = s2.Close()
		t.Fatal("Open over a partially-drifted v20 schema returned nil error — migrate() committed a half-applied v21 schema instead of failing closed")
	}
	if !strings.Contains(err.Error(), "duplicate column name") {
		t.Fatalf("Open error = %v, want it to surface the duplicate-column drift", err)
	}
	// The failed attempt must have left the schema EXACTLY as constructed — not
	// just the version, but the physical columns/indexes too (SSA re-review,
	// PR #745: prove the two items ADD COLUMN statements that ran before the
	// duplicate-column error were actually rolled back, not merely that the
	// version number stayed at 20). Probed via a separate read-only connection
	// — s2 never opened (OpenPath failed), and a plain sql.Open bypasses
	// migrate() entirely so probing does not itself retrigger the failure.
	if v, e := ReadSchemaVersion(path); e != nil || v != 20 {
		t.Fatalf("post-failure version = %d (err %v), want unchanged at 20", v, e)
	}
	probe, err := sql.Open("sqlite", path+"?mode=ro")
	if err != nil {
		t.Fatalf("open probe: %v", err)
	}
	defer probe.Close()
	hasColumn := func(table, column string) bool {
		t.Helper()
		rows, e := probe.Query(`SELECT name FROM pragma_table_info(?);`, table)
		if e != nil {
			t.Fatalf("pragma_table_info(%s): %v", table, e)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if e := rows.Scan(&name); e != nil {
				t.Fatalf("scan column name: %v", e)
			}
			if name == column {
				return true
			}
		}
		return false
	}
	if hasColumn("items", "project_id") || hasColumn("items", "router_namespace") {
		t.Error("items carries a v21 scope column after a failed migration — the pre-error ADD COLUMN statements were not rolled back")
	}
	if !hasColumn("tasks", "project_id") {
		t.Error("tasks.project_id (the drift fixture's pre-existing column) vanished — the rollback undid more than the migration touched")
	}
	if hasColumn("tasks", "router_namespace") {
		t.Error("tasks.router_namespace exists after a failed migration — it was never supposed to be added on this path")
	}
	for _, idx := range []string{"idx_items_scope", "idx_tasks_scope"} {
		var name string
		if e := probe.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?;`, idx).Scan(&name); e != sql.ErrNoRows {
			t.Errorf("index %s exists after a failed migration (err=%v), want absent", idx, e)
		}
	}
}

// TestListAllHonorsContext proves ListAll's read is actually bound to its
// caller's ctx (QueryContext), not merely typed to accept one (rs-26, SSA
// item 20260911-014910: the client-side per-call budget in PR #735 is not the
// server-side bound). A context canceled before the call is made is the
// deterministic form of "the deadline already passed" — no timing race, no
// flaky sleep. If ListAll used db.Query (ignoring ctx) this would pass despite
// the cancellation, which is exactly the gap the fix closes.
func TestListAllHonorsContext(t *testing.T) {
	s, err := OpenPath(":memory:")
	if err != nil {
		t.Fatalf("OpenPath: %v", err)
	}
	defer s.Close()
	if err := s.Put(Item{ID: "1", From: "a", To: "b", Title: "x", Status: StatusOpen}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already done before ListAll ever touches the driver
	if _, err := s.ListAll(ctx); err == nil {
		t.Fatal("ListAll(canceled ctx) = nil error, want context.Canceled (or wrapped) — read is not bound to ctx")
	}
}

// usePostgresFixtureClock keeps synthetic elapsed-time tests relative to the
// database clock without changing the production database-clock fence.
func usePostgresFixtureClock(t *testing.T, s *SQLiteStore) {
	t.Helper()
	if s.dialect().name != "postgres" {
		return
	}
	var now time.Time
	if err := s.db.QueryRow(`SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	fixed := now.UTC().Truncate(time.Second)
	s.now = func() time.Time { return fixed }
}
