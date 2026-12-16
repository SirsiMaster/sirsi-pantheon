package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestTaskListFilters(t *testing.T) {
	long := strings.Repeat("x", 300)
	tasks := []routerstore.Task{
		{Agent: "a", TaskID: "t-ok", Status: "pending", Subject: "do\nthe thing"},
		{Agent: "a", TaskID: "t-blocked", Status: "blocked", BlockedBy: "waiting on owner", Subject: long},
		{Agent: "a", TaskID: "t-done", Status: "done", Subject: "old"},
		{Agent: "a", TaskID: "t-exhausted", Status: "pending", Subject: "tried 3x"},
		{Agent: "a", TaskID: "t-withdrawn", Status: "withdrawn", Subject: "gone"},
	}
	eligible := func(_, id string) (bool, error) { return id == "t-ok", nil }

	open, err := filterTasks(tasks, true, false, eligible)
	if err != nil || len(open) != 3 {
		t.Fatalf("--open = %d rows, %v; want 3 non-terminal", len(open), err)
	}
	var b bytes.Buffer
	writeTaskLines(&b, open, false)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || lines[0] != "t-ok\tpending\t-\tdo the thing" {
		t.Fatalf("open lines = %q", lines)
	}
	if f := strings.Split(lines[1], "\t"); f[2] != "waiting on owner" || len([]rune(f[3])) != 120 {
		t.Fatalf("blocked line = %q (subject runes %d)", lines[1], len([]rune(f[3])))
	}

	cl, err := filterTasks(tasks, false, true, eligible)
	if err != nil || len(cl) != 1 || cl[0].TaskID != "t-ok" {
		t.Fatalf("--claimable = %+v, %v; want only t-ok", cl, err)
	}
	b.Reset()
	writeTaskLines(&b, cl, true)
	if got := b.String(); got != "t-ok\tpending\tclaimable\tdo the thing\n" {
		t.Fatalf("claimable line = %q", got)
	}
}

func TestTaskListFlagsRegistered(t *testing.T) {
	for _, f := range []string{"open", "claimable", "json"} {
		if routerTaskListCmd.Flags().Lookup(f) == nil {
			t.Fatalf("task list missing --%s", f)
		}
	}
}
