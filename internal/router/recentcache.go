package router

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// The resident supervisor rebuilds the work board every 60 s from RecentItems: every open item plus
// every item closed in the last 8 days (ListSinceHeaders, ~2.5 MB per call over the relay). Only a
// handful of rows change between ticks, so the supervisor keeps the last read and asks the service only
// for items closed since a cursor; open items always come back whole (they are what the service returns
// regardless of `since`).
//
// The cursor never loses an item:
//   - It is derived from the newest `closed` value the service itself returned, never from this host's
//     clock, so host/service clock skew cannot move it past an unseen close. A value from the future is
//     capped at now, so one bad row cannot park the cursor ahead of real closes.
//   - It trails that value by recentOverlap, and the service compares `closed >= since`, so an item closed
//     at exactly the cursor, or written late with a timestamp up to recentOverlap old, is read again.
//   - An item the cache holds as open that is neither returned as open nor as closed-since has left the
//     live set with a stamp older than the overlap (or vanished): the tick then does a full read.
//   - Every recentFullEvery the tick does a full read anyway, which also catches an item that was opened
//     and closed between two ticks with a stamp older than the overlap.
//   - A restart starts empty, so its first read is full.
const (
	recentOverlap   = 10 * time.Minute
	recentFullEvery = 30 * time.Minute
)

type recentItems struct {
	mu     sync.Mutex
	items  map[string]work.Item
	cursor time.Time // read items closed at or after this
	fullAt time.Time
}

var (
	recentCachesMu sync.Mutex
	recentCaches   = map[string]*recentItems{}
)

// supervisorRecentItems is RecentItems for the resident supervisor: same rows, incremental reads.
// Legacy (pre-cutover) mode reads files and is not cached.
func supervisorRecentItems(routerRoot string, window time.Duration) ([]work.Item, error) {
	if !routercfg.StoreWake() {
		return RecentItems(routerRoot, window)
	}
	recentCachesMu.Lock()
	c := recentCaches[routerRoot]
	if c == nil {
		c = &recentItems{}
		recentCaches[routerRoot] = c
	}
	recentCachesMu.Unlock()
	return c.read(window, time.Now(), func(since time.Time) ([]work.Item, error) {
		f, err := dispatch.OpenRoot(routerRoot)
		if err != nil {
			return nil, fmt.Errorf("router: store unavailable and the cutover makes it the sole authority (refusing to read frozen legacy files): %w", err)
		}
		defer func() { _ = f.Close() }()
		return f.ListRecent(since)
	})
}

// live mirrors the service's "active" predicate (listSince): anything not terminal.
func recentLive(it work.Item) bool {
	switch it.Status {
	case "closed", "completed", "dead_letter":
		return false
	}
	return true
}

// read returns every open item plus every item closed within window of now. fetch is the service's
// ListSinceHeaders: all live items plus items closed at or after since.
func (c *recentItems) read(window time.Duration, now time.Time, fetch func(since time.Time) ([]work.Item, error)) ([]work.Item, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	floor := now.Add(-window)
	full := func() error {
		rows, err := fetch(floor)
		if err != nil {
			return err
		}
		c.items = make(map[string]work.Item, len(rows))
		c.fullAt = now
		c.absorb(rows, now, floor)
		return nil
	}
	if c.items == nil || now.Sub(c.fullAt) >= recentFullEvery || now.Before(c.fullAt) {
		if err := full(); err != nil {
			c.items = nil // never serve a half-updated cache
			return nil, err
		}
		return c.snapshot(), nil
	}
	rows, err := fetch(c.cursor)
	if err != nil {
		return nil, err // cache untouched: the next tick retries from the same cursor
	}
	returned := make(map[string]bool, len(rows))
	for _, r := range rows {
		returned[r.ID] = true
	}
	for id, it := range c.items {
		if recentLive(it) && !returned[id] {
			// Held as open, no longer live, and not closed since the cursor: re-read everything.
			if err := full(); err != nil {
				c.items = nil
				return nil, err
			}
			return c.snapshot(), nil
		}
	}
	for id, it := range c.items {
		if recentLive(it) {
			delete(c.items, id) // the open set is replaced wholesale by what the service returned
		}
	}
	c.absorb(rows, now, floor)
	return c.snapshot(), nil
}

// absorb merges rows, drops closed rows older than floor, and advances the cursor.
func (c *recentItems) absorb(rows []work.Item, now, floor time.Time) {
	for _, r := range rows {
		c.items[r.ID] = r
	}
	newest := time.Time{}
	for id, it := range c.items {
		if recentLive(it) {
			continue
		}
		closed, err := time.Parse(time.RFC3339, it.Closed)
		if err != nil || closed.Before(floor) { // the board reads neither
			delete(c.items, id)
			continue
		}
		if closed.After(now) {
			closed = now
		}
		if closed.After(newest) {
			newest = closed
		}
	}
	cur := floor
	if !newest.IsZero() && newest.Add(-recentOverlap).After(cur) {
		cur = newest.Add(-recentOverlap)
	}
	c.cursor = cur
}

func (c *recentItems) snapshot() []work.Item {
	out := make([]work.Item, 0, len(c.items))
	for _, it := range c.items {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
