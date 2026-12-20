package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dashboard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/supervision"
)

// activeThreadCountByAgent returns a map of agent-id → count of threads that
// are non-terminal, non-suspended, AND have a fresh heartbeat. A positive count
// means the lane has at least one registered session or worker that is both
// confirmed not dead AND recently heard from — the lane may be running even when
// it has no automatic wake mechanism.
//
// Staleness check is intentional: status:"active" is stored state, populated at
// registration and only updated when the conduit sweep runs (~15 min cadence).
// A session that died without reaping keeps status:"active" until the next
// conduit pass — trusting status alone would suppress escalation for a lane that
// is genuinely stopped. LastSeenAt is the real liveness signal.
//
// Errors return an empty map (fail-open: escalate rather than suppress when
// thread state is unreadable — the safe direction for an alerting function).
func activeThreadCountByAgent(repoRoot string, now time.Time) map[string]int {
	routerRoot := filepath.Join(repoRoot, ".agents", "idea-router")
	treg, err := router.LoadLiveThreadRegistry(routerRoot) // only non-terminal rows are counted below
	if err != nil {
		return map[string]int{}
	}
	counts := make(map[string]int)
	for _, thr := range treg.SortedThreads() {
		if thr.Status.IsTerminal() || thr.Status.IsParked() {
			continue
		}
		// ponytail: reuses IsStale() from threads.go — single staleness predicate
		if thr.IsStale(now, router.DefaultThreadStaleAfter) {
			continue
		}
		counts[thr.AgentID]++
	}
	return counts
}

// escalateStuckLanes routes lanes that no wake can reach to the owner, and
// returns what it actually sent.
//
// It reuses the fleet board's own producer rather than recomputing lane state.
// A second read model would drift from the board, and the owner would be paged
// about a lane whose row reads healthy — the same divergence-by-construction
// that made three surfaces disagree before the fleet board unified them.
func escalateStuckLanes(repoRoot string) ([]supervision.Escalation, error) {
	if repoRoot == "" {
		return nil, nil
	}
	now := time.Now()
	// Open work only: Escalations reads per-lane open items, actionable and blocked tasks, never terminal rows.
	snap, err := ledger.BuildOpenWork(repoRoot, now.UTC(), ledger.DefaultStaleAfter)
	if err != nil {
		return nil, fmt.Errorf("escalate lanes: build ledger: %w", err)
	}
	// Escalation REQUIRES known routability. Paging the owner about a lane whose
	// reachability we could not establish is a claim we have not earned, and a
	// wrong escalation trains the channel to be ignored.
	unroutable, err := unroutableAgents(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("escalate lanes: %w — refusing to escalate on unknown routability", err)
	}
	board := dashboard.NewFleetTracker(nil).ObserveWithRoutability(snap, now, unroutable)
	threadCounts := activeThreadCountByAgent(repoRoot, now)

	lanes := make([]supervision.LaneInput, 0, len(board.Lanes))
	states := make(map[string]supervision.LaneState, len(board.Lanes))
	for _, l := range board.Lanes {
		lanes = append(lanes, supervision.LaneInput{
			Agent: l.Agent,
			Sources: supervision.Sources{
				OpenItems:       l.Inbox,
				ActionableTasks: l.Active + l.Stalled,
				BlockedTasks:    l.Blocked,
			},
			Routable:      l.Routable,
			ActiveThreads: threadCounts[l.Agent],
			// Probe the process only for lanes that could be escalated at all:
			// pgrep per lane per pass is not free.
			WatcherAlive: !l.Routable && l.Inbox > 0 && router.WatcherAliveByAgent(l.Agent),
		})
		states[l.Agent] = supervision.LaneState(l.State)
	}
	return router.RouteLaneEscalations(
		filepath.Join(repoRoot, ".agents", "idea-router"),
		supervision.Escalations(lanes, states),
	)
}

// laneEscalationInterval paces the resident loop's escalation pass. The pass reads the whole task
// ledger, terminal rows included (~16 MB, 21.6 MB on the spool), and the owner card it feeds is
// deduped by title and describes lanes stuck for hours, so a 10-minute look costs no signal but cuts
// that read 10x. `supervise --once` always runs it.
const laneEscalationInterval = 10 * time.Minute

// escalationDue reports whether the resident loop should run its escalation pass now.
func escalationDue(last, now time.Time) bool {
	return last.IsZero() || now.Sub(last) >= laneEscalationInterval
}

// reportLaneEscalations runs one escalation pass and prints what it delivered.
//
// Escalation failures are printed, never fatal: a supervisor that exits because
// it could not page the owner stops supervising entirely, trading a missed
// notification for a dead sweep.
func reportLaneEscalations(repoRoot string) {
	sent, err := escalateStuckLanes(repoRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "supervise: lane escalation: %v\n", err)
	}
	for _, e := range sent {
		// A rollup carries no single agent; printing an empty name would read as
		// "escalated to owner:  (…)" and hide what was actually delivered.
		if len(e.Lanes) > 0 {
			fmt.Printf("  escalated to owner: %d lanes rolled up (%s, %d open total)\n", len(e.Lanes), e.State, e.OpenItems)
			continue
		}
		fmt.Printf("  escalated to owner: %s (%s, %d open)\n", e.Agent, e.State, e.OpenItems)
	}
}
