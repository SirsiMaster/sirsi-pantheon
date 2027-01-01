package routerstore

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestOwnedThreadUpdateLocalAndRemote(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a", "other"})
	for _, tc := range []struct {
		name  string
		write func(ThreadRecord) (bool, error)
	}{
		{"local", f.backend.UpsertThreadCAS}, {"remote-multiscope", f.client("cloud-a").UpsertThreadCAS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ThreadRecord{ThreadID: "owned-" + tc.name, Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: "2026-10-24T10:00:00Z", Payload: []byte(`{"answer_role":false}`)}
			if ok, err := f.backend.UpsertThreadCAS(r); err != nil || !ok {
				t.Fatal(ok, err)
			}
			next := r
			next.UpdateOnlyAgent = "cloud-a"
			next.Expected = threadSnapshot(r)
			next.LastSeenAt = "2026-10-24T11:00:00Z"
			next.Payload = []byte(`{"answer_role":true}`)
			if ok, err := tc.write(next); err != nil || !ok {
				t.Fatalf("matching update: %v %v", ok, err)
			}
			if _, err := f.backend.db.Exec(`UPDATE threads SET agent=? WHERE thread_id=?`, "other", r.ThreadID); err != nil {
				t.Fatal(err)
			}
			next.LastSeenAt = "2026-10-24T12:00:00Z"
			if ok, err := tc.write(next); err != nil || ok {
				t.Fatalf("owner changed: %v %v", ok, err)
			}
			got, err := f.backend.GetThreadRecord(r.ThreadID)
			if err != nil || got.Agent != "other" || got.LastSeenAt != "2026-10-24T11:00:00Z" {
				t.Fatalf("changed row: %+v %v", got, err)
			}
			next.ThreadID = "absent-" + tc.name
			if ok, err := tc.write(next); err != nil || ok {
				t.Fatalf("absent row: %v %v", ok, err)
			}
			if _, err := f.backend.GetThreadRecord(next.ThreadID); err != ErrThreadUnknown {
				t.Fatalf("missing row inserted: %v", err)
			}
			next.ThreadID = r.ThreadID
			next.UpdateOnlyAgent = "other"
			if ok, err := tc.write(next); err == nil || ok {
				t.Fatalf("inconsistent owner accepted: %v %v", ok, err)
			}
		})
	}
}

func TestOwnedThreadUpdateWireFailsClosed(t *testing.T) {
	r := ThreadRecord{ThreadID: "own", Agent: "a", UpdateOnlyAgent: "a", Expected: SnapshotThread(ThreadRecord{Status: "active", Payload: []byte(`{}`)})}
	wire, _ := json.Marshal([]any{"thread-owned-update.v3", r})
	var legacy ThreadRecord
	if err := json.Unmarshal(wire, &legacy); err == nil {
		t.Fatal("legacy decoder accepted update restriction")
	}
	var got ThreadRecord
	if err := decodeThreadCASArgument(wire, &got); err != nil || got.UpdateOnlyAgent != "a" {
		t.Fatalf("decode: %+v %v", got, err)
	}
	// The previous servers recognize only v1 or v2 markers;
	// a v3 request must never be downgraded to their earlier predicates.
	var parts []json.RawMessage
	if err := json.Unmarshal(wire, &parts); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := json.Unmarshal(parts[0], &version); err != nil || version != "thread-owned-update.v3" {
		t.Fatal("v3 marker lost")
	}
	for _, marker := range []string{"thread-owned-update.v1", "thread-owned-update.v2"} {
		oldWire, _ := json.Marshal([]any{marker, r})
		if err := decodeThreadCASArgument(oldWire, &got); err == nil {
			t.Fatalf("old marker %s accepted", marker)
		}
	}
	for _, n := range []int{0, 31, 33} {
		invalid := r
		invalid.Expected = &ThreadSnapshot{PayloadSHA256: make([]byte, n)}
		invalidWire, _ := json.Marshal([]any{"thread-owned-update.v3", invalid})
		if err := decodeThreadCASArgument(invalidWire, &got); err == nil {
			t.Fatalf("invalid digest length %d accepted", n)
		}
	}
	plain, _ := json.Marshal(r)
	if err := decodeThreadCASArgument(plain, &got); err == nil {
		t.Fatal("unversioned restriction accepted")
	}
	for _, invalid := range []ThreadRecord{{Agent: "a", UpdateOnlyAgent: "b", Expected: &ThreadSnapshot{}}, {Agent: "a", UpdateOnlyAgent: "a", CreateOnly: true, Expected: &ThreadSnapshot{}}, {Agent: "a"}, {Agent: "a", UpdateOnlyAgent: "a"}} {
		raw, _ := json.Marshal([]any{"thread-owned-update.v3", invalid})
		if err := decodeThreadCASArgument(raw, &got); err == nil {
			t.Fatalf("accepted invalid restriction %+v", invalid)
		}
	}
}

