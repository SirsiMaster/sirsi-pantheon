package routerstore

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestThreadMigrationIsCeilingAndUpgradesV15(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	s, err := OpenPath(seedFromTemplate(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if got := MaxSupportedSchemaVersion(); got != 32 {
		t.Fatalf("schema ceiling = %d, want 32", got)
	}
	var version int
	err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if err != nil {
		t.Fatal(err)
	}
	if version != 32 {
		t.Fatalf("fresh schema = %d, want 32", version)
	}
	// Rewind v21's scope columns/indexes too (drop the index before the columns
	// it references — SQLite errors "error in index ... after drop column"
	// otherwise), so the faked user_version=15 pairs with a GENUINELY v15
	// physical schema rather than a v21 schema wearing an old version number.
	// A forward migration must never see a duplicate-column error from this
	// fixture (SSA review, PR #745): if it did, migrate() now fails closed
	// instead of silently committing a partially-applied schema.
	rewindTaskIdentityV31(t, s)
	_, err = s.db.Exec(`DROP TABLE threads;
		DROP INDEX idx_items_scope; DROP INDEX idx_tasks_scope;
		ALTER TABLE items DROP COLUMN project_id; ALTER TABLE items DROP COLUMN router_namespace;
		ALTER TABLE tasks DROP COLUMN project_id; ALTER TABLE tasks DROP COLUMN router_namespace;
		ALTER TABLE items DROP COLUMN acked_at;
		ALTER TABLE items DROP COLUMN first_claimed_at; -- v27 rewound too
		ALTER TABLE tasks DROP COLUMN first_claimed_at; -- v28 rewound too
		DROP INDEX idx_lane_machine_pins_active; DROP TABLE lane_machine_pins; /* v30 */ ALTER TABLE sessions DROP COLUMN token_id; -- v29 rewound too
		DROP INDEX idx_host_tokens_machine_id; ALTER TABLE host_tokens DROP COLUMN machine_id;
		PRAGMA user_version=15;`)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = OpenPath(seedFromTemplate(t, path))
	if err != nil {
		t.Fatalf("v15 to v16: %v", err)
	}
	defer s.Close()
	_, err = s.ListThreads()
	if err != nil {
		t.Fatalf("threads absent after v15 to v16: %v", err)
	}
}

func TestUpsertAndListThreads(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "router.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := ThreadRecord{ThreadID: "thr-1", Agent: "codex-pantheon", Status: "active", LastSeenAt: "2026-08-06T09:00:00Z", Payload: []byte(`{"thread_id":"thr-1"}`)}
	err = s.UpsertThreads([]ThreadRecord{want})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ThreadID != want.ThreadID || string(got[0].Payload) != string(want.Payload) {
		t.Fatalf("threads = %#v", got)
	}
}

// TestGetThreadRecord pins the bounded own-thread read: it must return the
// exact row (including payload) for a known id, ErrThreadUnknown for an
// absent one, and must NOT be perturbed by sibling rows in the table — the
// whole point of adding it instead of reusing ListThreads (SSA 2026-10-18:
// a full ListThreads response for a single-row lookup is large enough to hit
// relay body-size/timeout ceilings under load).
func TestGetThreadRecord(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "router.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := ThreadRecord{ThreadID: "thr-1", Agent: "codex-pantheon", Status: "active", LastSeenAt: "2026-08-06T09:00:00Z", Payload: []byte(`{"thread_id":"thr-1"}`)}
	other := ThreadRecord{ThreadID: "thr-2", Agent: "claude-test", Status: "active", LastSeenAt: "2026-08-06T09:00:00Z", Payload: []byte(`{"thread_id":"thr-2"}`)}
	if err := s.UpsertThreads([]ThreadRecord{want, other}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetThreadRecord("thr-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != want.ThreadID || got.Agent != want.Agent || string(got.Payload) != string(want.Payload) {
		t.Fatalf("GetThreadRecord = %#v, want %#v", got, want)
	}
	if _, err := s.GetThreadRecord("thr-missing"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("GetThreadRecord(missing) error = %v, want ErrThreadUnknown", err)
	}
}

func TestConcurrentThreadUpsertsPreserveDistinctRowsAndTerminalState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	a, err := OpenPath(seedFromTemplate(t, path))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenPath(seedFromTemplate(t, path))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	active := func(id string) ThreadRecord {
		return ThreadRecord{ThreadID: id, Agent: "codex-pantheon", Status: "active", LastSeenAt: "2026-08-06T09:00:00Z", Payload: []byte(`{"status":"active"}`)}
	}
	done := make(chan error, 2)
	go func() { done <- a.UpsertThreads([]ThreadRecord{active("thr-a")}) }()
	go func() { done <- b.UpsertThreads([]ThreadRecord{active("thr-b")}) }()
	for range 2 {
		if chErr := <-done; chErr != nil {
			t.Fatal(chErr)
		}
	}
	rows, err := a.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("concurrent registrations left %d rows, want 2", len(rows))
	}
	closed := active("thr-a")
	closed.Status = "closed"
	closed.LastSeenAt = "2026-08-06T09:00:30Z"
	closed.Payload = []byte(`{"status":"closed"}`)
	err = a.UpsertThreads([]ThreadRecord{closed})
	if err != nil {
		t.Fatal(err)
	}
	staleHeartbeat := active("thr-a")
	staleHeartbeat.LastSeenAt = "2026-08-06T09:01:00Z"
	err = b.UpsertThreads([]ThreadRecord{staleHeartbeat})
	if err != nil {
		t.Fatal(err)
	}
	rows, err = a.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ThreadID == "thr-a" && row.Status != "closed" {
			t.Fatalf("late heartbeat revived terminal row: %#v", row)
		}
	}
}

