package router

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// switchAgentBeforeCAS interposes after the heartbeat read and before its
// write. Both stores below are disposable fixture stores.
type switchAgentBeforeCAS struct {
	routerstore.Store
	beforeWrite func() error
	write       func(routerstore.ThreadRecord) (bool, error)
}

func (s *switchAgentBeforeCAS) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	if err := s.beforeWrite(); err != nil {
		return false, err
	}
	return s.write(r)
}

// This retained negative control requires an atomic exact-lane update fence.
func TestInjectedHeartbeatConcurrentCanonicalAgentChange(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		scope []string
	}{
		{"unscoped", nil},
		{"single-lane-scoped", []string{"lane"}},
		{"multi-lane-scoped", []string{"lane", "other-lane"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "router.db")
			store, err := routerstore.OpenPath(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			thread := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &thread}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertThreads(records); err != nil {
				t.Fatal(err)
			}
			before, err := store.GetThreadRecord("thread")
			if err != nil {
				t.Fatal(err)
			}
			wrapped := &switchAgentBeforeCAS{Store: store}
			wrapped.beforeWrite = func() error {
				result, err := db.Exec("UPDATE threads SET agent=? WHERE thread_id=?", "other-lane", "thread")
				if err != nil {
					return err
				}
				n, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if n != 1 {
					t.Fatalf("changed %d rows", n)
				}
				changed, err := store.GetThreadRecord("thread")
				if err != nil {
					return err
				}
				want := before
				want.Agent = "other-lane"
				if !reflect.DeepEqual(changed, want) {
					t.Fatal("interposition changed more than canonical agent")
				}
				return nil
			}
			wrapped.write = store.UpsertThreadCAS
			if tc.scope != nil {
				wrapped.write = func(r routerstore.ThreadRecord) (bool, error) {
					return store.UpsertThreadCASScoped(r, tc.scope)
				}
			}
			binding := wakeLaneBinding{thread: thread, store: wrapped}
			_, heartbeatErr := binding.heartbeat(HeartbeatUpdate{})
			after, err := store.GetThreadRecord("thread")
			if err != nil {
				t.Fatal(err)
			}
			if heartbeatErr == nil || after.Agent != "other-lane" {
				t.Fatalf("concurrent owner change overwritten: heartbeat error=%v agent=%q", heartbeatErr, after.Agent)
			}
		})
	}
}

func TestInjectedWakeRequiresMatchingIdentity(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, recordAgent, payloadAgent, payloadID string
		want                                       bool
	}{
		{"matching", "lane", "lane", "thread", true}, {"record-agent", "other", "lane", "thread", false},
		{"payload-agent", "lane", "other", "thread", false}, {"payload-id", "lane", "lane", "other", false}, {"legacy-missing-id", "lane", "lane", "", true},
		{"legacy-omitted-id", "lane", "lane", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			th := Thread{AgentID: tc.payloadAgent, ThreadID: tc.payloadID, Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &th}})
			if err != nil {
				t.Fatal(err)
			}
			records[0].Agent = tc.recordAgent
			if tc.name == "legacy-omitted-id" {
				var payload map[string]json.RawMessage
				if err := json.Unmarshal(records[0].Payload, &payload); err != nil {
					t.Fatal(err)
				}
				delete(payload, "thread_id")
				records[0].Payload, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := store.UpsertThreads(records); err != nil {
				t.Fatal(err)
			}
			before, err := store.GetThreadRecord("thread")
			if err != nil {
				t.Fatal(err)
			}
			b := wakeLaneBinding{thread: Thread{AgentID: "lane", ThreadID: "thread", PID: 12345, StartTime: "fixture-generation"}, store: store}
			_, err = b.heartbeat(HeartbeatUpdate{})
			after, readErr := store.GetThreadRecord("thread")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.want {
				if err != nil || after.LastSeenAt == before.LastSeenAt {
					t.Fatalf("matching heartbeat: %v", err)
				}
			} else if err == nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("invalid identity accepted or changed: %v", err)
			}
		})
	}
}

