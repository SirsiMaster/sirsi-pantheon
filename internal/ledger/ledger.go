// Package ledger builds the router's universal task read model. It owns no
// persistence: dispatch/routerstore own messages and tasks; router owns thread
// heartbeats. Ledger joins those truths once for every surface.
package ledger

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

const DefaultStaleAfter = 4 * time.Hour

type Item struct {
	ID              string   `json:"id"`
	Agent           string   `json:"agent"`
	Title           string   `json:"title"`
	From            string   `json:"from"`
	Type            string   `json:"type,omitempty"`
	Opened          string   `json:"opened"`
	AgeSeconds      float64  `json:"age_seconds"`
	Stale           bool     `json:"stale"`
	Picked          bool     `json:"picked"`
	Blocked         bool     `json:"blocked"`
	BlockedBy       string   `json:"blocked_by,omitempty"`
	DependencyChain []string `json:"dependency_chain,omitempty"`
}

type Agent struct {
	AgentID           string             `json:"agent"`
	Items             []Item             `json:"items"`
	Tasks             []routerstore.Task `json:"tasks"`
	OldestAgeSeconds  float64            `json:"oldest_item_age_seconds"`
	Stale             bool               `json:"stale"`
	BlockedCount      int                `json:"blocked_count"`
	UnblockedUnpicked int                `json:"unblocked_unpicked_count"`
	LatestHeartbeat   string             `json:"latest_heartbeat,omitempty"`
	// OpenTasks/BlockedTasks count the TASK REGISTRY, not the inbox. The three
	// counters above are item-only; without these a lane with an empty inbox and
	// a full ledger renders "0 open · blocked 0 · unblocked/unpicked 0" and reads
	// as no-work-to-do (A35: scope the check to the claim).
	OpenTasks    int `json:"open_tasks"`
	BlockedTasks int `json:"blocked_tasks"`
}

type Snapshot struct {
	GeneratedAt string  `json:"generated_at"`
	StaleAfter  string  `json:"stale_after"`
	Agents      []Agent `json:"agents"`
}

// Build joins open items, terminal dependency truth, thread heartbeats/current
// work, and the task registry. agent may be empty for a fleet-wide snapshot.
//
// Build reads only the live (non-terminal) threads: BuildFrom skips terminal rows, so the closed and
// reaped history (~7 MB per call over the relay) cannot change the snapshot.
func Build(repoRoot, agent string, now time.Time, staleAfter time.Duration) (Snapshot, error) {
	snapshot, _, err := buildWithThreadsContext(context.Background(), repoRoot, agent, now, staleAfter, true, false)
	return snapshot, err
}

// BuildOpenWork is the fleet-wide Build for callers that only count live work (the Horus lane-escalation
// pass): each lane's Tasks hold its non-terminal rows only, so the done/canceled/withdrawn history (~22 MB
// per read over the relay) is not fetched. Per-lane OpenTasks, BlockedTasks and the item fields are
// identical to Build's; only Tasks (and lanes that have nothing but terminal tasks) differ.
func BuildOpenWork(repoRoot string, now time.Time, staleAfter time.Duration) (Snapshot, error) {
	snapshot, _, err := buildWithThreadsContext(context.Background(), repoRoot, "", now, staleAfter, true, true)
	return snapshot, err
}

// listOpenTasks reads the non-terminal tasks, falling back to the full ledger filtered locally when the
// service predates ListOpenTasks ("no such store method" and nothing else).
func listOpenTasks(store routerstore.Store) ([]routerstore.Task, error) {
	tasks, err := store.ListOpenTasks()
	if err == nil || !strings.Contains(err.Error(), "no such store method") {
		return tasks, err
	}
	all, err := store.ListTasks("")
	if err != nil {
		return nil, err
	}
	open := all[:0]
	for _, t := range all {
		if !routerstore.IsTerminalTaskStatus(t.Status) {
			open = append(open, t)
		}
	}
	return open, nil
}

