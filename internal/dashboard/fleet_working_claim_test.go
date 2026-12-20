package dashboard

import (
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// WORKING needs evidence that someone STARTED a row (in-progress or done), not
// merely that a row was touched: another agent filing or editing a pending or
// blocked row must not make a lane look busy.
func TestFleetTracker_WorkingNeedsStartedTaskEvidence(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute).Format(time.RFC3339)
	with := func(id, status string) routerstore.Task {
		x := task(id, status)
		x.Updated = fresh
		return x
	}
	cases := []struct {
		name      string
		tasks     []routerstore.Task
		wantWork  bool
		wantCount int
	}{
		{"fresh pending only", []routerstore.Task{with("a", "pending")}, false, 0},
		{"fresh blocked only", []routerstore.Task{with("a", "blocked")}, false, 0},
		{"fresh in-progress", []routerstore.Task{with("a", "in-progress")}, true, 1},
		{"fresh done with other open work", []routerstore.Task{with("a", "done"), task("b", "pending")}, true, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := NewFleetTracker(nil).Observe(snapOf("lane", c.tasks...), now)
			l := got.Lanes[0]
			if (l.State == LaneWorking) != c.wantWork {
				t.Fatalf("state=%s, want working=%v: %+v", l.State, c.wantWork, l)
			}
			if got.Summary.LanesWork != c.wantCount {
				t.Fatalf("LanesWork=%d, want %d", got.Summary.LanesWork, c.wantCount)
			}
			if c.name == "fresh pending only" && l.State != LaneIdleWithWork {
				t.Fatalf("state=%s, want %s", l.State, LaneIdleWithWork)
			}
			if l.TouchedAgo == "" {
				t.Fatalf("TouchedAgo must still report the last ledger update")
			}
		})
	}
}
