package router

import (
	"fmt"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func closedItem(id, title, result string) routerstore.Item {
	return routerstore.Item{ID: id, Title: title, Status: "closed", Result: result}
}

func TestSharedBlanketClosesFlagsOneBodyClosingManyAndNamesTheUnaddressed(t *testing.T) {
	report := strings.Repeat("STATUS REPORT: everything is fine across the fabric. ", 4) // > 120 runes, so the prefix is shared
	var items []routerstore.Item
	for i := 0; i < 5; i++ {
		items = append(items, closedItem(fmt.Sprintf("it-%d", i), fmt.Sprintf("distinct request %d", i), report))
	}
	// One of them is actually named by the report body.
	items[0].Result = report + " Addresses it-0 directly."
	// Distinct bodies and open items never group.
	items = append(items, closedItem("solo", "own", "a specific answer"), routerstore.Item{ID: "o", Status: "open", Result: report})

	got := SharedBlanketCloses(items, 3)
	if len(got) != 1 {
		t.Fatalf("want one blanket group, got %d: %+v", len(got), got)
	}
	g := got[0]
	if len(g.Items) != 5 {
		t.Fatalf("five items share the 120-rune prefix, got %d", len(g.Items))
	}
	if strings.Contains(strings.Join(g.Unaddressed, ","), "it-0") {
		t.Errorf("it-0 is named by its own body and must not be unaddressed: %v", g.Unaddressed)
	}
	if len(g.Unaddressed) != 4 {
		t.Errorf("the four items no body names must be unaddressed, got %v", g.Unaddressed)
	}
	// Control: at or under the limit nothing is flagged.
	if len(SharedBlanketCloses(items, 10)) != 0 {
		t.Error("a group within the limit must not be flagged")
	}
}
