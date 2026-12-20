package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func noPerRow(t *testing.T) func(string) (bool, error) {
	return func(id string) (bool, error) {
		t.Helper()
		t.Errorf("per-row store call for %s", id)
		return false, nil
	}
}

func TestTaskListFilters(t *testing.T) {
	long := strings.Repeat("x", 300)
	tasks := []routerstore.Task{
		{Agent: "a", TaskID: "t-ok", Status: "pending", Subject: "do\nthe thing"},
		{Agent: "a", TaskID: "t-blocked", Status: "blocked", BlockedBy: "waiting on owner", Subject: long},
		{Agent: "a", TaskID: "t-done", Status: "done", Subject: "old"},
		{Agent: "a", TaskID: "t-after", Status: "pending", BlockedBy: "t-done", Subject: "dep done"},
		{Agent: "a", TaskID: "t-withdrawn", Status: "withdrawn", Subject: "gone"},
	}

	open, err := filterTasks(tasks, false, "a", nil, nil)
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

	// Two rows survive the local rule and the lane's count says both are
	// dispatchable: the answer needs no per-row call. The dependency is only
	// visible in the FULL list (t-done is terminal).
	cl, err := filterTasks(tasks, true, "a", func() (int, error) { return 2, nil }, noPerRow(t))
	if err != nil || len(cl) != 2 || cl[0].TaskID != "t-ok" || cl[1].TaskID != "t-after" {
		t.Fatalf("--claimable = %+v, %v; want t-ok, t-after", cl, err)
	}
	b.Reset()
	writeTaskLines(&b, cl[:1], true)
	if got := b.String(); got != "t-ok\tpending\tclaimable\tdo the thing\n" {
		t.Fatalf("claimable line = %q", got)
	}

	// Count 0: nothing, still no per-row call.
	if cl, err = filterTasks(tasks, true, "a", func() (int, error) { return 0, nil }, noPerRow(t)); err != nil || len(cl) != 0 {
		t.Fatalf("count 0 = %+v, %v", cl, err)
	}
	// Count 1 of 2 survivors (one is leased or exhausted, which the listed
	// fields cannot show): the per-row fallback decides.
	calls := 0
	cl, err = filterTasks(tasks, true, "a", func() (int, error) { return 1, nil }, func(id string) (bool, error) {
		calls++
		return id == "t-ok", nil
	})
	if err != nil || len(cl) != 1 || cl[0].TaskID != "t-ok" || calls != 1 {
		t.Fatalf("count 1 = %+v, %v after %d calls", cl, err, calls)
	}
}

func TestClaimableTextCapAndJSON(t *testing.T) {
	var tasks []routerstore.Task
	for i := 0; i < claimableTextCap+7; i++ {
		tasks = append(tasks, routerstore.Task{Agent: "a", TaskID: fmt.Sprintf("t-%03d", i), Status: "pending", Subject: "s"})
	}
	var b bytes.Buffer
	writeTaskLines(&b, tasks, true)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != claimableTextCap+1 || !strings.HasPrefix(lines[claimableTextCap], "… 7 more") || !strings.Contains(lines[claimableTextCap], "--json") {
		t.Fatalf("got %d lines, last %q", len(lines), lines[len(lines)-1])
	}
	// At the cap exactly: no more-line. --open never caps.
	for _, c := range []struct {
		n         int
		claimable bool
	}{{claimableTextCap, true}, {claimableTextCap + 7, false}} {
		b.Reset()
		writeTaskLines(&b, tasks[:c.n], c.claimable)
		if got := strings.Count(b.String(), "\n"); got != c.n {
			t.Fatalf("n=%d claimable=%v printed %d lines", c.n, c.claimable, got)
		}
	}
	// JSON is the plain slice: complete.
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(tasks); err != nil {
		t.Fatal(err)
	}
	var back []routerstore.Task
	if err := json.Unmarshal(out.Bytes(), &back); err != nil || len(back) != len(tasks) {
		t.Fatalf("json rows = %d, %v; want %d", len(back), err, len(tasks))
	}
}

func TestTaskListFlagsRegistered(t *testing.T) {
	for _, f := range []string{"open", "claimable", "json"} {
		if routerTaskListCmd.Flags().Lookup(f) == nil {
			t.Fatalf("task list missing --%s", f)
		}
	}
	if !strings.Contains(routerTaskListCmd.Long, "at most 50 rows") {
		t.Fatal("Long help must state the 50-row cap")
	}
}
