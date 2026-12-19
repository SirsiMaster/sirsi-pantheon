package routerstore

import (
	"sort"
	"testing"
	"time"
)

func sinceIDs(rows []ThreadRecord) []string {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ThreadID)
	}
	sort.Strings(ids)
	return ids
}

func wantIDs(t *testing.T, what string, got []ThreadRecord, want ...string) {
	t.Helper()
	sort.Strings(want)
	g := sinceIDs(got)
	if len(g) != len(want) {
		t.Fatalf("%s = %v, want %v", what, g, want)
	}
	for i := range g {
		if g[i] != want[i] {
			t.Fatalf("%s = %v, want %v", what, g, want)
		}
	}
}

// seedSince writes live rows of every age and terminal rows on both sides of the cutoff.
func seedSince(t *testing.T, b Store, agent string, now time.Time) {
	t.Helper()
	at := func(d time.Duration) string { return now.Add(d).UTC().Format(AudienceTS) }
	rows := []ThreadRecord{
		{ThreadID: "live-old", Agent: agent, Status: "active", LastSeenAt: at(-240 * time.Hour)},
		{ThreadID: "quarantined-old", Agent: agent, Status: "quarantined", LastSeenAt: at(-240 * time.Hour)},
		{ThreadID: "reaped-recent", Agent: agent, Status: "reaped", LastSeenAt: at(-time.Hour)},
		{ThreadID: "reaped-old", Agent: agent, Status: "reaped", LastSeenAt: at(-72 * time.Hour)},
		{ThreadID: "closed-recent", Agent: agent, Status: "closed", LastSeenAt: at(-2 * time.Hour)},
		{ThreadID: "closed-old", Agent: agent, Status: "closed", LastSeenAt: at(-96 * time.Hour)},
	}
	for i := range rows {
		rows[i].Payload = []byte(`{}`)
	}
	if err := b.UpsertThreads(rows); err != nil {
		t.Fatal(err)
	}
}

// ListThreadsSince is the live rows (any age) plus terminal rows last seen inside the window; it is a subset of
// ListThreads and omits pruned rows (the SQL filters them, as ListThreads does).
func TestListThreadsSinceWindow(t *testing.T) {
	s := newDst(t)
	now := time.Now()
	seedSince(t, s, "lane", now)
	got, err := s.ListThreadsSince(now.Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "ListThreadsSince(24h)", got, "live-old", "quarantined-old", "reaped-recent", "closed-recent")
	all, _ := s.ListThreads()
	if len(all) != 6 {
		t.Fatalf("ListThreads must keep the history : %d rows", len(all))
	}
	// A cutoff in another zone / precision selects the same rows (the compare is on the stored fixed width).
	got, err = s.ListThreadsSince(now.Add(-24 * time.Hour).In(time.FixedZone("x", 5*3600)).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "ListThreadsSince(24h, +05:00)", got, "live-old", "quarantined-old", "reaped-recent", "closed-recent")
	if _, err := s.ListThreadsSince("yesterday"); err == nil {
		t.Fatal("an unparseable cutoff must be an error, not an empty or full list")
	}
}

// Over the wire it answers the same, and a service that predates the method says so in the form the
// fallback keys on.
func TestListThreadsSinceOverTheWire(t *testing.T) {
	backend, rs := remoteHarness(t)
	now := time.Now()
	seedSince(t, backend, "lane", now)
	cutoff := now.Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano)
	got, err := rs.ListThreadsSince(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "remote ListThreadsSince", got, "live-old", "quarantined-old", "reaped-recent", "closed-recent")

	notServed["ListThreadsSince"] = true
	t.Cleanup(func() { delete(notServed, "ListThreadsSince") })
	_, err = rs.ListThreadsSince(cutoff)
	if err == nil || !containsNoSuchMethod(err) {
		t.Fatalf("old service: err = %v, want \"no such store method\"", err)
	}
}

func containsNoSuchMethod(err error) bool {
	return err != nil && len(err.Error()) >= 20 && (indexOf(err.Error(), "no such store method") >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// A scoped lane sees only its own agents' rows through the windowed read, exactly the rows its ListThreads
// shows (minus older terminal history), never another lane's row or payload; an observer is not granted the
// method (it keeps ListThreads).
func TestListThreadsSinceStaysInsideTheLaneScope(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	now := time.Now()
	seedSince(t, f.backend, "cloud-a", now)
	if err := f.backend.UpsertThreads([]ThreadRecord{
		{ThreadID: "ra-live", Agent: "ra", Status: "active", LastSeenAt: now.UTC().Format(AudienceTS), Payload: []byte(`{"ResumePrompt":"ra's secret"}`)},
		{ThreadID: "ra-reaped", Agent: "ra", Status: "reaped", LastSeenAt: now.UTC().Format(AudienceTS), Payload: []byte(`{"ResumePrompt":"ra's secret"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	rs := f.client("cloud-a")
	got, err := rs.ListThreadsSince(now.Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "scoped ListThreadsSince", got, "live-old", "quarantined-old", "reaped-recent", "closed-recent")
	full, err := rs.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	inFull := map[string]bool{}
	for _, r := range full {
		inFull[r.ThreadID] = true
	}
	for _, r := range got {
		if r.Agent != "cloud-a" || !inFull[r.ThreadID] {
			t.Fatalf("windowed read returned %s (agent %s) that ListThreads does not show this lane", r.ThreadID, r.Agent)
		}
	}
	if observerReads["ListThreadsSince"] {
		t.Fatal("observers must not gain ListThreadsSince")
	}
}
