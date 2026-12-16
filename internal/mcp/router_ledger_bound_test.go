package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// longLane mirrors claude-finalwishes-m5 on 2026-12-16: ~1,580 finished tasks,
// each carrying its own free-text phase (so one phase group per task), plus a
// few open ones.
func longLane(done int, open ...routerstore.Task) ledger.BoardSummary {
	var tasks []routerstore.Task
	for i := 0; i < done; i++ {
		tasks = append(tasks, routerstore.Task{Agent: "a", TaskID: fmt.Sprintf("d%d", i), Status: "done",
			Phase: fmt.Sprintf("Receipt reconciliation wave %d", i), Subject: "finished"})
	}
	tasks = append(tasks, open...)
	return ledger.Summarize(ledger.BuildFrom(nil, tasks, nil, "", time.Now().UTC(), time.Hour))
}

func openTasks() []routerstore.Task {
	return []routerstore.Task{
		{Agent: "a", TaskID: "o1", Status: "in-progress", Phase: "Infrastructure", Subject: "x"},
		{Agent: "a", TaskID: "o2", Status: "blocked", Phase: "Governance", Subject: "x"},
		{Agent: "a", TaskID: "o3", Status: "pending", Phase: "Release", Subject: "x"},
	}
}

const resultLimit = 25000 // far under the client's cap; the incident was 326,051

func TestRouterLedgerDefaultIsBoundedAndShowsEveryOpenPhase(t *testing.T) {
	bs := longLane(1580, openTasks()...)
	full := renderRouterLedger(bs, true)
	got := renderRouterLedger(bs, false)

	t.Logf("output size: include_done=true %d chars / %d lines; default %d chars / %d lines",
		len(full), strings.Count(full, "\n"), len(got), strings.Count(got, "\n"))

	// Negative control: the same bound check must reject the unbounded output,
	// otherwise a passing default proves nothing.
	if len(full) <= resultLimit {
		t.Fatalf("control failed: full output is only %d chars, fixture does not reproduce the incident", len(full))
	}
	if len(got) > resultLimit {
		t.Fatalf("default output %d chars, want <= %d", len(got), resultLimit)
	}
	for _, name := range []string{"Infrastructure", "Governance", "Release"} {
		if !strings.Contains(got, name) {
			t.Fatalf("open phase %q missing from default output:\n%s", name, got)
		}
	}
	if strings.Contains(got, "Receipt reconciliation wave") {
		t.Fatalf("finished phases leaked into default output")
	}
}

func TestRouterLedgerCountsUnchangedAndOmittedCountRight(t *testing.T) {
	bs := longLane(1580, openTasks()...)
	got := renderRouterLedger(bs, false)
	for _, want := range []string{
		"Done 1580", "Active 3", "Blocked  1",
		`"total_tasks": 1583`, `"done_tasks": 1580`, `"active_tasks": 3`, `"blocked_tasks": 1`, `"pct_done": 99`,
		"(1580 finished phases, 1580 done tasks, left out; pass include_done=true to list them)",
		`"omitted_finished_phases": 1580`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	// the input summary is not mutated by the filter
	if len(bs.Phases) != 1583 || bs.OmittedPhases != 0 {
		t.Fatalf("WithoutFinishedPhases mutated its receiver: %d phases", len(bs.Phases))
	}
}

func TestRouterLedgerIncludeDoneIsTodaysOutput(t *testing.T) {
	bs := longLane(30, openTasks()...)
	want := bs.TextBoard() + "\nJSON:\n"
	got := renderRouterLedger(bs, true)
	if !strings.HasPrefix(got, want) {
		t.Fatalf("include_done text board differs from ledger.TextBoard()")
	}
	if strings.Contains(got, "left out") || strings.Contains(got, "omitted_finished") {
		t.Fatalf("include_done output carries omission markers")
	}
	if strings.Count(got, "Receipt reconciliation wave") < 30 {
		t.Fatalf("include_done dropped finished phases")
	}
}

// An unknown status is not done: its phase must stay visible.
func TestRouterLedgerUnknownStatusIsShown(t *testing.T) {
	bs := longLane(5, routerstore.Task{Agent: "a", TaskID: "u", Status: "quantum-limbo", Phase: "Mystery lane", Subject: "x"})
	got := renderRouterLedger(bs, false)
	if !strings.Contains(got, "Mystery lane") {
		t.Fatalf("phase holding an unknown-status task was hidden:\n%s", got)
	}
	if !strings.Contains(got, "(5 finished phases, 5 done tasks, left out") {
		t.Fatalf("omitted count wrong:\n%s", got)
	}
}

func TestRouterLedgerToolSchemaDeclaresIncludeDone(t *testing.T) {
	for _, tool := range NewServer().tools {
		if tool.Name == "router_ledger" {
			f, ok := tool.InputSchema.Properties["include_done"]
			if !ok || f.Type != "boolean" || !strings.Contains(tool.Description, "include_done") {
				t.Fatalf("router_ledger schema/description lacks include_done: %+v", tool)
			}
			return
		}
	}
	t.Fatal("router_ledger not registered")
}
