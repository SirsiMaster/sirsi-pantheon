package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestCurrentThreadSaveRejectsStaleWholeRow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	original := &Thread{ThreadID: "thread-fence", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0, CurrentItem: "initial"}
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{original.ThreadID: original}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(records[0]); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	stale, err := loadThreadRegistryOneStore(s, original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	observed := stale.baseline[original.ThreadID]
	newer := *original
	newer.CurrentItem = "owned-update"
	newer.LastSeenAt = t0.Add(time.Second)
	next, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{newer.ThreadID: &newer}})
	if err != nil {
		t.Fatal(err)
	}
	next[0].UpdateOnlyAgent = observed.Agent
	next[0].Expected = routerstore.SnapshotThread(observed)
	if ok, err := s.UpsertThreadCAS(next[0]); err != nil || !ok {
		t.Fatalf("owned write: %v %v", ok, err)
	}
	// The later timestamp is deliberately not evidence that this writer saw the owned update.
	stale.Threads[original.ThreadID].LastSeenAt = t0.Add(2 * time.Second)
	stale.Threads[original.ThreadID].Workstream = "stale-writer"
	if err := saveThreadRegistryStore(stale, s); !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("stale save: want lost fence, got %v", err)
	}
	got, err := s.GetThreadRecord(original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "owned-update" || row.Workstream == "stale-writer" {
		t.Fatalf("owned state overwritten: %+v", row)
	}
	fresh, err := loadThreadRegistryOneStore(s, original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Threads[original.ThreadID].LastSeenAt = t0.Add(3 * time.Second)
	fresh.Threads[original.ThreadID].Workstream = "fresh-writer"
	if err := saveThreadRegistryStore(fresh, s); err != nil {
		t.Fatalf("fresh save: %v", err)
	}
	got, err = s.GetThreadRecord(original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "owned-update" || row.Workstream != "fresh-writer" {
		t.Fatalf("fresh work did not preserve both: %+v", row)
	}
}

func TestCurrentThreadSaveDoesNotReplaceConcurrentInsert(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	stale := &ThreadRegistry{Threads: map[string]*Thread{"thread-insert": {ThreadID: "thread-insert", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0.Add(time.Second), CurrentItem: "later-stale"}}, baseline: map[string]routerstore.ThreadRecord{}}
	first := *stale.Threads["thread-insert"]
	first.LastSeenAt = t0
	first.CurrentItem = "concurrent-first"
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{first.ThreadID: &first}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(records[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := saveThreadRegistryStore(stale, s); !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("concurrent insert: want lost fence, got %v", err)
	}
	got, err := s.GetThreadRecord(first.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "concurrent-first" {
		t.Fatalf("concurrent insert overwritten: %+v", row)
	}
}

// pausedThreadWriter places a real owned write between this caller's read and
// its attempted save, rather than merely checking the update's shape.
type pausedThreadWriter struct {
	routerstore.Store
	entered chan struct{}
	resume  chan struct{}
}

func (s *pausedThreadWriter) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	close(s.entered)
	<-s.resume
	return s.Store.UpsertThreadCAS(r)
}

func TestCurrentThreadSaveConcurrentOwnedWriteWins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seed := &Thread{ThreadID: "thread-concurrent", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0, CurrentItem: "initial"}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	stale, err := loadThreadRegistryOneStore(s, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	stale.Threads[seed.ThreadID].LastSeenAt = t0.Add(2 * time.Second)
	stale.Threads[seed.ThreadID].Workstream = "stale"
	paused := &pausedThreadWriter{Store: s, entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- saveThreadRegistryStore(stale, paused) }()
	finished := false
	defer func() {
		select {
		case <-paused.resume:
		default:
			close(paused.resume)
		}
		if !finished {
			select {
			case <-done:
			case <-time.After(6 * time.Second):
				t.Error("fixture writer did not stop")
			}
		}
	}()
	select {
	case <-paused.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stale writer did not reach store")
	}
	baseline := stale.baseline[seed.ThreadID]
	next := *seed
	next.LastSeenAt = t0.Add(time.Second)
	next.CurrentItem = "owned"
	recs, err = threadRecords(&ThreadRegistry{Threads: map[string]*Thread{next.ThreadID: &next}})
	if err != nil {
		t.Fatal(err)
	}
	recs[0].UpdateOnlyAgent = baseline.Agent
	recs[0].Expected = routerstore.SnapshotThread(baseline)
	ok, err := s.UpsertThreadCAS(recs[0])
	close(paused.resume)
	if err != nil || !ok {
		t.Fatalf("owned write: %v %v", ok, err)
	}
	select {
	case err := <-done:
		finished = true
		if !errors.Is(err, ErrLostLifecycleFence) {
			t.Fatalf("stale save: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale writer did not return")
	}
	got, err := s.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "owned" || row.Workstream == "stale" {
		t.Fatalf("owned update lost: %+v", row)
	}
}

func TestObservedThreadMergeKeepsUnknownFieldsAndRefusesUnknownNestedReplacement(t *testing.T) {
	baseline := routerstore.ThreadRecord{Payload: []byte(`{"thread_id":"thread","agent_id":"lane","status":"active","lane":{"future_field":true},"future_top":{"retain":true}}`)}
	var before Thread
	if err := json.Unmarshal(baseline.Payload, &before); err != nil {
		t.Fatal(err)
	}
	after := before
	after.CurrentItem = "new-item"
	payload, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeThreadPayload(baseline, payload)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(merged, &obj); err != nil {
		t.Fatal(err)
	}
	if string(obj["future_top"]) != `{"retain":true}` || string(obj["lane"]) != `{"future_field":true}` {
		t.Fatalf("unknown fields lost: %s", merged)
	}
	after.Lane = nil
	payload, err = json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mergeThreadPayload(baseline, payload); err == nil {
		t.Fatal("unknown nested field was discarded")
	}
	if _, err := mergeThreadPayload(routerstore.ThreadRecord{Payload: []byte(`null`)}, payload); err == nil {
		t.Fatal("null baseline must fail closed")
	}
}

// A pre-upgrade client still sends the unversioned whole row. This negative
// control records the remaining mixed-version risk; it is not a safety pass.
func TestLegacyThreadWriterCanStillOverwriteFencedCurrentWriter(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seed := &Thread{ThreadID: "thread-legacy", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0, CurrentItem: "initial"}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	legacy := recs[0]
	current, err := loadThreadRegistryOneStore(s, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	current.Threads[seed.ThreadID].CurrentItem = "fenced-current"
	current.Threads[seed.ThreadID].LastSeenAt = t0.Add(time.Second)
	if err := saveThreadRegistryStore(current, s); err != nil {
		t.Fatal(err)
	}
	var stale Thread
	if err := json.Unmarshal(legacy.Payload, &stale); err != nil {
		t.Fatal(err)
	}
	stale.Workstream = "legacy-overwrite"
	stale.LastSeenAt = t0.Add(2 * time.Second)
	recs, err = threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: &stale}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatalf("negative control: %v %v", ok, err)
	}
	got, err := s.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "initial" || row.Workstream != "legacy-overwrite" {
		t.Fatalf("legacy risk no longer reproduced: %+v", row)
	}
}

func TestFencedCurrentWriterAllowsQuarantineAndClose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seed := &Thread{ThreadID: "thread-lifecycle", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for i, status := range []ThreadStatus{ThreadStatusQuarantined, ThreadStatusActive, ThreadStatusClosed} {
		reg, err := loadThreadRegistryOneStore(s, seed.ThreadID)
		if err != nil {
			t.Fatal(err)
		}
		reg.Threads[seed.ThreadID].Status = status
		reg.Threads[seed.ThreadID].LastSeenAt = t0.Add(time.Duration(i+1) * time.Second)
		if err := saveThreadRegistryStore(reg, s); err != nil {
			t.Fatalf("transition to %s: %v", status, err)
		}
		got, err := s.GetThreadRecord(seed.ThreadID)
		if err != nil || got.Status != string(status) {
			t.Fatalf("transition %s: %+v %v", status, got, err)
		}
	}
}

// Exercise the real v4 client/server and a lane-scoped store against a private
// SQLite fixture. The listener and token belong only to this test.
func TestCurrentThreadSaveScopedRemoteRejectsStaleSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-admin-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := backend.MintScopedHostToken(host, "fixture", []string{"fixture-lane"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := routerstore.NewMemoryOnlyRemoteStoreForCaller(server.URL, token, "fixture-lane", "thread-remote", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seed := &Thread{ThreadID: "thread-remote", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: t0, CurrentItem: "initial"}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	stale, err := loadThreadRegistryOneStore(client, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	winner := *seed
	winner.CurrentItem = "server-winner"
	winner.LastSeenAt = t0.Add(time.Second)
	recs, err = threadRecords(&ThreadRegistry{Threads: map[string]*Thread{winner.ThreadID: &winner}})
	if err != nil {
		t.Fatal(err)
	}
	recs[0].UpdateOnlyAgent = seed.AgentID
	recs[0].Expected = routerstore.SnapshotThread(stale.baseline[seed.ThreadID])
	if ok, err := client.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatalf("remote winner: %v %v", ok, err)
	}
	stale.Threads[seed.ThreadID].Workstream = "stale-remote"
	stale.Threads[seed.ThreadID].LastSeenAt = t0.Add(2 * time.Second)
	if err := saveThreadRegistryStore(stale, client); !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("stale remote write: %v", err)
	}
	got, err := backend.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "server-winner" || row.Workstream == "stale-remote" {
		t.Fatalf("scoped server lost winner: %+v", row)
	}
}

// A genuine heartbeat must reload and re-derive its own change after losing
// the snapshot race, rather than replay its earlier whole-row payload.
func TestCurrentHeartbeatRetryPreservesConcurrentOwnedMutation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "threads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	seed := &Thread{ThreadID: "thread-retry", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: time.Now().UTC().Add(-time.Minute), CurrentItem: "old"}
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.UpsertThreadCAS(records[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	load := func(_ string, id string) (*ThreadRegistry, error) { return loadThreadRegistryOneStore(store, id) }
	attempts := 0
	save := func(_ string, reg *ThreadRegistry) error {
		attempts++
		if attempts == 1 {
			before := reg.baseline[seed.ThreadID]
			winner := *seed
			winner.CurrentItem = "concurrent-winner"
			winner.LastSeenAt = time.Now().UTC().Add(-time.Second)
			next, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{winner.ThreadID: &winner}})
			if err != nil {
				return err
			}
			next[0].UpdateOnlyAgent = before.Agent
			next[0].Expected = routerstore.SnapshotThread(before)
			if ok, err := store.UpsertThreadCAS(next[0]); err != nil || !ok {
				return fmt.Errorf("interposed owned write: applied=%v err=%v", ok, err)
			}
		}
		return saveThreadRegistryStore(reg, store)
	}
	note := "current-heartbeat"
	if _, err := heartbeatWithRegistry("fixture", seed.ThreadID, HeartbeatUpdate{LastError: &note}, load, save); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("want one lost fence then one retry, got %d", attempts)
	}
	got, err := store.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "concurrent-winner" || row.LastError != note {
		t.Fatalf("retry did not retain both updates: %+v", row)
	}
}

// An owner heartbeat arriving after the server's orphan-authority check must
// still defeat quarantine's observed-row CAS. The service and all tokens here
// belong to the temporary fixture.
type orphanInterleavingStore struct {
	routerstore.Store
	before func() error
}

func (s *orphanInterleavingStore) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	if s.before != nil {
		f := s.before
		s.before = nil
		if err := f(); err != nil {
			return false, err
		}
	}
	return s.Store.UpsertThreadCAS(r)
}

func TestCurrentOrphanQuarantineFencesInterveningHeartbeat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_AGENT_ID", "ra")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	wrapped := &orphanInterleavingStore{Store: backend}
	handler, err := routerstore.Handler(wrapped, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("SIRSI_ROUTER_URL", server.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
	old := time.Now().UTC().Add(-2 * time.Hour)
	seed := &Thread{ThreadID: "orphan-fixture", AgentID: "fixture-lane", Host: "cloud-fixture", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "initial"}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	baseline, err := backend.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	quarantine := *seed
	quarantine.Status = ThreadStatusQuarantined
	quarantine.Quarantine = &ThreadQuarantine{At: time.Now().UTC(), By: "ra", Reason: "stale", PriorStatus: ThreadStatusActive}
	wrapped.before = func() error {
		winner := *seed
		winner.LastSeenAt = old.Add(time.Second)
		winner.CurrentItem = "owner-heartbeat"
		rows, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{winner.ThreadID: &winner}})
		if err != nil {
			return err
		}
		rows[0].UpdateOnlyAgent = baseline.Agent
		rows[0].Expected = routerstore.SnapshotThread(baseline)
		ok, err := backend.UpsertThreadCAS(rows[0])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("fixture heartbeat did not apply")
		}
		return nil
	}
	if err := saveOrphanThread(&quarantine, baseline); !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("want lost snapshot fence after accepted authority check; got %v", err)
	}
	got, err := backend.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var actual Thread
	if err := json.Unmarshal(got.Payload, &actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status != ThreadStatusActive || actual.CurrentItem != "owner-heartbeat" {
		t.Fatalf("heartbeat lost: %+v", actual)
	}
	// The fresh, still-stale row can subsequently be quarantined and restored;
	// the safety fence must not disable the authorized lifecycle transition.
	actual.Status = ThreadStatusQuarantined
	actual.Quarantine = &ThreadQuarantine{At: time.Now().UTC(), By: "ra", Reason: "stale", PriorStatus: ThreadStatusActive}
	if err := saveOrphanThread(&actual, got); err != nil {
		t.Fatalf("fresh orphan quarantine: %v", err)
	}
	got, err = backend.GetThreadRecord(seed.ThreadID)
	if err != nil || got.Status != string(ThreadStatusQuarantined) {
		t.Fatalf("quarantine not stored: %+v %v", got, err)
	}
	actual.Status = ThreadStatusActive
	actual.Quarantine = nil
	if err := saveOrphanThread(&actual, got); err != nil {
		t.Fatalf("fresh orphan release: %v", err)
	}
	got, err = backend.GetThreadRecord(seed.ThreadID)
	if err != nil || got.Status != string(ThreadStatusActive) {
		t.Fatalf("release not stored: %+v %v", got, err)
	}
}
