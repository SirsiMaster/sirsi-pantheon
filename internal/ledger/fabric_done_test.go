package ledger

import (
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestFabricLaneDone(t *testing.T) {
	t.Parallel()
	b := FabricFrom(Snapshot{Agents: []Agent{{AgentID: "lane-a", Tasks: []routerstore.Task{
		{TaskID: "1", Status: "done"}, {TaskID: "2", Status: "done"}, {TaskID: "3", Status: "pending"}, {TaskID: "4", Status: "canceled"},
	}}}}, nil, "test")
	if len(b.Lanes) != 1 || b.Lanes[0].Done != 2 {
		t.Fatalf("lane done: %+v", b.Lanes)
	}
}