// buildWithThreadsContext also returns the registry it read. The Fabric read passes liveOnly=false
// because its thread metadata lists every row, terminal history included. openOnly (fleet-wide only)
// reads non-terminal tasks.
func buildWithThreadsContext(ctx context.Context, repoRoot, agent string, now time.Time, staleAfter time.Duration, liveOnly, openOnly bool) (Snapshot, *router.ThreadRegistry, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer f.Close()
	// The three reads are independent remote calls (measured 1-2 s each on the
	// M1 against the service); run them together so the snapshot stage costs
	// the slowest, not the sum. Errors keep the original precedence.
	var (
		all                          []work.Item
		tasks                        []routerstore.Task
		threads                      *router.ThreadRegistry
		errAll, errTasks, errThreads error
		wg                           sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		all, _, errAll = f.ListActiveContext(ctx)
	}()
	go func() {
		defer wg.Done()
		if openOnly && agent == "" {
			tasks, errTasks = listOpenTasks(f.Store())
			return
		}
		if contextual, ok := f.Store().(interface {
			ListTasksContext(context.Context, string) ([]routerstore.Task, error)
		}); ok {
			tasks, errTasks = contextual.ListTasksContext(ctx, agent)
		} else {
			tasks, errTasks = f.Store().ListTasks(agent)
		}
	}()
	go func() {
		defer wg.Done()
		if liveOnly {
			threads, errThreads = router.LoadLiveThreadRegistryContext(ctx, repoRoot+"/.agents/idea-router")
		} else {
			threads, errThreads = router.LoadThreadRegistryContext(ctx, repoRoot+"/.agents/idea-router")
		}
	}()
	wg.Wait()
	for _, err := range []error{errAll, errTasks, errThreads} {
		if err != nil {
			return Snapshot{}, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, nil, err
	}
	return BuildFrom(all, tasks, threads, agent, now, staleAfter), threads, nil
}

func BuildFrom(all []work.Item, tasks []routerstore.Task, threads *router.ThreadRegistry, scope string, now time.Time, staleAfter time.Duration) Snapshot {
	byID := make(map[string]work.Item, len(all))
	agents := map[string]*Agent{}
	for _, it := range all {
		byID[it.ID] = it
		if itemTerminal(it.Status) || (scope != "" && it.To != scope) {
			continue
		}
		if agents[it.To] == nil {
			agents[it.To] = &Agent{AgentID: it.To}
		}
	}
	for _, t := range tasks {
		if scope != "" && t.Agent != scope {
			continue
		}
		if agents[t.Agent] == nil {
			agents[t.Agent] = &Agent{AgentID: t.Agent}
		}
		agents[t.Agent].Tasks = append(agents[t.Agent].Tasks, t)
		if routerstore.IsTerminalTaskStatus(t.Status) {
			continue
		}
		agents[t.Agent].OpenTasks++
		if t.Status == "blocked" {
			agents[t.Agent].BlockedTasks++
		}
	}

	latest := map[string]time.Time{}
	picked := map[string]bool{}
	if threads != nil {
		for _, t := range threads.Threads {
			if t == nil || t.Status.IsTerminal() || t.Status.IsParked() {
				continue
			}
			if t.LastSeenAt.After(latest[t.AgentID]) {
				latest[t.AgentID] = t.LastSeenAt
			}
			if t.CurrentItem != "" {
				picked[t.CurrentItem] = true
			}
		}
	}

	for _, it := range all {
		if itemTerminal(it.Status) || (scope != "" && it.To != scope) {
			continue
		}
		opened, _ := time.Parse(time.RFC3339, it.Opened)
		age := now.Sub(opened).Seconds()
		if opened.IsZero() || age < 0 {
			age = 0
		}
		hb, hasHB := latest[it.To]
		stale := !hasHB || now.Sub(hb) >= staleAfter
		chain, blocked := dependencyChain(it.BlockedBy, byID)
		li := Item{ID: it.ID, Agent: it.To, Title: it.Title, From: it.From, Type: it.Type, Opened: it.Opened,
			AgeSeconds: age, Stale: stale, Picked: picked[it.ID], Blocked: blocked, BlockedBy: it.BlockedBy, DependencyChain: chain}
		a := agents[it.To]
		a.Items = append(a.Items, li)
		if age > a.OldestAgeSeconds {
			a.OldestAgeSeconds = age
		}
		a.Stale = a.Stale || stale
		if blocked {
			a.BlockedCount++
		} else if !li.Picked {
			a.UnblockedUnpicked++
		}
	}
	for id, hb := range latest {
		if a := agents[id]; a != nil {
			a.LatestHeartbeat = hb.UTC().Format(time.RFC3339)
		}
	}

	ids := make([]string, 0, len(agents))
	for id := range agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	s := Snapshot{GeneratedAt: now.UTC().Format(time.RFC3339), StaleAfter: staleAfter.String()}
	for _, id := range ids {
		a := agents[id]
		sort.Slice(a.Items, func(i, j int) bool { return a.Items[i].ID < a.Items[j].ID })
		s.Agents = append(s.Agents, *a)
	}
	return s
}

// dependencyChain follows item-to-item edges. Missing dependencies remain
// blocking (fail closed); a terminal dependency releases the dependent item.
func dependencyChain(first string, byID map[string]work.Item) ([]string, bool) {
	if strings.TrimSpace(first) == "" {
		return nil, false
	}
	var chain []string
	seen := map[string]bool{}
	cur := first
	for cur != "" {
		chain = append(chain, cur)
		if seen[cur] {
			chain = append(chain, "cycle")
			return chain, true
		}
		seen[cur] = true
		dep, ok := byID[cur]
		if !ok {
			chain = append(chain, "missing")
			return chain, true
		}
		if itemTerminal(dep.Status) {
			return chain, false
		}
		cur = dep.BlockedBy
		if cur == "" {
			return chain, true
		}
	}
	return chain, true
}

func itemTerminal(status string) bool {
	switch status {
	case "closed", "completed", "dead_letter":
		return true
	}
	return false
}

func FormatAge(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	d := time.Duration(seconds * float64(time.Second))
	if d < time.Minute {
		return "<1m"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d%(24*time.Hour)) / int(time.Hour)
	minutes := int(d%time.Hour) / int(time.Minute)
	if days > 0 {
		return fmt.Sprintf("%dd%dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

// PhaseGroup clusters tasks under a plain-English label for owner-facing rendering.
type PhaseGroup struct {
	Name    string `json:"name"` // plain-English label (e.g. "Infrastructure")
	Total   int    `json:"total"`
	Done    int    `json:"done"`
	Active  int    `json:"active"`
	Blocked int    `json:"blocked"`
	PctDone int    `json:"pct_done"` // Done*100/Total (0 if 0)
}

// BoardSummary is the compact owner-facing view used by the menubar, TUI, and
// MCP router_ledger tool. Derived from a Snapshot so every surface shows
// identical numbers.
type BoardSummary struct {
	// Task registry counts (durable tasks registered with `sirsi router task add`).
	TotalTasks   int `json:"total_tasks"`
	DoneTasks    int `json:"done_tasks"`
	ActiveTasks  int `json:"active_tasks"`
	BlockedTasks int `json:"blocked_tasks"`
	PctDone      int `json:"pct_done"` // DoneTasks*100/TotalTasks (0 if 0)

	// Phase groups — tasks clustered by plain-English phase for owner rendering.
	// Empty when no tasks carry a non-empty Phase field.
	Phases []PhaseGroup `json:"phases,omitempty"`

	// Open inbox items.
	OpenItems    int `json:"open_items"`
	BlockedItems int `json:"blocked_items"` // items with Blocked==true

	// Blockers — items waiting on owner/user or an explicit dep.
	Blockers []BoardBlocker `json:"blockers,omitempty"`

	// Set only by WithoutFinishedPhases: phase groups left out of Phases because
	// every task in them is done. Zero (and absent from JSON) everywhere else.
	OmittedPhases     int `json:"omitted_finished_phases,omitempty"`
	OmittedPhaseTasks int `json:"omitted_finished_phase_tasks,omitempty"`

	GeneratedAt string `json:"generated_at"`
}

// BoardBlocker is one line on the blockers table.
type BoardBlocker struct {
	Agent  string `json:"agent"`
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
	Age    string `json:"age"`
}

// Summarize distills a Snapshot into a BoardSummary for compact surface rendering.
func Summarize(s Snapshot) BoardSummary {
	return fabricFacts(s).Ledger
}

// WithoutFinishedPhases drops phase groups with no open task (Active == 0, i.e.
// every task done; any non-done status, known or not, counts as Active and is
// kept). Task counts stay whole-ledger. A lane's phases are free text, so
// finished work can mean one group per task (~1,000 groups, 326k chars on
// claude-finalwishes-m5); only the unfinished groups are what a worker needs.
func (bs BoardSummary) WithoutFinishedPhases() BoardSummary {
	kept := make([]PhaseGroup, 0, len(bs.Phases))
	for _, p := range bs.Phases {
		if p.Active == 0 {
			bs.OmittedPhases++
			bs.OmittedPhaseTasks += p.Total
			continue
		}
		kept = append(kept, p)
	}
	bs.Phases = kept
	return bs
}

// TextBoard renders a compact multi-line ASCII board for CLI/MCP text output.
func (bs BoardSummary) TextBoard() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n  ── Ledger Board ──\n")
	if bs.TotalTasks > 0 {
		bar := progressBar(bs.PctDone, 20)
		fmt.Fprintf(&sb, "  Tasks     %s  %d%%\n", bar, bs.PctDone)
		fmt.Fprintf(&sb, "  Done %-4d  Active %-4d  Blocked  %d\n", bs.DoneTasks, bs.ActiveTasks, bs.BlockedTasks)
		fmt.Fprintln(&sb, "  Active includes blocked tasks; blocked is a subset.")
		if len(bs.Phases) > 1 || bs.OmittedPhases > 0 {
			fmt.Fprintf(&sb, "\n  By phase:\n")
			for _, pg := range bs.Phases {
				bar := progressBar(pg.PctDone, 12)
				fmt.Fprintf(&sb, "    %-18s %s  %d/%d\n",
					truncateLedger(pg.Name, 18), bar, pg.Done, pg.Total)
			}
			if bs.OmittedPhases > 0 {
				fmt.Fprintf(&sb, "    (%d finished phases, %d done tasks, left out; pass include_done=true to list them)\n",
					bs.OmittedPhases, bs.OmittedPhaseTasks)
			}
		}
	}
	fmt.Fprintf(&sb, "  Open items %-4d  Blocked items  %d\n", bs.OpenItems, bs.BlockedItems)
	if len(bs.Blockers) > 0 {
		fmt.Fprintf(&sb, "\n  Blocked items (name the gate):\n")
		for _, bl := range bs.Blockers {
			fmt.Fprintf(&sb, "    • [%s] %s  ← %s  (%s)\n",
				bl.Age, truncateLedger(bl.Title, 48), bl.Agent, bl.ItemID)
		}
	}
	fmt.Fprintln(&sb)
	return sb.String()
}

func progressBar(pct, width int) string {
	filled := pct * width / 100
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"
}

func truncateLedger(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
