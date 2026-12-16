package router

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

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

	// Parked counts open, acknowledged inbox items whose own task row (same id,
	// same agent) no new run can claim; see dispatchDepth. ParkUnknown counts
	// items whose row could not be read (they count toward dispatch). ParkedWhy
	// is the loggable summary. All zero outside store mode.
	Parked, ParkUnknown int
	ParkedWhy           string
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
	st, err := f.Store().RunnableFor(agent)
	if err != nil {
		return TaskLoad{}, fmt.Errorf("router: task load for %s: %w", agent, err)
	}
	return TaskLoad{Dispatchable: st.DispatchableLedgerTasks, Leased: st.LeasedLedgerTasks, Actionable: st.ActionableLedgerTasks}, nil
}

// shownDepth is the inbox depth every log, heartbeat status and board reports.
// Parked items are still open work and stay in it.
func shownDepth(items int, tl TaskLoad) int { return items + tl.Dispatchable }

// dispatchDepth is the number a wake loop compares against zero to decide whether
// to start a worker, and against the previous value to score progress. It is
// shownDepth minus the parked items: an item the lane acknowledged whose own task
// row no new run can claim would only produce another empty run. A parked item is
// not also counted as a task (its row is not dispatchable by construction), so
// there is one subtraction and no double count.
func dispatchDepth(items int, tl TaskLoad) int { return shownDepth(items, tl) - tl.Parked }

// parkedLookupCap bounds the per-tick TaskEligibility reads; acknowledged items
// past it simply keep counting (the old behavior).
// ponytail: one served read per acknowledged item; a batch field on RunnableState
// would make it one call but needs a service deploy.
const parkedLookupCap = 64

// parkedReason names why an item's own task row cannot be claimed by any new run,
// or "" when it can (or might). Only a row the lane could not change by running
// parks: unresolved blocked_by (free text or an unfinished task), status blocked,
// or attempts at the ceiling. Any lease (live or expired) and every terminal
// status keep the item counting.
func parkedReason(e routerstore.TaskEligibility) string {
	if e.LeaseHeld {
		return ""
	}
	switch e.Status {
	case "pending", "in-progress", "blocked":
	default:
		return ""
	}
	switch {
	case e.Status == "blocked":
		return "status blocked"
	case e.BlockedBy != "" && e.BlockedByState != "" && e.BlockedByState != "task:done":
		return "unresolved blocked_by"
	case e.MaxAttempts > 0 && e.Attempts >= e.MaxAttempts:
		return "retry ceiling"
	}
	return ""
}

// laneLoad is LaneTaskLoad plus the parked-item count for the given open items.
// Parking never fails the read: a lookup that errors (ledger unreachable, a
// service without the endpoint) leaves that item counting and is reported in
// ParkUnknown, so an unreadable row is never read as "parked".
func laneLoad(routerRoot, agent string, items []work.Item) (TaskLoad, error) {
	tl, err := LaneTaskLoad(routerRoot, agent)
	if err != nil || !routercfg.StoreWake() {
		return tl, err
	}
	var acked []string
	for _, it := range items {
		if it.Status == "open" && it.To == agent && it.AckedAt != "" && len(acked) < parkedLookupCap {
			acked = append(acked, it.ID)
		}
	}
	if len(acked) == 0 {
		return tl, nil
	}
	f, oerr := dispatch.OpenRoot(routerRoot)
	if oerr != nil {
		tl.ParkUnknown = len(acked)
		return tl, nil
	}
	defer func() { _ = f.Close() }()
	parkItems(f.Store(), agent, acked, &tl)
	return tl, nil
}

// eligibilityReader is the one served read parking needs (task why's read).
type eligibilityReader interface {
	TaskEligibility(agent, taskID string) (routerstore.TaskEligibility, error)
}

// parkItems classifies each acknowledged open item id against the task row of the
// same id on agent's ledger. No row (not found) counts; a failed read is unknown
// and counts; only a row parkedReason names parks.
func parkItems(r eligibilityReader, agent string, ids []string, tl *TaskLoad) {
	why := map[string]int{}
	for _, id := range ids {
		e, err := r.TaskEligibility(agent, id)
		switch {
		case errors.Is(err, routerstore.ErrNotFound):
		case err != nil:
			tl.ParkUnknown++
		default:
			if reason := parkedReason(e); reason != "" {
				tl.Parked++
				why[reason]++
			}
		}
	}
	tl.ParkedWhy = parkedSummary(tl.Parked, tl.ParkUnknown, why)
}

// drainReadErr is the read error drainTrial sees. An item whose task row could not
// be read keeps counting, so depth can jump 0 -> n on a flaky read; that must
// neither arm nor fire a trial (unknown is not zero, and not new work either).
func drainReadErr(queueErr error, tl TaskLoad) error {
	if queueErr == nil && tl.ParkUnknown > 0 {
		return errors.New("parked-item task row read failed")
	}
	return queueErr
}

func parkedSummary(parked, unknown int, why map[string]int) string {
	if parked == 0 && unknown == 0 {
		return ""
	}
	reasons := make([]string, 0, len(why))
	for r, n := range why {
		reasons = append(reasons, fmt.Sprintf("%s %d", r, n))
	}
	sort.Strings(reasons)
	s := fmt.Sprintf("%d acknowledged item(s) parked, not counted toward dispatch (%s)", parked, strings.Join(reasons, ", "))
	if unknown > 0 {
		s += fmt.Sprintf("; %d row read(s) failed and still count", unknown)
	}
	return s
}

// taskMark folds the task counts into the progress fingerprint. A consumer that
// claims a task (dispatchable→leased) or finishes one (actionable drops) has
// taken a durable action even though no inbox item changed, so it must not be
// judged stalled and killed by the 30-minute stall gate.
func taskMark(tl TaskLoad) string {
	return fmt.Sprintf("\ntasks:%d/%d/%d", tl.Dispatchable, tl.Leased, tl.Actionable)
}