func TestInjectedWakeCannotRecreateDeletedThread(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "router.db")
	store, err := routerstore.OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	th := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &th}})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpsertThreads(records); err != nil {
		t.Fatal(err)
	}
	wrapped := &switchAgentBeforeCAS{Store: store, beforeWrite: func() error { _, err := db.Exec("DELETE FROM threads WHERE thread_id=?", "thread"); return err }, write: store.UpsertThreadCAS}
	b := wakeLaneBinding{thread: th, store: wrapped}
	if _, err := b.heartbeat(HeartbeatUpdate{}); err == nil {
		t.Fatal("heartbeat recreated removed thread")
	}
	if _, err := store.GetThreadRecord("thread"); err != routerstore.ErrThreadUnknown {
		t.Fatalf("thread recreated: %v", err)
	}
}

func TestInjectedWakeOtherMutationsUseOwnerFence(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		apply func(wakeLaneBinding) error
	}{
		{"close", func(b wakeLaneBinding) error { _, err := b.closeThread(); return err }},
		{"answer-role", func(b wakeLaneBinding) error { return b.setAnswerRole(true) }},
		{"consumer", func(b wakeLaneBinding) error { return b.setConsumerCapable(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "router.db")
			store, err := routerstore.OpenPath(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			th := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &th}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertThreads(recs); err != nil {
				t.Fatal(err)
			}
			wrapped := &switchAgentBeforeCAS{Store: store, beforeWrite: func() error {
				_, err := db.Exec("UPDATE threads SET agent=? WHERE thread_id=?", "other", "thread")
				return err
			}, write: store.UpsertThreadCAS}
			b := wakeLaneBinding{thread: th, store: wrapped}
			if err := tc.apply(b); err == nil {
				t.Fatal("concurrent owner change accepted")
			}
			after, err := store.GetThreadRecord("thread")
			if err != nil || after.Agent != "other" || after.Status != "active" || after.LastSeenAt != recs[0].LastSeenAt {
				t.Fatalf("changed row overwritten: %+v %v", after, err)
			}
		})
	}
}

func TestInjectedHeartbeatPreservesConcurrentSameAgentPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	store, err := routerstore.OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testInjectedHeartbeatPreservesConcurrentSameAgentPayload(t, store)
}

// The configured PostgreSQL database must be disposable: like the established
// routerstore fixture, this resets its router schema before the test.
func TestInjectedHeartbeatPostgresPreservesConcurrentSameAgentPayload(t *testing.T) {
	dsn := os.Getenv("SIRSI_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("requires disposable SIRSI_TEST_PG_DSN")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{routerstore.PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, routerstore.PostgresSchemaSQL} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	store, err := routerstore.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testInjectedHeartbeatPreservesConcurrentSameAgentPayload(t, store)
}

func testInjectedHeartbeatPreservesConcurrentSameAgentPayload(t *testing.T, store routerstore.Store) {
	t.Helper()
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	thread := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &thread}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertThreads(records); err != nil {
		t.Fatal(err)
	}
	calls := 0
	wrapped := &switchAgentBeforeCAS{Store: store, write: store.UpsertThreadCAS}
	wrapped.beforeWrite = func() error {
		calls++
		if calls != 1 {
			return nil
		}
		concurrent := thread
		concurrent.AnswerRole = true
		concurrent.LastSeenAt = time.Now().Add(-time.Second).UTC()
		next, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &concurrent}})
		if err != nil {
			return err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(next[0].Payload, &payload); err != nil {
			return err
		}
		payload["future_field"] = json.RawMessage(`{"retain":true}`)
		next[0].Payload, err = json.Marshal(payload)
		if err != nil {
			return err
		}
		ok, err := store.UpsertThreadCAS(next[0])
		if err == nil && !ok {
			return fmt.Errorf("concurrent write lost fence")
		}
		return err
	}
	binding := wakeLaneBinding{thread: thread, store: wrapped}
	_, err = binding.heartbeat(HeartbeatUpdate{})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	after, err := loadThreadRegistryOneStore(store, "thread")
	if err != nil {
		t.Fatal(err)
	}
	if !after.Threads["thread"].AnswerRole {
		t.Fatalf("same-agent concurrent answer role lost (write calls=%d)", calls)
	}
	record, err := store.GetThreadRecord("thread")
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(record.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if string(payload["future_field"]) != `{"retain":true}` {
		t.Fatalf("concurrent unknown field lost: %s", payload["future_field"])
	}
	if calls < 2 {
		t.Fatalf("heartbeat did not retry stale baseline (write calls=%d)", calls)
	}
}