func TestHeartbeatCannotImplicitlyResumeConcurrentSuspend(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "router.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	record := ThreadRecord{ThreadID: "thr", Agent: "a", Status: "active", LastSeenAt: "2026-08-06T09:00:00Z", Payload: []byte(`{"status":"active"}`)}
	err = s.UpsertThreads([]ThreadRecord{record})
	if err != nil {
		t.Fatal(err)
	}
	suspendedAt := "2026-08-06T09:01:00Z"
	suspended := record
	suspended.Status = "suspended"
	suspended.LastSeenAt = suspendedAt
	suspended.Payload = []byte(`{"status":"suspended"}`)
	err = s.UpsertThreads([]ThreadRecord{suspended})
	if err != nil {
		t.Fatal(err)
	}
	lateHeartbeat := record
	lateHeartbeat.LastSeenAt = "2026-08-06T09:02:00Z"
	err = s.UpsertThreads([]ThreadRecord{lateHeartbeat})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "suspended" {
		t.Fatalf("late heartbeat implicitly resumed suspended thread: %#v", rows)
	}
	err = s.ResumeThreadCAS(lateHeartbeat, suspendedAt)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "active" {
		t.Fatalf("explicit resume did not persist: %#v", rows)
	}
}

func TestStaleCrossRowSnapshotCannotOverwriteNewerHeartbeat(t *testing.T) {
	s, err := OpenPath(seedFromTemplate(t, filepath.Join(t.TempDir(), "router.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rec := func(id, seen, item string) ThreadRecord {
		return ThreadRecord{ThreadID: id, Agent: "a", Status: "active", LastSeenAt: seen, Payload: []byte(`{"current_item":"` + item + `"}`)}
	}
	err = s.UpsertThreads([]ThreadRecord{rec("a", "2026-08-06T09:00:00Z", "old-a"), rec("b", "2026-08-06T09:00:00Z", "old-b")})
	if err != nil {
		t.Fatal(err)
	}
	err = s.UpsertThreads([]ThreadRecord{rec("b", "2026-08-06T09:02:00Z", "new-b")})
	if err != nil {
		t.Fatal(err)
	}
	err = s.UpsertThreads([]ThreadRecord{rec("a", "2026-08-06T09:01:00Z", "new-a"), rec("b", "2026-08-06T09:00:00Z", "old-b")})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ThreadID == "a" && string(row.Payload) != `{"current_item":"new-a"}` {
			t.Fatalf("valid target update rolled back: %s", row.Payload)
		}
		if row.ThreadID == "b" && string(row.Payload) != `{"current_item":"new-b"}` {
			t.Fatalf("stale cross-row overwrite: %s", row.Payload)
		}
	}
}
