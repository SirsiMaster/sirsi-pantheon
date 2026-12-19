package dashboard

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/supervision"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// The lane-escalation pass reads only non-terminal tasks (ledger.BuildOpenWork). Terminal rows feed no
// input of supervision.Escalations, so the escalations it routes must equal the full-ledger ones.
func TestEscalationsSameFromOpenTasksOnly(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stamp := now.Add(-time.Hour).Format(time.RFC3339)
	var all, open []routerstore.Task
	add := func(agent, id, status string) {
		task := routerstore.Task{Agent: agent, TaskID: id, Status: status, Updated: stamp}
		all = append(all, task)
		if !routerstore.IsTerminalTaskStatus(status) {
			open = append(open, task)
		}
	}
	for i := 0; i < 20; i++ {
		add("stuck", fmt.Sprintf("d%d", i), "done")
		add("fine", fmt.Sprintf("d%d", i), "done")
		add("doneonly", fmt.Sprintf("d%d", i), "done")
		add("retired", fmt.Sprintf("w%d", i), "withdrawn")
	}
	add("stuck", "p1", "pending")
	add("fine", "p1", "in-progress")
	add("blockedlane", "b1", "blocked")
	items := []work.Item{
		{ID: "i1", To: "stuck", Status: "open", Opened: stamp},
		{ID: "i2", To: "stuck", Status: "open", Opened: stamp},
		{ID: "i3", To: "fine", Status: "open", Opened: stamp},
		{ID: "i4", To: "blockedlane", Status: "open", Opened: stamp},
	}
	unroutable := map[string]bool{"stuck": true, "blockedlane": true, "fine": false, "doneonly": true, "retired": true}

	escalate := func(tasks []routerstore.Task) ([]supervision.Escalation, map[string]FleetLane) {
		snap := ledger.BuildFrom(items, tasks, nil, "", now, ledger.DefaultStaleAfter)
		board := NewFleetTracker(nil).ObserveWithRoutability(snap, now, unroutable)
		var lanes []supervision.LaneInput
		states := map[string]supervision.LaneState{}
		byAgent := map[string]FleetLane{}
		for _, l := range board.Lanes {
			byAgent[l.Agent] = l
			lanes = append(lanes, supervision.LaneInput{
				Agent:    l.Agent,
				Sources:  supervision.Sources{OpenItems: l.Inbox, ActionableTasks: l.Active + l.Stalled, BlockedTasks: l.Blocked},
				Routable: l.Routable,
			})
			states[l.Agent] = supervision.LaneState(l.State)
		}
		return supervision.Escalations(lanes, states), byAgent
	}
	wantEsc, wantLanes := escalate(all)
	gotEsc, gotLanes := escalate(open)
	if len(wantEsc) == 0 {
		t.Fatal("fixture escalates nothing; it must exercise the path")
	}
	if !reflect.DeepEqual(gotEsc, wantEsc) {
		t.Fatalf("escalations differ:\n open-only %+v\n full      %+v", gotEsc, wantEsc)
	}
	// Every lane with live work reads the same; lanes with only terminal tasks simply are not listed.
	for agent, w := range wantLanes {
		g, ok := gotLanes[agent]
		if !ok {
			if w.Open != 0 || w.Inbox != 0 {
				t.Fatalf("lane %s with live work is missing from the open-only board", agent)
			}
			continue
		}
		if g.State != w.State || g.Inbox != w.Inbox || g.Open != w.Open || g.Active != w.Active || g.Stalled != w.Stalled || g.Blocked != w.Blocked || g.Routable != w.Routable {
			t.Fatalf("lane %s differs: open-only %+v, full %+v", agent, g, w)
		}
	}
}
