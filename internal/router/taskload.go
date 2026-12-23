package router

import (
	"context"
	"fmt"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

type laneTaskLoaderKey struct{}

func laneTaskLoader(ctx context.Context) func(string, string) (TaskLoad, error) {
	if loader, ok := ctx.Value(laneTaskLoaderKey{}).(func(string, string) (TaskLoad, error)); ok {
		return loader
	}
	return LaneTaskLoad
}

// TaskLoad is the ledger-task half of a lane's dispatch trigger. A wake loop that
// counts only inbox items starts nobody for work that lives on the ledger — which
// is where the router now places work (2026-10-01: 22 requests moved to tasks and
// the quiet lanes behind them never woke).
type TaskLoad struct {
	// Dispatchable tasks are claimable AND the lane's own to do: they count toward
	// starting a worker. Owner-assigned, other-party, blocked and leased tasks do not.
	Dispatchable int
	Leased       int
	Actionable   int
	// Parked counts open inbox items the lane acknowledged whose own task row no new
	// run can claim (RunnableState.ParkedOpenItems). 0 from an older service, which
	// is the previous behavior: every item counts.
	Parked int
}

// LaneTaskLoad reads agent's task load from the durable store through the shared
// RunnableFor predicate (never a retyped subset). It is zero when the host is not
// cut over to the store (legacy file mode has no durable ledger), so every
// store-less path keeps its previous behavior.
func LaneTaskLoad(routerRoot, agent string) (TaskLoad, error) {
	if !routercfg.StoreWake() {
		return TaskLoad{}, nil
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return TaskLoad{}, fmt.Errorf("router: task load: %w", err)
	}
	defer func() { _ = f.Close() }()
	return taskLoadFromStore(f.Store(), agent)
}

func taskLoadFromStore(store routerstore.Store, agent string) (TaskLoad, error) {
	st, err := store.RunnableFor(agent)
	if err != nil {
		return TaskLoad{}, fmt.Errorf("router: task load for %s: %w", agent, err)
	}
	return TaskLoad{Dispatchable: st.DispatchableLedgerTasks, Leased: st.LeasedLedgerTasks, Actionable: st.ActionableLedgerTasks, Parked: st.ParkedOpenItems}, nil
}

// laneLeaseRenewal is leaseRenewalFromStore over the durable store; zero when the
// host is not cut over (no ledger, no leases).
func laneLeaseRenewal(routerRoot, agent string, since time.Time) (time.Time, error) {
	if !routercfg.StoreWake() {
		return time.Time{}, nil
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return time.Time{}, fmt.Errorf("router: lease renewal: %w", err)
	}
	defer func() { _ = f.Close() }()
	return leaseRenewalFromStore(f.Store(), agent, since)
}

// leaseRenewalFromStore returns the newest time at or after since that a task of
// agent's own ledger holding a live lease was written (a renewal stamps updated),
// or zero. It uses calls the service already serves. A lease names the lane, not
// the process, so another session of the same lane also counts.
func leaseRenewalFromStore(store routerstore.Store, agent string, since time.Time) (time.Time, error) {
	var last time.Time
	tasks, err := store.ListTasks(agent)
	if err != nil {
		return last, fmt.Errorf("router: lease renewal for %s: %w", agent, err)
	}
	since = since.Truncate(time.Second) // updated has second precision
	for _, t := range tasks {
		at, perr := time.Parse(time.RFC3339, t.Updated)
		if t.Status != "in-progress" || perr != nil || at.Before(since) || !at.After(last) {
			continue
		}
		e, err := store.TaskEligibility(agent, t.TaskID)
		if err != nil {
			return time.Time{}, fmt.Errorf("router: lease renewal for %s: %w", agent, err)
		}
		if e.LeaseHeld && !e.LeaseExpired {
			last = at
		}
	}
	return last, nil
}

// shownDepth is the inbox depth every log, heartbeat status and board reports.
// Parked items are still open work and stay in it.
func shownDepth(items int, tl TaskLoad) int { return items + tl.Dispatchable }

// dispatchDepth is the number a wake loop compares against zero to decide whether
// to start a worker, and against the previous value to score progress. Parked
// items (acknowledged, row no new run can claim) would only produce another empty
// run, so they leave the item count; a parked row is never dispatchable, so it is
// not also counted as a task. The items and the parked count come from two reads,
// so the subtraction clamps: depth is never negative (negative means unknown).
func dispatchDepth(items int, tl TaskLoad) int {
	return max(items-tl.Parked, 0) + tl.Dispatchable
}

// dispatchLoad is the task load the dispatch decision, progress scoring and drain
// rule see. A one-pass worker (ADR-079 D3) must not touch ledger tasks, so they
// cannot justify starting it: the worker would exit unable to act, score NO
// PROGRESS and back off, over and over. Inbox items still count. Display
// (shownDepth), taskMark and run.observe keep the full load, so the ledger work
// stays visible. Use this at BOTH dispatch and scoring so depths compare alike.
func dispatchLoad(tl TaskLoad, rc *ResolvedConsumer) TaskLoad {
	if rc != nil && rc.OnePass {
		tl.Dispatchable = 0
	}
	return tl
}

// taskMark folds the task counts into the progress fingerprint. A consumer that
// claims a task (dispatchable→leased) or finishes one (actionable drops) has
// taken a durable action even though no inbox item changed, so it must not be
// judged stalled and killed by the 30-minute stall gate.
func taskMark(tl TaskLoad) string {
	return fmt.Sprintf("\ntasks:%d/%d/%d", tl.Dispatchable, tl.Leased, tl.Actionable)
}