// The server interposition changes only the canonical agent after the caller
// formed the write, immediately before the scoped SQL predicate executes.
type ownedUpdateInterposer struct {
	*SQLiteStore
	target string
}

func (s *ownedUpdateInterposer) UpsertThreadCASScoped(r ThreadRecord, scope []string) (bool, error) {
	if r.ThreadID == s.target {
		if _, err := s.db.Exec(`UPDATE threads SET agent=? WHERE thread_id=?`, "other", r.ThreadID); err != nil {
			return false, err
		}
	}
	return s.SQLiteStore.UpsertThreadCASScoped(r, scope)
}
func TestOwnedThreadUpdateRemoteConcurrentOwnerChange(t *testing.T) {
	b := newTestStore(t)
	b.notifyDir = t.TempDir()
	h, err := Handler(&ownedUpdateInterposer{SQLiteStore: b, target: "victim"}, ServerOptions{Token: "test-bootstrap"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := b.MintScopedHostToken("cloud-host", "fixture", []string{"cloud-a", "other"})
	if err != nil {
		t.Fatal(err)
	}
	f := ssaFixture{backend: b, handler: h, token: tok}
	r := ThreadRecord{ThreadID: "victim", Agent: "cloud-a", Host: "cloud-host", Status: "active", LastSeenAt: "2026-10-24T10:00:00Z", Payload: []byte(`{"answer_role":false}`)}
	if ok, err := b.UpsertThreadCAS(r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.Expected = threadSnapshot(r)
	r.UpdateOnlyAgent = "cloud-a"
	r.LastSeenAt = "2026-10-24T11:00:00Z"
	if ok, err := f.client().UpsertThreadCAS(r); err != nil || ok {
		t.Fatalf("race: %v %v", ok, err)
	}
	got, err := b.GetThreadRecord("victim")
	if err != nil || got.Agent != "other" || got.LastSeenAt != "2026-10-24T10:00:00Z" {
		t.Fatalf("race overwrote changed row: %+v %v", got, err)
	}
}

func TestOwnedThreadUpdateRetainsLifecycleAndHostFences(t *testing.T) {
	s := newTestStore(t)
	for _, tc := range []struct {
		name, status, oldHost, newHost string
		want                           bool
	}{
		{"matching", "active", "host-a", "host-a", true},
		{"foreign-host", "active", "host-a", "host-b", false},
		{"closed", "closed", "host-a", "host-a", false},
		{"suspended", "suspended", "host-a", "host-a", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := ThreadRecord{ThreadID: tc.name, Agent: "lane", Host: tc.oldHost, Status: tc.status, LastSeenAt: "2026-10-24T10:00:00Z", Payload: []byte(`{}`)}
			if err := s.UpsertThreads([]ThreadRecord{old}); err != nil {
				t.Fatal(err)
			}
			next := old
			next.UpdateOnlyAgent = "lane"
			next.Expected = threadSnapshot(old)
			next.Host = tc.newHost
			next.Status = "active"
			next.LastSeenAt = "2026-10-24T11:00:00Z"
			if ok, err := s.UpsertThreadCAS(next); err != nil || ok != tc.want {
				t.Fatalf("applied=%v err=%v want=%v", ok, err, tc.want)
			}
		})
	}
}

func threadSnapshot(r ThreadRecord) *ThreadSnapshot {
	return SnapshotThread(r)
}

func TestOwnedThreadUpdateFencesEveryObservedColumn(t *testing.T) {
	s := newTestStore(t)
	for _, tc := range []struct {
		name, sql string
		value     any
	}{
		{"status", `UPDATE threads SET status=? WHERE thread_id=?`, "blocked"},
		{"last-seen", `UPDATE threads SET last_seen_at=? WHERE thread_id=?`, "2026-10-24T10:00:01Z"},
		{"payload", `UPDATE threads SET payload=? WHERE thread_id=?`, []byte(`{"answer_role":true}`)},
		{"host", `UPDATE threads SET host=? WHERE thread_id=?`, "host-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := ThreadRecord{ThreadID: tc.name, Agent: "lane", Host: "host-a", Status: "active", LastSeenAt: "2026-10-24T10:00:00Z", Payload: []byte(`{"answer_role":false}`)}
			if ok, err := s.UpsertThreadCAS(before); err != nil || !ok {
				t.Fatal(ok, err)
			}
			next := before
			next.UpdateOnlyAgent = before.Agent
			next.Expected = threadSnapshot(before)
			next.LastSeenAt = "2026-10-24T11:00:00Z"
			if _, err := s.db.Exec(tc.sql, tc.value, before.ThreadID); err != nil {
				t.Fatal(err)
			}
			changed, err := s.GetThreadRecord(before.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := s.UpsertThreadCAS(next); err != nil || ok {
				t.Fatalf("stale %s: applied=%v err=%v", tc.name, ok, err)
			}
			after, err := s.GetThreadRecord(before.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Agent != changed.Agent || after.Status != changed.Status || after.LastSeenAt != changed.LastSeenAt || after.Host != changed.Host || !bytes.Equal(after.Payload, changed.Payload) {
				t.Fatalf("stale write changed row: before=%+v after=%+v", changed, after)
			}
		})
	}
}

// A second SQLite connection waits for the concurrent writer, then must hash
// its committed payload inside the update transaction instead of overwriting it.
// A restricted writer does not make the legacy write path conditional. This
// control records the mixed-writer boundary until all writers are fenced.
func TestLegacyThreadUpdateCanOverwriteOwnedUpdate(t *testing.T) {
	t.Setenv("SIRSI_TEST_PG_DSN", "")
	s, _ := pruneStores(t)
	original := pruneRecord()
	seedPruneRecord(t, s, original)
	owned := original
	owned.UpdateOnlyAgent = original.Agent
	owned.Expected = SnapshotThread(original)
	owned.LastSeenAt = "2026-08-06T09:01:00.000000000Z"
	owned.Payload = []byte(`{"status":"active","answer_role":true}`)
	if ok, err := s.UpsertThreadCAS(owned); err != nil || !ok {
		t.Fatalf("owned update: applied=%v err=%v", ok, err)
	}
	legacy := original // read before the owned update
	legacy.LastSeenAt = "2026-08-06T09:02:00.000000000Z"
	if ok, err := s.UpsertThreadCAS(legacy); err != nil || !ok {
		t.Fatalf("legacy update: applied=%v err=%v", ok, err)
	}
	got, err := s.GetThreadRecord(original.ThreadID)
	if err != nil || !bytes.Equal(got.Payload, original.Payload) {
		t.Fatalf("expected stale legacy payload to replace owned update: %+v %v", got, err)
	}
}

func TestOwnedThreadUpdateSQLiteConcurrentPayload(t *testing.T) {
	t.Setenv("SIRSI_TEST_PG_DSN", "")
	s, peer := pruneStores(t)
	r := pruneRecord()
	seedPruneRecord(t, s, r)
	next := r
	next.UpdateOnlyAgent = r.Agent
	next.Expected = SnapshotThread(r)
	next.LastSeenAt = "2026-08-06T10:00:00.000000000Z"
	blocker, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	changed := []byte(`{"status":"active","item":"concurrent"}`)
	if _, err := blocker.Exec(`UPDATE threads SET payload=? WHERE thread_id=?`, changed, r.ThreadID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		applied bool
		err     error
	}
	var got result
	done := make(chan struct{})
	go func() { defer close(done); got.applied, got.err = peer.UpsertThreadCAS(next) }()
	defer func() {
		_ = blocker.Rollback()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("writer did not exit")
		}
	}()
	select {
	case <-done:
		t.Fatalf("writer returned while competing transaction held: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("writer did not finish")
	}
	if got.err != nil || got.applied {
		t.Fatalf("stale write: %+v", got)
	}
	after, err := s.GetThreadRecord(r.ThreadID)
	if err != nil || !bytes.Equal(after.Payload, changed) || after.Agent != r.Agent {
		t.Fatalf("changed row overwritten: %+v %v", after, err)
	}
}