func TestInjectedWakeOtherMutationsRetryFreshPayload(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		apply func(wakeLaneBinding) error
		check func(*Thread) bool
	}{
		{"close", func(b wakeLaneBinding) error { _, err := b.closeThread(); return err }, func(th *Thread) bool { return th.Status == ThreadStatusClosed && th.AnswerRole }},
		{"consumer", func(b wakeLaneBinding) error { return b.setConsumerCapable(true) }, func(th *Thread) bool { return th.ConsumerCapable && th.AnswerRole }},
		{"answer-role", func(b wakeLaneBinding) error { return b.setAnswerRole(true) }, func(th *Thread) bool { return th.ConsumerCapable && th.AnswerRole }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			th := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &th}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertThreads(recs); err != nil {
				t.Fatal(err)
			}
			count := 0
			wrapped := &switchAgentBeforeCAS{Store: store, write: store.UpsertThreadCAS}
			wrapped.beforeWrite = func() error {
				count++
				if count != 1 {
					return nil
				}
				newer := th
				newer.LastSeenAt = time.Now().Add(-time.Second).UTC()
				if tc.name == "answer-role" {
					newer.ConsumerCapable = true
				} else {
					newer.AnswerRole = true
				}
				records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &newer}})
				if err != nil {
					return err
				}
				ok, err := store.UpsertThreadCAS(records[0])
				if err == nil && !ok {
					return fmt.Errorf("concurrent update lost fence")
				}
				return err
			}
			if err := tc.apply(wakeLaneBinding{thread: th, store: wrapped}); err != nil {
				t.Fatal(err)
			}
			reg, err := loadThreadRegistryOneStore(store, "thread")
			if err != nil {
				t.Fatal(err)
			}
			if count < 2 || !tc.check(reg.Threads["thread"]) {
				t.Fatalf("mutation lost concurrent field: writes=%d thread=%+v", count, reg.Threads["thread"])
			}
		})
	}
}

func TestInjectedWakeRejectsRepurposedRuntime(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		apply func(wakeLaneBinding) error
	}{
		{"quota-heartbeat", func(b wakeLaneBinding) error {
			_, err := b.heartbeat(HeartbeatUpdate{Status: ThreadStatusBlocked, Lane: &LaneState{}})
			return err
		}},
		{"answer-role", func(b wakeLaneBinding) error { return b.setAnswerRole(true) }},
		{"consumer", func(b wakeLaneBinding) error { return b.setConsumerCapable(true) }},
		{"close", func(b wakeLaneBinding) error { _, err := b.closeThread(); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			original := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "original-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			replacement := original
			replacement.PID = 54321
			replacement.StartTime = "different-generation"
			records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &replacement}})
			if err != nil {
				t.Fatal(err)
			}
			if err = store.UpsertThreads(records); err != nil {
				t.Fatal(err)
			}
			before, err := store.GetThreadRecord("thread")
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.apply(wakeLaneBinding{thread: original, store: store}); err == nil {
				t.Fatal("repurposed runtime accepted")
			}
			after, err := store.GetThreadRecord("thread")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("replacement row changed: %v", err)
			}
		})
	}
}

