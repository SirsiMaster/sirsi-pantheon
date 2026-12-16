package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func pullUnackedFixture() []work.Item {
	return []work.Item{
		{ID: "a-acked", From: "s", Title: "t1", Opened: "2026-12-16T00:00:00Z", AckedAt: "2026-12-16T01:00:00Z"},
		{ID: "b-new", From: "s", Title: "t2", Opened: "2026-12-16T00:00:01Z"},
		{ID: "c-new", From: "s", Title: "t3", Opened: "2026-12-16T00:00:02Z"},
	}
}

func runPull(t *testing.T, items []work.Item, args ...string) string {
	t.Helper()
	var out, warnings bytes.Buffer
	cmd := routerPullFixtureCommand(t, func(string) ([]work.Item, error) { return items, nil }, &out, &warnings)
	cmd.SetArgs(append([]string{"pull", "lane"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestRouterPullShowsAckedLineAndLeavesUnackedItemUnchanged(t *testing.T) {
	got := runPull(t, pullUnackedFixture())
	if !strings.Contains(got, "  • a-acked\n    from: s\n      title: t1\n      opened: 2026-12-16T00:00:00Z\n      acked: 2026-12-16T01:00:00Z\n\n") {
		t.Fatalf("acked line missing: %q", got)
	}
	// byte-identical block for an item that was never acknowledged
	if !strings.Contains(got, "  • b-new\n    from: s\n      title: t2\n      opened: 2026-12-16T00:00:01Z\n\n  • c-new") {
		t.Fatalf("unacknowledged item output changed: %q", got)
	}
	if !strings.HasPrefix(got, "  3 open items for lane:\n\n") {
		t.Fatalf("default header changed: %q", got)
	}
	// parsers (threadcmd.go) key on "• " per item: one marker per item, none added.
	if n := strings.Count(got, "• "); n != 3 {
		t.Fatalf("item marker count = %d, want 3", n)
	}
}

func TestRouterPullUnackedFiltersAndCounts(t *testing.T) {
	got := runPull(t, pullUnackedFixture(), "--unacked")
	if !strings.HasPrefix(got, "  2 unacknowledged of 3 open items for lane:\n\n") {
		t.Fatalf("count line: %q", got)
	}
	if strings.Contains(got, "a-acked") || !strings.Contains(got, "b-new") || !strings.Contains(got, "c-new") {
		t.Fatalf("filter wrong: %q", got)
	}
	// NEGATIVE CONTROL: the same input without the flag must still list the acked
	// item, proving the flag (not the fixture) removed it.
	if !strings.Contains(runPull(t, pullUnackedFixture()), "a-acked") {
		t.Fatal("negative control: default output must include the acked item")
	}
	// All acknowledged: honest zero line, no item markers.
	all := []work.Item{{ID: "x", AckedAt: "2026-12-16T01:00:00Z"}, {ID: "y", AckedAt: "2026-12-16T01:00:00Z"}}
	z := runPull(t, all, "--unacked")
	if z != "  No unacknowledged items for lane (0 unacknowledged of 2 open).\n" || strings.Contains(z, "• ") {
		t.Fatalf("all-acked output: %q", z)
	}
	if e := runPull(t, nil, "--unacked"); e != "  No open items for lane.\n" {
		t.Fatalf("empty inbox output: %q", e)
	}
}

func TestRouterPullUnackedJSONIsFilteredSameShape(t *testing.T) {
	var out, warnings bytes.Buffer
	cmd := routerPullFixtureCommand(t, func(string) ([]work.Item, error) { return pullUnackedFixture(), nil }, &out, &warnings)
	cmd.SetArgs([]string{"pull", "lane", "--json", "--unacked"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	rows := decodeRouterPullDocument(t, out.String())
	if len(rows) != 2 || rows[0].ID != "b-new" || rows[1].ID != "c-new" {
		t.Fatalf("json filter: %+v", rows)
	}
	if !strings.Contains(runPull(t, pullUnackedFixture(), "--json"), `"AckedAt": "2026-12-16T01:00:00Z"`) {
		t.Fatal("default JSON must keep carrying AckedAt")
	}
}
