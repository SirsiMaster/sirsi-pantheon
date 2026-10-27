package routerstore

import (
	"context"
	"testing"
)

// writeTrapStore implements Store by embedding it as a nil interface value.
// Every Store method this fixture does not explicitly override therefore
// panics on a nil interface call if invoked — so any mutating method reached
// through BoardReader fails the test immediately, which is the whole point:
// BoardReader must never give the board a path to a write.
type writeTrapStore struct {
	Store
	items   []Item
	tasks   []Task
	agents  []Agent
	threads []ThreadRecord
	counts  DispatchCounters
	breaks  []Breaker
}

func (w *writeTrapStore) ListAll(context.Context) ([]Item, error)    { return w.items, nil }
func (w *writeTrapStore) ListActive(context.Context) ([]Item, error) { return w.items, nil }
func (w *writeTrapStore) ListTasks(string) ([]Task, error)           { return w.tasks, nil }
func (w *writeTrapStore) ListAgents() ([]Agent, error)               { return w.agents, nil }
func (w *writeTrapStore) ListThreads() ([]ThreadRecord, error)       { return w.threads, nil }
func (w *writeTrapStore) Counters() (DispatchCounters, error)        { return w.counts, nil }
func (w *writeTrapStore) Breakers() ([]Breaker, error)               { return w.breaks, nil }

var _ Store = (*writeTrapStore)(nil)

// TestBoardReaderNeverReachesAMutatingMethod drives every BoardReader method
// against a Store whose only live methods are reads. If BoardReader forwarded
// to (or NewBoardReader/any future edit introduced a call into) a mutating
// Store method, this fixture would panic on the trap's nil embedded Store.
func TestBoardReaderNeverReachesAMutatingMethod(t *testing.T) {
	trap := &writeTrapStore{
		items:   []Item{{ID: "item-1"}},
		tasks:   []Task{{TaskID: "task-1"}},
		agents:  []Agent{{ID: "agent-1"}},
		threads: []ThreadRecord{{ThreadID: "thread-1"}},
		counts:  DispatchCounters{},
		breaks:  []Breaker{{Domain: "domain-1"}},
	}
	br := NewBoardReader(trap)
	ctx := context.Background()

	if got, err := br.ListAll(ctx); err != nil || len(got) != 1 {
		t.Fatalf("ListAll = %v, %v", got, err)
	}
	if got, err := br.ListActive(ctx); err != nil || len(got) != 1 {
		t.Fatalf("ListActive = %v, %v", got, err)
	}
	if got, err := br.ListTasks("agent-1"); err != nil || len(got) != 1 {
		t.Fatalf("ListTasks = %v, %v", got, err)
	}
	if got, err := br.ListAgents(); err != nil || len(got) != 1 {
		t.Fatalf("ListAgents = %v, %v", got, err)
	}
	if got, err := br.ListThreads(); err != nil || len(got) != 1 {
		t.Fatalf("ListThreads = %v, %v", got, err)
	}
	if _, err := br.Counters(); err != nil {
		t.Fatalf("Counters = %v", err)
	}
	if got, err := br.Breakers(); err != nil || len(got) != 1 {
		t.Fatalf("Breakers = %v, %v", got, err)
	}
}

// TestWriteTrapStorePanicsOnMutation proves the fixture itself is live: a
// mutating Store method reached directly on the trap panics, so the positive
// result above is because BoardReader never calls one, not because the trap
// is inert.
func TestWriteTrapStorePanicsOnMutation(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected a nil-interface panic calling a mutating method on writeTrapStore")
		}
	}()
	trap := &writeTrapStore{}
	_ = trap.AckItem("some-id")
}