func TestInjectedWakeRuntimeIdentityPolicy(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Thread, *Thread)
		want   bool
	}{
		{"matching", func(*Thread, *Thread) {}, true},
		{"pid-only-mismatch", func(_ *Thread, r *Thread) { r.PID++ }, false},
		{"generation-only-mismatch", func(_ *Thread, r *Thread) { r.StartTime = "other" }, false},
		{"binding-missing-pid", func(b *Thread, _ *Thread) { b.PID = 0 }, false},
		{"binding-missing-start", func(b *Thread, _ *Thread) { b.StartTime = "" }, false},
		{"row-missing-pid", func(_ *Thread, r *Thread) { r.PID = 0 }, false},
		{"row-missing-start", func(_ *Thread, r *Thread) { r.StartTime = "" }, false},
		{"machine-mismatch", func(b *Thread, r *Thread) { b.MachineID = "machine-a"; r.MachineID = "machine-b" }, false},
		{"row-missing-machine", func(b *Thread, r *Thread) { b.MachineID = "machine-a"; r.MachineID = "" }, false},
		{"legacy-machine-unknown", func(b *Thread, r *Thread) { b.MachineID = ""; r.MachineID = "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			bound := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
			row := bound
			tc.change(&bound, &row)
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &row}})
			if err != nil {
				t.Fatal(err)
			}
			if err = store.UpsertThreads(recs); err != nil {
				t.Fatal(err)
			}
			before, err := store.GetThreadRecord("thread")
			if err != nil {
				t.Fatal(err)
			}
			_, err = (wakeLaneBinding{thread: bound, store: store}).heartbeat(HeartbeatUpdate{})
			after, readErr := store.GetThreadRecord("thread")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.want {
				if err != nil || before.LastSeenAt == after.LastSeenAt {
					t.Fatalf("valid identity did not heartbeat: %v", err)
				}
			} else if err == nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("ambiguous identity accepted or changed: %v", err)
			}
		})
	}
}

func TestInjectedWakeRejectsRuntimeChangedAfterRead(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	original := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "old", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC()}
	records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &original}})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpsertThreads(records); err != nil {
		t.Fatal(err)
	}
	replacement := original
	replacement.PID = 54321
	replacement.StartTime = "new"
	replacement.LastSeenAt = time.Now().Add(-time.Second).UTC()
	replacementRecords, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &replacement}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	wrapped := &switchAgentBeforeCAS{Store: store, write: store.UpsertThreadCAS, beforeWrite: func() error {
		count++
		if count > 1 {
			return nil
		}
		ok, err := store.UpsertThreadCAS(replacementRecords[0])
		if err == nil && !ok {
			return fmt.Errorf("replacement lost fence")
		}
		return err
	}}
	_, err = (wakeLaneBinding{thread: original, store: wrapped}).heartbeat(HeartbeatUpdate{Status: ThreadStatusBlocked, Lane: &LaneState{}})
	if err == nil {
		t.Fatal("accepted repurposed runtime after retry")
	}
	after, err := store.GetThreadRecord("thread")
	if err != nil || !reflect.DeepEqual(after, replacementRecords[0]) {
		t.Fatalf("replacement changed: %v", err)
	}
}

func TestInjectedWakeRefusesReplacingUnknownNestedField(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	th := Thread{AgentID: "lane", ThreadID: "thread", Host: host, PID: 12345, StartTime: "fixture-generation", Status: ThreadStatusActive, LastSeenAt: time.Now().Add(-time.Minute).UTC(), Lane: &LaneState{}}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{"thread": &th}})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err = json.Unmarshal(recs[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	var lane map[string]json.RawMessage
	if err = json.Unmarshal(payload["lane"], &lane); err != nil {
		t.Fatal(err)
	}
	lane["future_nested"] = json.RawMessage(`{"retain":true}`)
	payload["lane"], err = json.Marshal(lane)
	if err != nil {
		t.Fatal(err)
	}
	recs[0].Payload, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpsertThreads(recs); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetThreadRecord("thread")
	if err != nil {
		t.Fatal(err)
	}
	_, err = (wakeLaneBinding{thread: th, store: store}).heartbeat(HeartbeatUpdate{Lane: &LaneState{}})
	if err == nil {
		t.Fatal("replaced a lane containing unknown nested data")
	}
	after, err := store.GetThreadRecord("thread")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("row changed despite refusal: %v", err)
	}
}
