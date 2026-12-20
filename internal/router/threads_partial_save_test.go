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
