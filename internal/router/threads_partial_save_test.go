package router

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// firstLosesStore reports the first UpsertThreadCAS as a lost fence and counts every attempt.
type firstLosesStore struct {
	routerstore.Store
	calls int
}

func (s *firstLosesStore) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	s.calls++
	if s.calls == 1 {
		return false, nil
	}
	return s.Store.UpsertThreadCAS(r)
}

// A row that loses its fence must not stop the remaining rows from being written.
func TestSaveThreadRegistryStoreAttemptsEveryRowAfterLostFence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inner.Close() })
	store := &firstLosesStore{Store: inner}

	now := time.Now().UTC()
	reg := &ThreadRegistry{Threads: map[string]*Thread{}, baseline: map[string]routerstore.ThreadRecord{}}
	for _, id := range []string{"thr-partial-a", "thr-partial-b", "thr-partial-c"} {
		reg.Threads[id] = &Thread{ThreadID: id, AgentID: "claude-home", Surface: "claude", Status: ThreadStatusActive,
			StartedAt: now, LastSeenAt: now, MachineID: MachineID()}
	}
	err = saveThreadRegistryStore(reg, store)
	if !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("want ErrLostLifecycleFence, got %v", err)
	}
	if store.calls != 3 {
		t.Fatalf("every dirty row must be attempted: %d of 3 attempted", store.calls)
	}
}

type laterDeleteFailureStore struct {
	routerstore.Store
	mode string
}

func (s *laterDeleteFailureStore) DeleteThreadCAS(id, status, seen, host string) (bool, error) {
	if s.mode == "error" {
		return false, errors.New("synthetic later deletion failure")
	}
	if s.mode == "lost" {
		return false, nil
	}
	return s.Store.DeleteThreadCAS(id, status, seen, host)
}

func TestReleaseAppliedBeforeLaterSaveFailureIsNotRetried(t *testing.T) {
	for _, mode := range []string{"error", "lost"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "partial-release.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer inner.Close()
			host, err := routerstore.ThreadOwnerHost()
			if err != nil {
				t.Fatal(err)
			}
			th := quarThread("release-target", "quarantined", time.Hour)
			th.Host = host
			th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
			records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := inner.UpsertThreadCAS(records[0]); err != nil || !ok {
				t.Fatal(ok, err)
			}
			extra := routerstore.ThreadRecord{ThreadID: "later-delete", Agent: th.AgentID, Host: host, Status: "closed", LastSeenAt: records[0].LastSeenAt, Payload: []byte(`{"status":"closed"}`)}
			if ok, err := inner.UpsertThreadCAS(extra); err != nil || !ok {
				t.Fatal(ok, err)
			}
			reg := &ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}, baseline: map[string]routerstore.ThreadRecord{th.ThreadID: records[0], extra.ThreadID: extra}, requiredWrite: th.ThreadID}
			releaseQuarantineState(th)
			store := &laterDeleteFailureStore{Store: inner, mode: mode}
			attempts := 0
			err = retryOnLostFenceErr(func() error { attempts++; return saveThreadRegistryStore(reg, store) })
			if attempts != 1 || !errors.Is(err, ErrReleaseOutcomeUnknown) || errors.Is(err, ErrLostLifecycleFence) {
				t.Fatalf("attempts=%d err=%v", attempts, err)
			}
			got, err := inner.GetThreadRecord(th.ThreadID)
			if err != nil || got.Status != string(ThreadStatusActive) {
				t.Fatalf("released target: %+v %v", got, err)
			}
		})
	}
}
