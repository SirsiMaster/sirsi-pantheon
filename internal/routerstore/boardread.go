package routerstore

import "context"

// BoardReader is the closed, read-only seam a cloud board uses to render
// router state through the existing HTTP-client Store (RemoteStore) and its
// session auth, without importing internal/router (which already imports
// this package — a reverse import would cycle) and without touching serve.go.
//
// A lane's HostToken/MintScopedHostToken grants full lane capability (Send,
// Claim, Complete, UpdateTask); there is no server-side read-only token scope
// to rely on (SSA, 2026-10-27). BoardReader is the client-side substitute: a
// board built against this interface can reach only the methods listed here,
// however permissive the underlying token is. OpenReadOnly's SQLite mode=ro
// enforcement (readcompat.go) has no remote equivalent — this is that seam
// for a networked Store.
type BoardReader interface {
	ListAll(ctx context.Context) ([]Item, error)
	ListActive(ctx context.Context) ([]Item, error)
	ListTasks(agent string) ([]Task, error)
	ListAgents() ([]Agent, error)
	ListThreads() ([]ThreadRecord, error)
	Counters() (DispatchCounters, error)
	Breakers() ([]Breaker, error)
}

// boardReader adapts a Store to BoardReader. It does not embed Store, so it
// exposes exactly the methods above — nothing a caller holding only a
// BoardReader can do reaches a mutating Store method, regardless of what the
// wrapped Store (and its underlying token) actually permits.
type boardReader struct {
	store Store
}

// NewBoardReader closes a Store down to BoardReader. The caller still owns
// authentication (e.g. an already-authenticated RemoteStore); this adapter
// only narrows what the board code can call.
func NewBoardReader(store Store) BoardReader { return boardReader{store: store} }

func (b boardReader) ListAll(ctx context.Context) ([]Item, error)    { return b.store.ListAll(ctx) }
func (b boardReader) ListActive(ctx context.Context) ([]Item, error) { return b.store.ListActive(ctx) }
func (b boardReader) ListTasks(agent string) ([]Task, error)         { return b.store.ListTasks(agent) }
func (b boardReader) ListAgents() ([]Agent, error)                   { return b.store.ListAgents() }
func (b boardReader) ListThreads() ([]ThreadRecord, error)           { return b.store.ListThreads() }
func (b boardReader) Counters() (DispatchCounters, error)            { return b.store.Counters() }
func (b boardReader) Breakers() ([]Breaker, error)                   { return b.store.Breakers() }
