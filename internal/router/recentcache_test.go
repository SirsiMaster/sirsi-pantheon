package router

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// fakeItemService answers like routerstore listSince: every live item, plus items closed at or after since.
type fakeItemService struct {
	items    map[string]work.Item
	calls    int
	returned int // rows sent over the "wire" in total
	sinces   []string
	lastRows int
}

func (s *fakeItemService) put(id, status, closed string) {
	s.items[id] = work.Item{ID: id, To: "ra", Status: status, Closed: closed, Opened: "2026-12-01T00:00:00Z"}
}

func (s *fakeItemService) fetch(since time.Time) ([]work.Item, error) {
	s.calls++
	at := since.UTC().Format(time.RFC3339)
	s.sinces = append(s.sinces, at)
	var out []work.Item
	for _, it := range s.items {
		if recentLive(it) || (it.Closed != "" && it.Closed >= at) {
			out = append(out, it)
		}
	}
	s.lastRows = len(out)
	s.returned += len(out)
	return out, nil
}

// want is what a full read returns: all live items plus items closed inside the window.
func (s *fakeItemService) want(now time.Time, window time.Duration) []string {
	var out []string
	for _, it := range s.items {
		if recentLive(it) {
			out = append(out, it.ID+":"+it.Status)
			continue
		}
		if c, err := time.Parse(time.RFC3339, it.Closed); err == nil && !c.Before(now.Add(-window)) {
			out = append(out, it.ID+":"+it.Status+"@"+it.Closed)
		}
	}
	sort.Strings(out)
	return out
}

func gotKeys(items []work.Item) []string {
	var out []string
	for _, it := range items {
		if recentLive(it) {
			out = append(out, it.ID+":"+it.Status)
		} else {
			out = append(out, it.ID+":"+it.Status+"@"+it.Closed)
		}
	}
	sort.Strings(out)
	return out
}

const testWindow = 8 * 24 * time.Hour

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func newFixture() (*fakeItemService, time.Time) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s := &fakeItemService{items: map[string]work.Item{}}
	for i := 0; i < 3; i++ {
		s.put(fmt.Sprintf("o%d", i), "open", "")
	}
	// A week of closed history, newest one hour ago.
	for i := 0; i < 50; i++ {
		s.put(fmt.Sprintf("c%02d", i), "closed", ts(now.Add(-time.Hour-time.Duration(i)*3*time.Hour)))
	}
	return s, now
}

func step(t *testing.T, c *recentItems, s *fakeItemService, now time.Time) []work.Item {
	t.Helper()
	got, err := c.read(testWindow, now, s.fetch)
	if err != nil {
		t.Fatal(err)
	}
	g, w := gotKeys(got), s.want(now, testWindow)
	if fmt.Sprint(g) != fmt.Sprint(w) {
		t.Fatalf("incremental read differs from a full read at %s:\n got  %v\n want %v", ts(now), g, w)
	}
	return got
}

// Idle fabric: after the first full read each tick returns only the open items plus the closed rows
// inside the overlap; a full read returns the whole window every tick.
func TestRecentItemsIdleTicksReadOnlyTheTail(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)
	if s.lastRows != 3+50 {
		t.Fatalf("first read returned %d rows, want 53 (a full read)", s.lastRows)
	}
	before := s.returned
	for m := 1; m <= 20; m++ {
		step(t, c, s, now.Add(time.Duration(m)*time.Minute))
	}
	perTick := float64(s.returned-before) / 20
	if perTick > 5 {
		t.Fatalf("idle tick returned %.1f rows on average, want <=5 (3 open + the 1 closed row in the overlap)", perTick)
	}
	if s.calls != 21 {
		t.Fatalf("calls = %d, want 21: one read per tick", s.calls)
	}
}

func TestRecentItemsNewClosedAndChangedItems(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)

	// New open item, and an open item that closes.
	s.put("o9", "open", "")
	s.put("o0", "closed", ts(now.Add(time.Minute)))
	step(t, c, s, now.Add(2*time.Minute))
	if s.lastRows > 6 {
		t.Fatalf("tick with new items returned %d rows, want a handful", s.lastRows)
	}

	// Closed at EXACTLY the cursor timestamp (service compares >=).
	at := c.cursor
	s.put("o1", "closed", ts(at))
	step(t, c, s, now.Add(3*time.Minute))

	// Written late with a stamp older than the newest close but inside the overlap.
	// A row first seen already closed (so the vanished-open check cannot rescue it), newest close minus 5 min.
	s.put("late5", "closed", ts(c.cursor.Add(recentOverlap-5*time.Minute)))
	step(t, c, s, now.Add(4*time.Minute))
}

// An item the cache held open that closed with a stamp older than the overlap is caught by the
// vanished-open check, which re-reads everything.
func TestRecentItemsVanishedOpenItemForcesFullRead(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)
	s.put("o1", "closed", ts(now.Add(-2*time.Hour))) // older than newest-overlap
	callsBefore := s.calls
	step(t, c, s, now.Add(time.Minute))
	if s.calls != callsBefore+2 {
		t.Fatalf("calls = %d, want incremental + full re-read (%d)", s.calls, callsBefore+2)
	}
}

// A row written directly closed with a stamp older than the overlap, never seen open, is the one case an
// incremental read cannot see; the periodic full read picks it up. Pins the bound.
func TestRecentItemsLateOldStampWaitsForFullReconcile(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)
	s.put("late", "closed", ts(now.Add(-3*time.Hour)))
	got, err := c.read(testWindow, now.Add(time.Minute), s.fetch)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range got {
		if it.ID == "late" {
			t.Fatal("incremental read unexpectedly saw a stamp older than the overlap")
		}
	}
	step(t, c, s, now.Add(recentFullEvery+time.Minute))
}

func TestRecentItemsRestartStartsWithAFullRead(t *testing.T) {
	s, now := newFixture()
	step(t, &recentItems{}, s, now)
	s.put("n1", "open", "")
	c2 := &recentItems{} // a new process
	step(t, c2, s, now.Add(time.Minute))
	if s.lastRows != len(s.items) {
		t.Fatalf("restart read %d rows, want the full %d", s.lastRows, len(s.items))
	}
}

// The service stamps closes with its own clock. A stamp ahead of this host must neither hide later closes
// nor pin the cursor in the future; one behind it is covered by the overlap.
func TestRecentItemsClockSkew(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)
	s.put("o0", "closed", ts(now.Add(3*time.Hour))) // service clock far ahead
	step(t, c, s, now.Add(time.Minute))
	if c.cursor.After(now.Add(time.Minute)) {
		t.Fatalf("cursor %s is ahead of the host clock", ts(c.cursor))
	}
	s.put("o1", "closed", ts(now.Add(2*time.Minute)))
	step(t, c, s, now.Add(3*time.Minute))
	s.put("skew5", "closed", ts(now.Add(4*time.Minute).Add(-5*time.Minute))) // service clock 5 min behind the host
	step(t, c, s, now.Add(5*time.Minute))
}

func TestRecentItemsFetchErrorKeepsCursor(t *testing.T) {
	s, now := newFixture()
	c := &recentItems{}
	step(t, c, s, now)
	cur := c.cursor
	if _, err := c.read(testWindow, now.Add(time.Minute), func(time.Time) ([]work.Item, error) { return nil, fmt.Errorf("relay down") }); err == nil {
		t.Fatal("want the error")
	}
	if !c.cursor.Equal(cur) {
		t.Fatal("a failed read moved the cursor")
	}
	s.put("o0", "closed", ts(now.Add(90*time.Second)))
	step(t, c, s, now.Add(2*time.Minute))
}
